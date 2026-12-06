// Package cli wraps the inferlink command-line binary for the desktop app.
//
// Every command is executed with an explicit binary path and --json, and all
// output is decoded from stdout according to docs/cli-json-contract.md. Pairing
// tokens are always passed on stdin, never on the command line.
package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MarioJames/inferlink/desktop/internal/model"
)

const envBinary = "INFERLINK_CLI_BIN"

// Client implements model.CLIClient by shelling out to the inferlink binary.
type Client struct {
	binaryPath string
	stateRoot  string
}

var _ model.CLIClient = (*Client)(nil)

// NewClient returns a client that runs binaryPath. stateRoot is passed as
// --state-root when non-empty; leave it empty to use the CLI default.
func NewClient(binaryPath, stateRoot string) *Client {
	return &Client{binaryPath: binaryPath, stateRoot: stateRoot}
}

// BinaryPath reports the configured inferlink binary.
func (c *Client) BinaryPath() string {
	if c == nil {
		return ""
	}
	return c.binaryPath
}

// ResolveBinary locates the inferlink executable. Search order:
// explicit path, INFERLINK_CLI_BIN, sibling of the current executable,
// PATH, then ~/.local/bin. Explicit or environment values that are set but
// unusable produce an error instead of silently falling through, so a broken
// configuration is visible immediately.
func ResolveBinary(explicit string) (string, error) {
	if explicit != "" {
		path, err := validateBinary(explicit)
		if err != nil {
			return "", fmt.Errorf("指定的 inferlink 可执行文件不可用：%w", err)
		}
		return path, nil
	}
	if envPath := strings.TrimSpace(os.Getenv(envBinary)); envPath != "" {
		path, err := validateBinary(envPath)
		if err != nil {
			return "", fmt.Errorf("环境变量 %s 指向的 inferlink 不可用：%w", envBinary, err)
		}
		return path, nil
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), executableName("inferlink"))
		if path, err := validateBinary(candidate); err == nil {
			return path, nil
		}
	}
	if lookedUp, err := exec.LookPath("inferlink"); err == nil {
		if path, err := validateBinary(lookedUp); err == nil {
			return path, nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidate := filepath.Join(home, ".local", "bin", executableName("inferlink"))
		if path, err := validateBinary(candidate); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("未找到 inferlink 可执行文件：请安装 inferlink，或将它放在应用程序同目录 / PATH / ~/.local/bin，也可通过 %s 指定路径", envBinary)
}

func executableName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func validateBinary(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s 是目录，不是可执行文件", path)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s 没有可执行权限", path)
	}
	return path, nil
}

// --- command execution -----------------------------------------------------

// command builds an execution with the subcommand first, then its arguments,
// then the global --state-root flag. inferlink parses flags after the
// subcommand, so the global flag must not precede it.
func (c *Client) command(ctx context.Context, subcommand string, args ...string) *exec.Cmd {
	full := make([]string, 0, len(args)+3)
	full = append(full, subcommand)
	full = append(full, args...)
	if c.stateRoot != "" {
		full = append(full, "--state-root", c.stateRoot)
	}
	return exec.CommandContext(ctx, c.binaryPath, full...)
}

type commandResult struct {
	stdout   []byte
	stderr   []byte
	exitCode int
	started  bool
	err      error
}

func runCommand(cmd *exec.Cmd) commandResult {
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	result := commandResult{
		stdout:   stdout.Bytes(),
		stderr:   stderr.Bytes(),
		exitCode: 0,
		started:  cmd.Process != nil,
		err:      err,
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			result.exitCode = exitErr.ExitCode()
		} else {
			result.exitCode = -1
		}
	}
	return result
}

// failure converts a failed process invocation into a *model.CLIError when
// the process actually ran, or a transport-style error when it did not (for
// example the binary is missing or not executable).
func (r commandResult) failure() error {
	if !r.started {
		return fmt.Errorf("执行 inferlink 失败：%w", r.err)
	}
	if err := decodeErrorEnvelope(r.stdout, r.exitCode); err != nil {
		return err
	}
	message := strings.TrimSpace(string(r.stderr))
	if message == "" {
		message = strings.TrimSpace(string(r.stdout))
	}
	if message == "" && r.err != nil {
		message = r.err.Error()
	}
	return &model.CLIError{Message: message, ExitCode: r.exitCode}
}

func decodeErrorEnvelope(stdout []byte, exitCode int) error {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return nil
	}
	var envelope model.ErrorEnvelope
	if err := json.Unmarshal(trimmed, &envelope); err != nil || envelope.Error == nil {
		return nil
	}
	cliErr := *envelope.Error
	cliErr.ExitCode = exitCode
	return &cliErr
}

