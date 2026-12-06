package upstreammgr

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MarioJames/inferlink/desktop/internal/model"
)

const (
	// maxRecentLogLines is the number of process output lines retained per
	// binding for display in the desktop UI.
	maxRecentLogLines = 200
	// defaultStopTimeout bounds the SIGTERM grace period before SIGKILL.
	defaultStopTimeout = 5 * time.Second
)

var (
	// ErrNotBound is returned when no upstream binding exists for a connectId.
	ErrNotBound = errors.New("upstream binding not found")
	// ErrAlreadyRunning is returned when a command-mode service is started
	// while its process is still running.
	ErrAlreadyRunning = errors.New("upstream service is already running")
	// ErrManagerClosed is returned by mutating operations after Close.
	ErrManagerClosed = errors.New("upstream manager is closed")
)

// CommandRunner executes a command and returns its combined output. It is
// injectable so tests (and non-systemd hosts) never touch a real systemd user
// manager.
type CommandRunner func(ctx context.Context, name string, args ...string) (string, error)

// Option configures a Manager.
type Option func(*Manager)

// WithCommandRunner replaces the systemctl runner used by systemd_user mode.
func WithCommandRunner(runner CommandRunner) Option {
	return func(m *Manager) {
		if runner != nil {
			m.runner = runner
		}
	}
}

// WithStopTimeout overrides the SIGTERM grace period (default 5s). Values <= 0
// are ignored.
func WithStopTimeout(timeout time.Duration) Option {
	return func(m *Manager) {
		if timeout > 0 {
			m.stopTimeout = timeout
		}
	}
}

// Manager implements model.UpstreamManager. It keeps bindings in memory (and
// persists them as JSON) and owns command-mode child processes started from a
// binding.
type Manager struct {
	dir         string
	stopTimeout time.Duration
	runner      CommandRunner

	mu        sync.Mutex
	bindings  map[string]model.UpstreamBinding
	runtimes  map[string]*runtimeState
	closed    bool
	configErr error
	loadErr   error

	wg sync.WaitGroup
}

var _ model.UpstreamManager = (*Manager)(nil)

// runtimeState is the per-connectId runtime state. opMu serializes lifecycle
// operations, while mu protects the fields read by Status and the process
// watcher goroutines.
type runtimeState struct {
	opMu sync.Mutex
	mu   sync.Mutex

	mode      model.UpstreamBindingMode
	binding   model.UpstreamBinding
	pid       int
	running   bool
	done      chan struct{}
	stopping  bool
	lastExit  string
	lastError string

	logs *logBuffer
}

func newRuntimeState() *runtimeState {
	return &runtimeState{logs: newLogBuffer(maxRecentLogLines)}
}

func (r *runtimeState) setLastError(msg string) {
	r.mu.Lock()
	r.lastError = msg
	r.mu.Unlock()
}

func (r *runtimeState) commandRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running
}

func (m *Manager) runtimeFor(connectID string) *runtimeState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rt, ok := m.runtimes[connectID]; ok {
		return rt
	}
	rt := newRuntimeState()
	m.runtimes[connectID] = rt
	return rt
}

func (m *Manager) lookupRuntime(connectID string) *runtimeState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runtimes[connectID]
}

// ensureOpen reports whether lifecycle operations may proceed.
func (m *Manager) ensureOpen() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ensureOpenLocked()
}

func (m *Manager) ensureOpenLocked() error {
	if m.closed {
		return ErrManagerClosed
	}
	if m.configErr != nil {
		return m.configErr
	}
	if m.loadErr != nil {
		return m.loadErr
	}
	return nil
}

func normalizeContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// Status returns the current runtime state for a bound service. It never
// mutates the persisted binding. systemd_user state is queried live.
func (m *Manager) Status(ctx context.Context, connectID string) model.UpstreamServiceStatus {
	ctx = normalizeContext(ctx)
	binding, ok := m.GetBinding(connectID)
	if !ok {
		return model.UpstreamServiceStatus{}
	}
	status := model.UpstreamServiceStatus{Bound: true, Binding: &binding}

	switch binding.Mode {
	case model.UpstreamModeCommand:
		rt := m.lookupRuntime(connectID)
		if rt == nil {
			return status
		}
		rt.mu.Lock()
		status.Running = rt.running
		if rt.running {
			status.PID = rt.pid
		}
		status.LastExit = rt.lastExit
		status.LastError = rt.lastError
		rt.mu.Unlock()
		status.RecentLogs = rt.logs.Snapshot()
		return status
	case model.UpstreamModeSystemdUser:
		return m.systemdStatus(ctx, status, binding)
	default:
		status.LastError = fmt.Sprintf("unsupported upstream binding mode %q", binding.Mode)
		return status
	}
}

// Start starts the bound service.
//
// Command mode rejects an already-running process and launches the command in a
// dedicated process group. systemd_user mode calls `systemctl --user start`.
func (m *Manager) Start(ctx context.Context, connectID string) error {
	ctx = normalizeContext(ctx)
	if err := m.ensureOpen(); err != nil {
		return err
	}
	binding, ok := m.GetBinding(connectID)
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotBound, connectID)
	}
	rt := m.runtimeFor(connectID)
	rt.opMu.Lock()
	defer rt.opMu.Unlock()
	if err := m.ensureOpen(); err != nil {
		return err
	}
	return m.startLocked(ctx, rt, binding)
}

// Stop stops the bound service. Command mode signals the whole process group,
// waiting up to the configured timeout (or the context deadline) before
// escalating to SIGKILL. systemd_user mode calls `systemctl --user stop`.
func (m *Manager) Stop(ctx context.Context, connectID string) error {
	ctx = normalizeContext(ctx)
	if err := m.ensureOpen(); err != nil {
		return err
	}
	binding, bound := m.GetBinding(connectID)
	rt := m.lookupRuntime(connectID)
	if !bound && rt == nil {
		return fmt.Errorf("%w: %s", ErrNotBound, connectID)
	}
	if rt == nil {
		rt = m.runtimeFor(connectID)
	}
	rt.opMu.Lock()
	defer rt.opMu.Unlock()
	if err := m.ensureOpen(); err != nil {
		return err
	}

	if bound {
		switch binding.Mode {
		case model.UpstreamModeCommand:
			return m.stopCommandLocked(ctx, rt)
		case model.UpstreamModeSystemdUser:
			return m.systemdActionLocked(ctx, rt, binding, "stop")
		default:
			return fmt.Errorf("unsupported upstream binding mode %q", binding.Mode)
		}
	}

	// The binding was removed after the service was started. Fall back to the
	// mode captured at start so a running process is still stoppable.
	rt.mu.Lock()
	mode := rt.mode
	captured := rt.binding
	rt.mu.Unlock()
	switch mode {
	case model.UpstreamModeCommand:
		return m.stopCommandLocked(ctx, rt)
	case model.UpstreamModeSystemdUser:
		if captured.Unit != "" {
			return m.systemdActionLocked(ctx, rt, captured, "stop")
		}
	}
	return nil
}

// Restart stops and starts a command-mode service, or calls
// `systemctl --user restart` for a systemd_user unit.
func (m *Manager) Restart(ctx context.Context, connectID string) error {
	ctx = normalizeContext(ctx)
	if err := m.ensureOpen(); err != nil {
		return err
	}
	binding, ok := m.GetBinding(connectID)
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotBound, connectID)
	}
	rt := m.runtimeFor(connectID)
	rt.opMu.Lock()
	defer rt.opMu.Unlock()
	if err := m.ensureOpen(); err != nil {
		return err
	}

	switch binding.Mode {
	case model.UpstreamModeCommand:
		if err := m.stopCommandLocked(ctx, rt); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return m.startCommandLocked(ctx, rt, binding)
	case model.UpstreamModeSystemdUser:
		return m.systemdActionLocked(ctx, rt, binding, "restart")
	default:
		return fmt.Errorf("unsupported upstream binding mode %q", binding.Mode)
	}
}

