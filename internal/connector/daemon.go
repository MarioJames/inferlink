package connector

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const daemonReadyTimeout = 15 * time.Second

// ErrAlreadyRunning marks StartDaemon rejections caused by an instance lock
// that is already held by a running connector.
var ErrAlreadyRunning = errors.New("实例已在运行中")

type alreadyRunningError struct{ label string }

func (e alreadyRunningError) Error() string {
	return fmt.Sprintf("实例 %s 已在运行中", e.label)
}

func (e alreadyRunningError) Is(target error) bool { return target == ErrAlreadyRunning }

// ReadyMessage is sent once by a daemon child over INFERLINK_READY_FD.
type ReadyMessage struct {
	OK             bool   `json:"ok"`
	PID            int    `json:"pid,omitempty"`
	ConnectID      string `json:"connectId,omitempty"`
	Name           string `json:"name,omitempty"`
	SessionsReady  int    `json:"sessionsReady,omitempty"`
	SessionsTarget int    `json:"sessionsTarget,omitempty"`
	LogFile        string `json:"logFile,omitempty"`
	Error          string `json:"error,omitempty"`
	ExitCode       int    `json:"exitCode,omitempty"`
}

// OpenDaemonLog opens the rotating log file for a daemonized connector process.
func OpenDaemonLog(stateDir, customPath string) (io.WriteCloser, string, error) {
	path := customPath
	if path == "" {
		path = defaultLogPath(stateDir)
	}
	abs, err := filepath.Abs(path)
	if err == nil {
		path = abs
	}
	w, err := newRotatingWriter(path, defaultLogMaxBytes)
	if err != nil {
		return nil, "", err
	}
	return w, path, nil
}

// WriteReadyMessage writes a single JSON line to the inherited readiness fd and closes it.
func WriteReadyMessage(fd int, msg ReadyMessage) {
	if fd <= 0 {
		return
	}
	f := os.NewFile(uintptr(fd), "ready-pipe")
	if f == nil {
		return
	}
	defer f.Close()
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	_, _ = f.Write(append(data, '\n'))
}

// StartDaemon spawns the current binary in the background (`run --state-dir <dir>`)
// and waits for it to report readiness or an immediate startup error.
func StartDaemon(ctx context.Context, stateDir, logFile string, out io.Writer) error {
	absDir, err := filepath.Abs(stateDir)
	if err != nil {
		return err
	}
	state, err := readState(absDir)
	if err != nil {
		return fmt.Errorf("读取实例状态失败：%w", err)
	}
	if _, err := readKey(absDir); err != nil {
		return fmt.Errorf("读取实例私钥失败：%w", err)
	}
	running, err := stateInUse(absDir)
	if err != nil {
		return err
	}
	if running {
		return alreadyRunningError{label: displayID(state)}
	}

	logPath := logFile
	if logPath == "" {
		logPath = defaultLogPath(absDir)
	}
	if absLog, err := filepath.Abs(logPath); err == nil {
		logPath = absLog
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
		return err
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		return err
	}
	defer rPipe.Close()

	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		wPipe.Close()
		return err
	}
	defer devNull.Close()

	bootLog, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		wPipe.Close()
		return err
	}
	_ = bootLog.Chmod(0600)
	defer bootLog.Close()

	cmd := exec.Command(exe, "run", "--state-dir", absDir)
	cmd.Stdin = devNull
	cmd.Stdout = bootLog
	cmd.Stderr = bootLog
	cmd.ExtraFiles = []*os.File{wPipe}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = filteredEnvForDaemon(logPath)

	if err := cmd.Start(); err != nil {
		wPipe.Close()
		return fmt.Errorf("启动后台进程失败：%w", err)
	}
	// Close parent's write end so EOF is observed if child exits early.
	wPipe.Close()
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()

	msgCh := make(chan ReadyMessage, 1)
	errCh := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(rPipe)
		if scanner.Scan() {
			var msg ReadyMessage
			if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
				errCh <- err
				return
			}
			msgCh <- msg
			return
		}
		if err := scanner.Err(); err != nil {
			errCh <- err
			return
		}
		errCh <- io.EOF
	}()

	timer := time.NewTimer(daemonReadyTimeout)
	defer timer.Stop()

	select {
	case msg := <-msgCh:
		if !msg.OK {
			code := msg.ExitCode
			if code == 0 {
				code = 1
			}
			return failure{errors.New(msg.Error), code}
		}
		namePart := ""
		if state.Name != "" {
			namePart = fmt.Sprintf("name=%s  ", state.Name)
		}
		fmt.Fprintf(out, "已在后台启动  %sconnectId=%s  pid=%d  会话 %d/%d  日志 %s\n",
			namePart, state.ConnectID, msg.PID, msg.SessionsReady, msg.SessionsTarget, logPath)
		return nil
	case readErr := <-errCh:
		if errors.Is(readErr, io.EOF) {
			return fmt.Errorf("后台进程意外退出，请查看日志：%s", logPath)
		}
		return fmt.Errorf("读取后台进程就绪状态失败：%w", readErr)
	case <-timer.C:
		if alive, _ := stateInUse(absDir); alive {
			namePart := ""
			if state.Name != "" {
				namePart = fmt.Sprintf("name=%s  ", state.Name)
			}
			fmt.Fprintf(out, "已在后台启动（等待中继连接）  %sconnectId=%s  pid=%d  日志 %s\n",
				namePart, state.ConnectID, pid, logPath)
			return nil
		}
		return fmt.Errorf("后台进程在 %s 内未就绪，请查看日志：%s", daemonReadyTimeout, logPath)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func filteredEnvForDaemon(logPath string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "INFERLINK_TOKEN=") ||
			strings.HasPrefix(kv, "INFERLINK_DAEMON_CHILD=") ||
			strings.HasPrefix(kv, "INFERLINK_READY_FD=") ||
			strings.HasPrefix(kv, "INFERLINK_LOG_FILE=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"INFERLINK_DAEMON_CHILD=1",
		"INFERLINK_READY_FD=3",
		"INFERLINK_LOG_FILE="+logPath,
	)
	return env
}