func (c *Client) runJSON(cmd *exec.Cmd, target any) error {
	result := runCommand(cmd)
	if result.err != nil {
		return result.failure()
	}
	trimmed := bytes.TrimSpace(result.stdout)
	if len(trimmed) == 0 {
		return fmt.Errorf("inferlink %s 未输出 JSON（stderr：%s）", commandName(cmd), snippet(result.stderr))
	}
	if err := json.Unmarshal(trimmed, target); err != nil {
		return fmt.Errorf("解析 inferlink %s 的 JSON 输出失败：%w（stdout：%s）", commandName(cmd), err, snippet(result.stdout))
	}
	return nil
}

func commandName(cmd *exec.Cmd) string {
	if len(cmd.Args) > 1 {
		return cmd.Args[1]
	}
	return filepath.Base(cmd.Path)
}

func snippet(data []byte) string {
	const max = 512
	text := strings.TrimSpace(string(data))
	if len(text) > max {
		return text[:max] + "…"
	}
	return text
}

// --- commands --------------------------------------------------------------

func (c *Client) Version(ctx context.Context) (model.VersionInfo, error) {
	var info model.VersionInfo
	err := c.runJSON(c.command(ctx, "version", "--json"), &info)
	return info, err
}

func (c *Client) List(ctx context.Context, check bool) ([]model.InstanceStatus, error) {
	args := []string{"--json"}
	if check {
		args = append(args, "--check")
	}
	var items []model.InstanceStatus
	err := c.runJSON(c.command(ctx, "list", args...), &items)
	return items, err
}

func (c *Client) Status(ctx context.Context, target string, check bool) (model.InstanceStatus, error) {
	args := make([]string, 0, 3)
	if target != "" {
		args = append(args, target)
	}
	if check {
		args = append(args, "--check")
	}
	args = append(args, "--json")
	var status model.InstanceStatus
	err := c.runJSON(c.command(ctx, "status", args...), &status)
	return status, err
}

// Doctor decodes the doctor report even when the command exits 1. The CLI
// intentionally exits non-zero for an unhealthy but perfectly valid report;
// that must not be reported as a transport failure.
func (c *Client) Doctor(ctx context.Context, target string) (model.DoctorReport, error) {
	args := make([]string, 0, 3)
	if target != "" {
		args = append(args, target)
	}
	args = append(args, "--json")
	cmd := c.command(ctx, "doctor", args...)
	result := runCommand(cmd)

	if result.started {
		var report model.DoctorReport
		trimmed := bytes.TrimSpace(result.stdout)
		if len(trimmed) > 0 && trimmed[0] == '{' && !hasErrorEnvelope(trimmed) {
			if err := json.Unmarshal(trimmed, &report); err == nil {
				return report, nil
			}
		}
	}
	if result.err != nil {
		return model.DoctorReport{}, result.failure()
	}
	return model.DoctorReport{}, fmt.Errorf("解析 inferlink doctor 的 JSON 输出失败（stdout：%s）", snippet(result.stdout))
}

func hasErrorEnvelope(stdout []byte) bool {
	var envelope model.ErrorEnvelope
	return json.Unmarshal(bytes.TrimSpace(stdout), &envelope) == nil && envelope.Error != nil
}

func (c *Client) Connect(ctx context.Context, req model.ConnectRequest) (model.ConnectResult, error) {
	args := make([]string, 0, 12)
	args = append(args, "--server", req.Server, "--upstream", req.Upstream, "--token-stdin")
	if req.PairOnly {
		args = append(args, "--pair-only")
	} else {
		args = append(args, "--daemon")
	}
	if req.Name != "" {
		args = append(args, "--name", req.Name)
	}
	if req.AllowManagementPaths {
		args = append(args, "--allow-admin-paths")
	}
	args = append(args, "--json")

	cmd := c.command(ctx, "connect", args...)
	// The pairing token must never appear in argv: it would be visible to
	// every process on the machine through /proc/<pid>/cmdline.
	cmd.Stdin = strings.NewReader(req.Token + "\n")

	var result model.ConnectResult
	err := c.runJSON(cmd, &result)
	return result, err
}

func (c *Client) Start(ctx context.Context, target string, all bool) (model.LifecycleResult, error) {
	return c.lifecycle(ctx, "start", target, all)
}