func (m *Manager) startLocked(ctx context.Context, rt *runtimeState, binding model.UpstreamBinding) error {
	switch binding.Mode {
	case model.UpstreamModeCommand:
		return m.startCommandLocked(ctx, rt, binding)
	case model.UpstreamModeSystemdUser:
		return m.systemdActionLocked(ctx, rt, binding, "start")
	default:
		return fmt.Errorf("unsupported upstream binding mode %q", binding.Mode)
	}
}

func (m *Manager) startCommandLocked(ctx context.Context, rt *runtimeState, binding model.UpstreamBinding) error {
	if strings.TrimSpace(binding.Command) == "" {
		return errors.New("upstream binding command is required for command mode")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if rt.commandRunning() {
		return fmt.Errorf("%w: %s", ErrAlreadyRunning, binding.ConnectID)
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		err = fmt.Errorf("create log pipe for upstream %s: %w", binding.ConnectID, err)
		rt.setLastError(err.Error())
		return err
	}

	cmd := exec.Command("sh", "-c", binding.Command)
	if binding.WorkDir != "" {
		cmd.Dir = binding.WorkDir
	}
	// Both streams share the same pipe so RecentLogs preserves interleaving.
	cmd.Stdout = pw
	cmd.Stderr = pw
	configureProcessGroup(cmd)

	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		err = fmt.Errorf("start upstream command for %s: %w", binding.ConnectID, err)
		rt.mu.Lock()
		rt.running = false
		rt.pid = 0
		rt.lastExit = ""
		rt.lastError = err.Error()
		rt.mu.Unlock()
		return err
	}
	// The child owns the write end from here on.
	_ = pw.Close()

	done := make(chan struct{})
	rt.mu.Lock()
	rt.mode = model.UpstreamModeCommand
	rt.binding = binding
	rt.pid = cmd.Process.Pid
	rt.running = true
	rt.stopping = false
	rt.done = done
	rt.lastExit = ""
	rt.lastError = ""
	rt.logs.Reset()
	rt.mu.Unlock()

	m.wg.Add(2)
	go func() {
		defer m.wg.Done()
		readLogLines(pr, rt.logs)
	}()
	go func() {
		defer m.wg.Done()
		waitErr := cmd.Wait()
		// Unblock the reader even if a lingering descendant still holds the
		// write end after the direct child exits.
		_ = pr.Close()

		exitText := formatExit(waitErr)
		rt.mu.Lock()
		rt.running = false
		rt.pid = 0
		rt.lastExit = exitText
		if waitErr != nil && !rt.stopping {
			rt.lastError = exitText
		}
		rt.stopping = false
		rt.mu.Unlock()
		close(done)
	}()
	return nil
}

func (m *Manager) stopCommandLocked(ctx context.Context, rt *runtimeState) error {
	rt.mu.Lock()
	if !rt.running || rt.pid <= 0 {
		rt.mu.Unlock()
		return nil
	}
	pid := rt.pid
	done := rt.done
	rt.stopping = true
	rt.mu.Unlock()

	if err := signalProcessGroup(pid, false); err != nil {
		rt.setLastError(fmt.Sprintf("send SIGTERM to upstream process group %d: %v", pid, err))
	}

	timeout := m.stopTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining < timeout {
			timeout = remaining
		}
	}
	if timeout < 0 {
		timeout = 0
	}

	if waitForExit(done, timeout, ctx) {
		// The direct child exited. If the group still has members (for example
		// a worker that ignored SIGTERM), make sure none survive.
		if processGroupAlive(pid) {
			_ = signalProcessGroup(pid, true)
		}
		return nil
	}

	rt.setLastError(fmt.Sprintf("upstream process group %d did not stop within %s; sent SIGKILL", pid, timeout))
	if err := signalProcessGroup(pid, true); err != nil {
		rt.setLastError(fmt.Sprintf("send SIGKILL to upstream process group %d: %v", pid, err))
	}
	if waitForExit(done, m.stopTimeout, context.Background()) {
		return nil
	}
	err := fmt.Errorf("upstream process group %d did not exit after SIGKILL", pid)
	rt.setLastError(err.Error())
	return err
}