// Stop gracefully terminates a running connector instance (systemd or daemon/foreground).
func Stop(ctx context.Context, stateDir string, out, errOut io.Writer) error {
	absDir, err := filepath.Abs(stateDir)
	if err != nil {
		return err
	}
	state, stateErr := readState(absDir)
	label := absDir
	if stateErr == nil {
		label = displayID(state)
	}

	if stateErr == nil {
		if unit, user, active := activeSystemdUnit(ctx, absDir, state.ConnectID); active {
			if err := runSystemctl(ctx, errOut, user, "stop", unit); err != nil {
				return fmt.Errorf("停止 systemd 服务 %s 失败：%w", unit, err)
			}
			fmt.Fprintf(out, "已停止服务  %s（%s）\n", label, unit)
			return nil
		}
	}

	stopped, err := stopNonSystemd(ctx, absDir)
	if err != nil {
		return err
	}
	if !stopped {
		fmt.Fprintf(out, "未运行  %s\n", label)
		return nil
	}
	fmt.Fprintf(out, "已停止  %s\n", label)
	return nil
}

func stopNonSystemd(ctx context.Context, absDir string) (bool, error) {
	running, err := stateInUse(absDir)
	if err != nil {
		return false, err
	}
	if !running {
		return false, nil
	}
	// Prefer local control socket; fall back to SIGTERM on lock PID.
	if err := requestControlStop(absDir); err != nil {
		pid := readLockPID(absDir)
		if pid <= 0 {
			return false, fmt.Errorf("实例运行中，但无法获取进程 PID（%w）", err)
		}
		if killErr := syscall.Kill(pid, syscall.SIGTERM); killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
			return false, fmt.Errorf("向进程 %d 发送停止信号失败：%w", pid, killErr)
		}
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		inUse, err := stateInUse(absDir)
		if err != nil {
			return false, err
		}
		if !inUse {
			_ = os.Remove(controlSocketPath(absDir))
			return true, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return false, errors.New("等待连接器进程退出超时")
}

// Restart restarts a systemd-managed or background daemon instance.
func Restart(ctx context.Context, stateDir, logFile string, out, errOut io.Writer) error {
	absDir, err := filepath.Abs(stateDir)
	if err != nil {
		return err
	}
	state, err := readState(absDir)
	if err != nil {
		return fmt.Errorf("读取实例状态失败：%w", err)
	}
	if unit, user, active := activeSystemdUnit(ctx, absDir, state.ConnectID); active {
		if err := runSystemctl(ctx, errOut, user, "restart", unit); err != nil {
			return fmt.Errorf("重启 systemd 服务 %s 失败：%w", unit, err)
		}
		fmt.Fprintf(out, "已重启服务  %s（%s）\n", displayID(state), unit)
		return nil
	}
	if _, err := stopNonSystemd(ctx, absDir); err != nil {
		return err
	}
	return StartDaemon(ctx, absDir, logFile, out)
}

func displayID(state State) string {
	if state.Name != "" {
		return fmt.Sprintf("%s (%s)", state.Name, state.ConnectID)
	}
	return state.ConnectID
}