func (c *Client) Stop(ctx context.Context, target string, all bool) (model.LifecycleResult, error) {
	return c.lifecycle(ctx, "stop", target, all)
}

func (c *Client) Restart(ctx context.Context, target string, all bool) (model.LifecycleResult, error) {
	return c.lifecycle(ctx, "restart", target, all)
}

func (c *Client) lifecycle(ctx context.Context, action, target string, all bool) (model.LifecycleResult, error) {
	args := make([]string, 0, 4)
	if all {
		args = append(args, "--all")
	} else if target != "" {
		args = append(args, target)
	}
	args = append(args, "--json")
	var result model.LifecycleResult
	err := c.runJSON(c.command(ctx, action, args...), &result)
	return result, err
}

func (c *Client) Install(ctx context.Context, target string) (model.InstallResult, error) {
	args := make([]string, 0, 2)
	if target != "" {
		args = append(args, target)
	}
	args = append(args, "--json")
	var result model.InstallResult
	err := c.runJSON(c.command(ctx, "install", args...), &result)
	return result, err
}

func (c *Client) Uninstall(ctx context.Context, target string, purge, localOnly bool) (model.UninstallResult, error) {
	args := make([]string, 0, 4)
	if target != "" {
		args = append(args, target)
	}
	if purge {
		args = append(args, "--purge")
	}
	if localOnly {
		args = append(args, "--local-only")
	}
	args = append(args, "--json")
	var result model.UninstallResult
	err := c.runJSON(c.command(ctx, "uninstall", args...), &result)
	return result, err
}

func (c *Client) Remove(ctx context.Context, target string, localOnly bool) (model.RemoveResult, error) {
	args := make([]string, 0, 3)
	if target != "" {
		args = append(args, target)
	}
	if localOnly {
		args = append(args, "--local-only")
	}
	args = append(args, "--json")
	var result model.RemoveResult
	err := c.runJSON(c.command(ctx, "remove", args...), &result)
	return result, err
}

// --- log streaming ---------------------------------------------------------

// StreamLogs starts `inferlink logs <target> -n <lines> -f` and forwards
// stdout lines. The returned stream owns the child process; Close terminates
// it and closes the Lines channel. Context cancellation has the same effect.
func (c *Client) StreamLogs(ctx context.Context, target string, lines int) (model.LogStream, error) {
	if lines <= 0 {
		lines = 50
	}
	args := make([]string, 0, 5)
	if target != "" {
		args = append(args, target)
	}
	args = append(args, "-n", strconv.Itoa(lines), "-f")

	cmd := c.command(ctx, "logs", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("准备 inferlink logs 输出管道失败：%w", err)
	}
	stream := &logStream{
		cmd:    cmd,
		lines:  make(chan string, 64),
		done:   make(chan struct{}),
		waitCh: make(chan struct{}),
	}
	cmd.Stderr = &stream.stderr
	// WaitDelay keeps Wait from hanging if a killed child leaves pipe
	// descriptors open in a grandchild process.
	cmd.WaitDelay = time.Second

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动 inferlink logs 失败：%w", err)
	}
	go stream.read(stdout)
	go stream.watchContext(ctx)
	return stream, nil
}

type logStream struct {
	cmd    *exec.Cmd
	lines  chan string
	stderr bytes.Buffer

	done      chan struct{}
	waitCh    chan struct{}
	closeOnce sync.Once
	waitOnce  sync.Once
}

func (s *logStream) Lines() <-chan string {
	return s.lines
}

func (s *logStream) read(stdout io.Reader) {
	defer close(s.lines)
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		select {
		case <-s.done:
			s.finishWait()
			return
		case s.lines <- scanner.Text():
		}
	}
	s.finishWait()
}

func (s *logStream) finishWait() {
	s.waitOnce.Do(func() {
		_ = s.cmd.Wait()
		close(s.waitCh)
	})
}

func (s *logStream) watchContext(ctx context.Context) {
	select {
	case <-ctx.Done():
		_ = s.Close()
	case <-s.waitCh:
	}
}

// Close terminates the child process (SIGINT first, then SIGKILL after a
// short grace period) and waits for it to be reaped. It is safe to call more
// than once.
func (s *logStream) Close() error {
	s.closeOnce.Do(func() {
		close(s.done)
		if s.cmd.Process == nil {
			return
		}
		_ = s.cmd.Process.Signal(os.Interrupt)
		select {
		case <-s.waitCh:
		case <-time.After(2 * time.Second):
			_ = s.cmd.Process.Kill()
		}
	})
	<-s.waitCh
	return nil
}