func (m *Manager) systemdActionLocked(ctx context.Context, rt *runtimeState, binding model.UpstreamBinding, verb string) error {
	if strings.TrimSpace(binding.Unit) == "" {
		return errors.New("upstream binding unit is required for systemd_user mode")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	out, err := m.runner(ctx, "systemctl", "--user", verb, binding.Unit)
	rt.mu.Lock()
	rt.mode = model.UpstreamModeSystemdUser
	rt.binding = binding
	if err != nil {
		actionErr := fmt.Errorf("systemctl --user %s %s: %w", verb, binding.Unit, err)
		if detail := strings.TrimSpace(out); detail != "" {
			actionErr = fmt.Errorf("%w: %s", actionErr, detail)
		}
		rt.lastError = actionErr.Error()
		rt.mu.Unlock()
		return actionErr
	}
	rt.lastError = ""
	rt.mu.Unlock()
	return nil
}

func (m *Manager) systemdStatus(ctx context.Context, status model.UpstreamServiceStatus, binding model.UpstreamBinding) model.UpstreamServiceStatus {
	if strings.TrimSpace(binding.Unit) == "" {
		status.LastError = "upstream binding unit is required for systemd_user mode"
		return status
	}
	state, pid, err := querySystemdUnit(ctx, m.runner, binding.Unit)
	status.LastExit = state
	status.Running = state == "active"
	if status.Running {
		status.PID = pid
	}
	if err != nil {
		status.LastError = err.Error()
	} else if rt := m.lookupRuntime(binding.ConnectID); rt != nil {
		rt.mu.Lock()
		status.LastError = rt.lastError
		rt.mu.Unlock()
	}
	return status
}

// querySystemdUnit reads `is-active` and `show -p MainPID --value` for a unit.
// systemctl exits non-zero for inactive units, so a recognised non-active state
// is not treated as an error.
func querySystemdUnit(ctx context.Context, runner CommandRunner, unit string) (string, int, error) {
	out, activeErr := runner(ctx, "systemctl", "--user", "is-active", unit)
	state := strings.TrimSpace(out)
	switch state {
	case "inactive", "failed", "deactivating", "unknown", "maintenance":
		return state, 0, nil
	}
	if activeErr != nil {
		return state, 0, fmt.Errorf("systemctl --user is-active %s: %w", unit, activeErr)
	}

	pidOut, pidErr := runner(ctx, "systemctl", "--user", "show", "-p", "MainPID", "--value", unit)
	if pidErr != nil {
		return state, 0, fmt.Errorf("systemctl --user show MainPID %s: %w", unit, pidErr)
	}
	pidText := strings.TrimSpace(pidOut)
	if pidText == "" || pidText == "0" {
		return state, 0, nil
	}
	pid, err := strconv.Atoi(pidText)
	if err != nil {
		return state, 0, fmt.Errorf("parse MainPID %q for %s: %w", pidText, unit, err)
	}
	if pid < 0 {
		return state, 0, fmt.Errorf("invalid MainPID %d for %s", pid, unit)
	}
	return state, pid, nil
}

// Close marks the manager closed and tears down command-mode processes started
// by it, which also stops their log watcher goroutines. systemd --user units are
// owned by systemd and are left running; call StopAllManaged first when they
// should be stopped explicitly. Close is idempotent.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	ids := make([]string, 0, len(m.runtimes))
	for connectID := range m.runtimes {
		ids = append(ids, connectID)
	}
	m.mu.Unlock()

	var errs []error
	ctx, cancel := context.WithTimeout(context.Background(), m.stopTimeout)
	defer cancel()
	for _, connectID := range ids {
		rt := m.lookupRuntime(connectID)
		if rt == nil {
			continue
		}
		rt.opMu.Lock()
		err := m.stopCommandLocked(ctx, rt)
		rt.opMu.Unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("stop upstream %s: %w", connectID, err))
		}
	}
	if err := m.waitWatchers(m.stopTimeout); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// StopAllManaged stops every bound service: command-mode processes are signalled
// as in Stop, systemd_user units are stopped with systemctl. It is intended for
// explicit application shutdown. All errors are joined so one failing service
// does not prevent stopping the rest.
func (m *Manager) StopAllManaged(ctx context.Context) error {
	ctx = normalizeContext(ctx)
	m.mu.Lock()
	bindings := make(map[string]model.UpstreamBinding, len(m.bindings))
	for connectID, binding := range m.bindings {
		bindings[connectID] = binding
	}
	runtimes := make(map[string]*runtimeState, len(m.runtimes))
	for connectID, rt := range m.runtimes {
		runtimes[connectID] = rt
	}
	m.mu.Unlock()

	var errs []error
	stopped := make(map[string]bool, len(bindings))
	for connectID, binding := range bindings {
		stopped[connectID] = true
		switch binding.Mode {
		case model.UpstreamModeCommand:
			rt := runtimes[connectID]
			if rt == nil {
				continue
			}
			rt.opMu.Lock()
			err := m.stopCommandLocked(ctx, rt)
			rt.opMu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Errorf("stop upstream %s: %w", connectID, err))
			}
		case model.UpstreamModeSystemdUser:
			rt := runtimes[connectID]
			if rt == nil {
				rt = m.runtimeFor(connectID)
			}
			rt.opMu.Lock()
			err := m.systemdActionLocked(ctx, rt, binding, "stop")
			rt.opMu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Errorf("stop upstream %s: %w", connectID, err))
			}
		}
	}
	// Stop services whose binding was deleted after they started.
	for connectID, rt := range runtimes {
		if stopped[connectID] {
			continue
		}
		rt.opMu.Lock()
		rt.mu.Lock()
		mode := rt.mode
		captured := rt.binding
		rt.mu.Unlock()
		var err error
		switch mode {
		case model.UpstreamModeCommand:
			err = m.stopCommandLocked(ctx, rt)
		case model.UpstreamModeSystemdUser:
			if captured.Unit != "" {
				err = m.systemdActionLocked(ctx, rt, captured, "stop")
			}
		}
		rt.opMu.Unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("stop upstream %s: %w", connectID, err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) waitWatchers(timeout time.Duration) error {
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		return errors.New("timed out waiting for upstream process watchers")
	}
}

// waitForExit reports whether done was closed within timeout, or before ctx is
// cancelled.
func waitForExit(done <-chan struct{}, timeout time.Duration, ctx context.Context) bool {
	if done == nil {
		return true
	}
	select {
	case <-done:
		return true
	default:
	}
	if timeout < 0 {
		timeout = 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	case <-ctx.Done():
		return false
	}
}

func readLogLines(r io.Reader, logs *logBuffer) {
	reader := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			logs.Add(strings.TrimRight(line, "\r\n"))
		}
		if err != nil {
			return
		}
	}
}

func formatExit(err error) string {
	if err == nil {
		return "exit 0"
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if code := exitErr.ExitCode(); code >= 0 {
			return fmt.Sprintf("exit %d", code)
		}
	}
	return err.Error()
}

func runSystemctl(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// logBuffer is a fixed-size ring of the most recent output lines.
type logBuffer struct {
	mu    sync.Mutex
	limit int
	lines []string
	next  int
	full  bool
}

func newLogBuffer(limit int) *logBuffer {
	if limit <= 0 {
		limit = maxRecentLogLines
	}
	return &logBuffer{limit: limit}
}

func (b *logBuffer) Add(line string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.lines == nil {
		b.lines = make([]string, b.limit)
	}
	b.lines[b.next] = line
	b.next = (b.next + 1) % b.limit
	if b.next == 0 {
		b.full = true
	}
}

func (b *logBuffer) Snapshot() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.lines == nil {
		return nil
	}
	count := b.next
	if b.full {
		count = b.limit
	}
	if count == 0 {
		return nil
	}
	out := make([]string, 0, count)
	if b.full {
		out = append(out, b.lines[b.next:]...)
		out = append(out, b.lines[:b.next]...)
	} else {
		out = append(out, b.lines[:b.next]...)
	}
	return out
}

func (b *logBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lines = nil
	b.next = 0
	b.full = false
}
