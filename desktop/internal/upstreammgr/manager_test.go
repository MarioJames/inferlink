package upstreammgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MarioJames/inferlink/desktop/internal/model"
)

func newTestManager(t *testing.T, dir string, opts ...Option) *Manager {
	t.Helper()
	mgr := New(dir, opts...)
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func TestBindingPersistenceRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config", appConfigDirName)
	mgr := New(dir)

	commandBinding := model.UpstreamBinding{
		ConnectID: "6g6s4i8m1uzn",
		Mode:      model.UpstreamModeCommand,
		Label:     "local vLLM",
		Command:   "vllm serve meta-llama/Llama-3-8B --port 8000",
		WorkDir:   "/srv/models",
	}
	systemdBinding := model.UpstreamBinding{
		ConnectID: "abc123def456",
		Mode:      model.UpstreamModeSystemdUser,
		Label:     "vllm.service",
		Unit:      "vllm.service",
	}
	if err := mgr.SaveBinding(commandBinding); err != nil {
		t.Fatalf("save command binding: %v", err)
	}
	if err := mgr.SaveBinding(systemdBinding); err != nil {
		t.Fatalf("save systemd binding: %v", err)
	}
	if got, ok := mgr.GetBinding(commandBinding.ConnectID); !ok || !reflect.DeepEqual(got, commandBinding) {
		t.Fatalf("GetBinding(command) = %+v, %v; want %+v, true", got, ok, commandBinding)
	}

	fileInfo, err := os.Stat(filepath.Join(dir, bindingFileName))
	if err != nil {
		t.Fatalf("stat bindings file: %v", err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("bindings file mode = %o, want 600", got)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat config dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("config dir mode = %o, want 700", got)
	}

	raw, err := os.ReadFile(filepath.Join(dir, bindingFileName))
	if err != nil {
		t.Fatalf("read bindings file: %v", err)
	}
	var asMap map[string]model.UpstreamBinding
	if err := json.Unmarshal(raw, &asMap); err != nil {
		t.Fatalf("bindings file is not a JSON map: %v", err)
	}
	if len(asMap) != 2 || asMap[commandBinding.ConnectID].Command != commandBinding.Command {
		t.Fatalf("unexpected persisted bindings: %+v", asMap)
	}

	// A fresh manager pointed at the same directory sees the same bindings.
	reloaded := New(dir)
	if got, ok := reloaded.GetBinding(systemdBinding.ConnectID); !ok || !reflect.DeepEqual(got, systemdBinding) {
		t.Fatalf("reloaded GetBinding(systemd) = %+v, %v; want %+v, true", got, ok, systemdBinding)
	}

	if err := reloaded.DeleteBinding(commandBinding.ConnectID); err != nil {
		t.Fatalf("delete binding: %v", err)
	}
	if _, ok := reloaded.GetBinding(commandBinding.ConnectID); ok {
		t.Fatal("deleted binding still present in memory")
	}
	if err := reloaded.DeleteBinding("missing-connect-id"); err != nil {
		t.Fatalf("delete missing binding: %v", err)
	}

	again := New(dir)
	if _, ok := again.GetBinding(commandBinding.ConnectID); ok {
		t.Fatal("deleted binding reappeared after reload")
	}
	if got, ok := again.GetBinding(systemdBinding.ConnectID); !ok || !reflect.DeepEqual(got, systemdBinding) {
		t.Fatalf("remaining binding after delete = %+v, %v", got, ok)
	}
}

func TestSaveBindingValidation(t *testing.T) {
	mgr := New(t.TempDir())
	cases := []struct {
		name    string
		binding model.UpstreamBinding
		wantErr bool
	}{
		{
			name:    "missing connect id",
			binding: model.UpstreamBinding{Mode: model.UpstreamModeCommand, Command: "vllm serve"},
			wantErr: true,
		},
		{
			name:    "command mode without command",
			binding: model.UpstreamBinding{ConnectID: "cmd-empty", Mode: model.UpstreamModeCommand},
			wantErr: true,
		},
		{
			name:    "command mode with blank command",
			binding: model.UpstreamBinding{ConnectID: "cmd-blank", Mode: model.UpstreamModeCommand, Command: "   "},
			wantErr: true,
		},
		{
			name:    "systemd mode without unit",
			binding: model.UpstreamBinding{ConnectID: "sys-empty", Mode: model.UpstreamModeSystemdUser},
			wantErr: true,
		},
		{
			name:    "invalid mode",
			binding: model.UpstreamBinding{ConnectID: "docker1", Mode: "docker", Command: "docker run"},
			wantErr: true,
		},
		{
			name:    "valid command binding",
			binding: model.UpstreamBinding{ConnectID: "cmd-ok", Mode: model.UpstreamModeCommand, Command: "vllm serve"},
		},
		{
			name:    "valid systemd binding",
			binding: model.UpstreamBinding{ConnectID: "sys-ok", Mode: model.UpstreamModeSystemdUser, Unit: "vllm.service"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := mgr.SaveBinding(tc.binding)
			if tc.wantErr {
				if err == nil {
					t.Fatal("SaveBinding succeeded, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("SaveBinding: %v", err)
			}
			if _, ok := mgr.GetBinding(tc.binding.ConnectID); !ok {
				t.Fatalf("valid binding %q was not stored", tc.binding.ConnectID)
			}
		})
	}

	// Saving trims the connectId and unit.
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: "  trimmed-id  ",
		Mode:      model.UpstreamModeSystemdUser,
		Unit:      "  trimmed.service  ",
	}); err != nil {
		t.Fatalf("save trimmed binding: %v", err)
	}
	got, ok := mgr.GetBinding("trimmed-id")
	if !ok {
		t.Fatal("trimmed binding not found by trimmed connectId")
	}
	if got.Unit != "trimmed.service" {
		t.Fatalf("unit = %q, want trimmed.service", got.Unit)
	}
}

func TestDefaultConfigDir(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/tmp/xdg-config")
	t.Setenv("HOME", "/home/tester")
	got, err := DefaultConfigDir()
	if err != nil {
		t.Fatalf("DefaultConfigDir: %v", err)
	}
	if want := filepath.Join("/tmp/xdg-config", appConfigDirName); got != want {
		t.Fatalf("DefaultConfigDir with XDG = %q, want %q", got, want)
	}

	t.Setenv("XDG_CONFIG_HOME", "")
	got, err = DefaultConfigDir()
	if err != nil {
		t.Fatalf("DefaultConfigDir: %v", err)
	}
	if want := filepath.Join("/home/tester", ".config", appConfigDirName); got != want {
		t.Fatalf("DefaultConfigDir without XDG = %q, want %q", got, want)
	}

	// New("") resolves the default directory and persists there.
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	mgr := newTestManager(t, "")
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: "default-dir",
		Mode:      model.UpstreamModeCommand,
		Command:   "true",
	}); err != nil {
		t.Fatalf("save via default config dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(xdg, appConfigDirName, bindingFileName)); err != nil {
		t.Fatalf("bindings file missing from default config dir: %v", err)
	}
}

func TestLogBufferKeepsLastLines(t *testing.T) {
	logs := newLogBuffer(maxRecentLogLines)
	for i := 0; i < maxRecentLogLines+50; i++ {
		logs.Add(fmt.Sprintf("line-%d", i))
	}
	lines := logs.Snapshot()
	if len(lines) != maxRecentLogLines {
		t.Fatalf("len(Snapshot()) = %d, want %d", len(lines), maxRecentLogLines)
	}
	if lines[0] != "line-50" || lines[len(lines)-1] != "line-249" {
		t.Fatalf("unexpected ring window: first=%q last=%q", lines[0], lines[len(lines)-1])
	}
	logs.Reset()
	if got := logs.Snapshot(); len(got) != 0 {
		t.Fatalf("Snapshot after Reset = %v, want empty", got)
	}
}

func TestCommandModeStartStop(t *testing.T) {
	dir := t.TempDir()
	mgr := newTestManager(t, dir)
	childFile := filepath.Join(dir, "child.pid")
	command := fmt.Sprintf(`echo "boot line"
echo "second line"
sleep 30 & echo $! > %s
wait`, shellQuote(childFile))

	const connectID = "cmd-run-1"
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: connectID,
		Mode:      model.UpstreamModeCommand,
		Command:   command,
	}); err != nil {
		t.Fatalf("SaveBinding: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := mgr.Start(ctx, connectID); err != nil {
		t.Fatalf("Start: %v", err)
	}

	status := waitForStatus(t, mgr, connectID, func(status model.UpstreamServiceStatus) bool {
		return status.Running && status.PID > 0 && len(status.RecentLogs) >= 2
	})
	if !status.Bound || status.Binding == nil || status.Binding.ConnectID != connectID {
		t.Fatalf("unexpected binding in status: %+v", status)
	}
	logs := strings.Join(status.RecentLogs, "\n")
	if !strings.Contains(logs, "boot line") || !strings.Contains(logs, "second line") {
		t.Fatalf("RecentLogs = %q, want boot/second lines", logs)
	}
	parentPID := status.PID
	childPID := readPIDFile(t, childFile)
	if childPID <= 0 {
		t.Fatalf("child pid = %d, want > 0", childPID)
	}

	if err := mgr.Start(ctx, connectID); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second Start error = %v, want ErrAlreadyRunning", err)
	}

	if err := mgr.Stop(ctx, connectID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitProcessGone(t, parentPID, 5*time.Second)
	waitProcessGone(t, childPID, 5*time.Second)

	status = mgr.Status(ctx, connectID)
	if status.Running {
		t.Fatalf("status still running after Stop: %+v", status)
	}
	if status.LastExit == "" {
		t.Fatal("LastExit is empty after Stop")
	}
	// Stopping an already stopped service is idempotent.
	if err := mgr.Stop(ctx, connectID); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
}

func TestCommandModeRestart(t *testing.T) {
	dir := t.TempDir()
	mgr := newTestManager(t, dir)
	childFile := filepath.Join(dir, "child.pid")
	command := fmt.Sprintf(`sleep 30 & echo $! > %s
wait`, shellQuote(childFile))

	const connectID = "cmd-restart-1"
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: connectID,
		Mode:      model.UpstreamModeCommand,
		Command:   command,
	}); err != nil {
		t.Fatalf("SaveBinding: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := mgr.Start(ctx, connectID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	first := waitForStatus(t, mgr, connectID, func(status model.UpstreamServiceStatus) bool {
		return status.Running && status.PID > 0
	})
	firstChild := readPIDFile(t, childFile)
	// Remove the pid file so readPIDFile below waits for the restarted
	// process instead of reading the previous run's pid.
	if err := os.Remove(childFile); err != nil {
		t.Fatalf("remove child pid file: %v", err)
	}

	if err := mgr.Restart(ctx, connectID); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	second := waitForStatus(t, mgr, connectID, func(status model.UpstreamServiceStatus) bool {
		return status.Running && status.PID > 0 && status.PID != first.PID
	})
	secondChild := readPIDFile(t, childFile)
	if secondChild == firstChild {
		t.Fatalf("child pid did not change across Restart: %d", secondChild)
	}
	waitProcessGone(t, first.PID, 5*time.Second)
	waitProcessGone(t, firstChild, 5*time.Second)

	if err := mgr.Stop(ctx, connectID); err != nil {
		t.Fatalf("Stop after restart: %v", err)
	}
	waitProcessGone(t, second.PID, 5*time.Second)
	waitProcessGone(t, secondChild, 5*time.Second)
}

func TestCommandModeStopEscalatesToSIGKILL(t *testing.T) {
	dir := t.TempDir()
	mgr := newTestManager(t, dir, WithStopTimeout(200*time.Millisecond))
	childFile := filepath.Join(dir, "child.pid")
	// Both the shell and the child ignore SIGTERM, so Stop must escalate.
	command := fmt.Sprintf(`trap '' TERM
sleep 30 & echo $! > %s
wait`, shellQuote(childFile))

	const connectID = "cmd-ignore-term"
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: connectID,
		Mode:      model.UpstreamModeCommand,
		Command:   command,
	}); err != nil {
		t.Fatalf("SaveBinding: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := mgr.Start(ctx, connectID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	status := waitForStatus(t, mgr, connectID, func(status model.UpstreamServiceStatus) bool {
		return status.Running && status.PID > 0
	})
	childPID := readPIDFile(t, childFile)

	started := time.Now()
	if err := mgr.Stop(ctx, connectID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("Stop took %s, want escalation under 5s", elapsed)
	}
	waitProcessGone(t, status.PID, 5*time.Second)
	waitProcessGone(t, childPID, 5*time.Second)
}

func TestCommandModeStopRespectsContextDeadline(t *testing.T) {
	dir := t.TempDir()
	mgr := newTestManager(t, dir)
	childFile := filepath.Join(dir, "child.pid")
	command := fmt.Sprintf(`trap '' TERM
sleep 30 & echo $! > %s
wait`, shellQuote(childFile))

	const connectID = "cmd-ctx-deadline"
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: connectID,
		Mode:      model.UpstreamModeCommand,
		Command:   command,
	}); err != nil {
		t.Fatalf("SaveBinding: %v", err)
	}
	startCtx, startCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer startCancel()
	if err := mgr.Start(startCtx, connectID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	status := waitForStatus(t, mgr, connectID, func(status model.UpstreamServiceStatus) bool {
		return status.Running && status.PID > 0
	})
	childPID := readPIDFile(t, childFile)

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer stopCancel()
	started := time.Now()
	if err := mgr.Stop(stopCtx, connectID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("Stop took %s, want context deadline escalation", elapsed)
	}
	waitProcessGone(t, status.PID, 5*time.Second)
	waitProcessGone(t, childPID, 5*time.Second)
}

func TestCommandModeWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	workDir := filepath.Join(dir, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir work dir: %v", err)
	}
	mgr := newTestManager(t, dir)
	const connectID = "cmd-workdir"
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: connectID,
		Mode:      model.UpstreamModeCommand,
		Command:   "pwd > pwd.txt; sleep 30",
		WorkDir:   workDir,
	}); err != nil {
		t.Fatalf("SaveBinding: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := mgr.Start(ctx, connectID); err != nil {
		t.Fatalf("Start: %v", err)
	}

	var got string
	requireEventually(t, 5*time.Second, "pwd.txt", func() bool {
		data, err := os.ReadFile(filepath.Join(workDir, "pwd.txt"))
		if err != nil {
			return false
		}
		got = strings.TrimSpace(string(data))
		return got != ""
	})
	want, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatalf("eval work dir: %v", err)
	}
	actual, err := filepath.EvalSymlinks(got)
	if err != nil {
		t.Fatalf("eval reported work dir %q: %v", got, err)
	}
	if actual != want {
		t.Fatalf("command working directory = %q, want %q", actual, want)
	}
	if err := mgr.Stop(ctx, connectID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestCloseStopsCommandProcessesAndRejectsWrites(t *testing.T) {
	dir := t.TempDir()
	mgr := New(dir)
	const connectID = "cmd-close"
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: connectID,
		Mode:      model.UpstreamModeCommand,
		Command:   "sleep 30",
	}); err != nil {
		t.Fatalf("SaveBinding: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := mgr.Start(ctx, connectID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	status := waitForStatus(t, mgr, connectID, func(status model.UpstreamServiceStatus) bool {
		return status.Running && status.PID > 0
	})

	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	waitProcessGone(t, status.PID, 5*time.Second)

	if err := mgr.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := mgr.Start(ctx, connectID); !errors.Is(err, ErrManagerClosed) {
		t.Fatalf("Start after Close error = %v, want ErrManagerClosed", err)
	}
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: "other",
		Mode:      model.UpstreamModeCommand,
		Command:   "true",
	}); !errors.Is(err, ErrManagerClosed) {
		t.Fatalf("SaveBinding after Close error = %v, want ErrManagerClosed", err)
	}
}

func TestStopAllManaged(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeRunner{respond: func(_ string, args []string) (string, error) {
		switch args[1] {
		case "is-active":
			return "active\n", nil
		case "show":
			return "4242\n", nil
		}
		return "", nil
	}}
	mgr := newTestManager(t, dir, WithCommandRunner(runner.run))

	const commandID = "stop-all-command"
	childFile := filepath.Join(dir, "child.pid")
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: commandID,
		Mode:      model.UpstreamModeCommand,
		Command: fmt.Sprintf(`sleep 30 & echo $! > %s
wait`, shellQuote(childFile)),
	}); err != nil {
		t.Fatalf("save command binding: %v", err)
	}
	const systemdID = "stop-all-systemd"
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: systemdID,
		Mode:      model.UpstreamModeSystemdUser,
		Unit:      "vllm.service",
	}); err != nil {
		t.Fatalf("save systemd binding: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := mgr.Start(ctx, commandID); err != nil {
		t.Fatalf("Start command: %v", err)
	}
	commandStatus := waitForStatus(t, mgr, commandID, func(status model.UpstreamServiceStatus) bool {
		return status.Running && status.PID > 0
	})
	childPID := readPIDFile(t, childFile)
	if err := mgr.Start(ctx, systemdID); err != nil {
		t.Fatalf("Start systemd: %v", err)
	}

	if err := mgr.StopAllManaged(ctx); err != nil {
		t.Fatalf("StopAllManaged: %v", err)
	}
	waitProcessGone(t, commandStatus.PID, 5*time.Second)
	waitProcessGone(t, childPID, 5*time.Second)

	if !runner.calledWith("--user", "stop", "vllm.service") {
		t.Fatalf("systemd stop was not invoked; calls: %v", runner.verbs())
	}
}

type fakeCall struct {
	name string
	args []string
}

type fakeRunner struct {
	mu      sync.Mutex
	calls   []fakeCall
	respond func(name string, args []string) (string, error)
}

func (f *fakeRunner) run(_ context.Context, name string, args ...string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{name: name, args: append([]string(nil), args...)})
	respond := f.respond
	f.mu.Unlock()
	if respond != nil {
		return respond(name, args)
	}
	return "", nil
}

func (f *fakeRunner) verbs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.calls))
	for _, call := range f.calls {
		if len(call.args) >= 2 {
			out = append(out, call.args[1])
		}
	}
	return out
}

func (f *fakeRunner) calledWith(args ...string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call.name == "systemctl" && reflect.DeepEqual(call.args, args) {
			return true
		}
	}
	return false
}

func TestSystemdUserLifecycleAndStatus(t *testing.T) {
	runner := &fakeRunner{respond: func(_ string, args []string) (string, error) {
		if len(args) < 2 {
			return "", nil
		}
		switch args[1] {
		case "is-active":
			return "active\n", nil
		case "show":
			return " 4321 \n", nil
		}
		return "", nil
	}}
	mgr := newTestManager(t, t.TempDir(), WithCommandRunner(runner.run))

	const connectID = "systemd-lifecycle"
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: connectID,
		Mode:      model.UpstreamModeSystemdUser,
		Unit:      "vllm.service",
	}); err != nil {
		t.Fatalf("SaveBinding: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := mgr.Start(ctx, connectID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !runner.calledWith("--user", "start", "vllm.service") {
		t.Fatalf("start not invoked; calls: %v", runner.verbs())
	}

	status := mgr.Status(ctx, connectID)
	if !status.Bound || status.Binding == nil || status.Binding.Unit != "vllm.service" {
		t.Fatalf("unexpected systemd status binding: %+v", status)
	}
	if !status.Running || status.PID != 4321 {
		t.Fatalf("status running=%v pid=%d, want true/4321", status.Running, status.PID)
	}
	if status.LastExit != "active" {
		t.Fatalf("LastExit = %q, want active", status.LastExit)
	}
	if !runner.calledWith("--user", "is-active", "vllm.service") {
		t.Fatalf("is-active not invoked; calls: %v", runner.verbs())
	}
	if !runner.calledWith("--user", "show", "-p", "MainPID", "--value", "vllm.service") {
		t.Fatalf("show MainPID not invoked; calls: %v", runner.verbs())
	}

	if err := mgr.Stop(ctx, connectID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !runner.calledWith("--user", "stop", "vllm.service") {
		t.Fatalf("stop not invoked; calls: %v", runner.verbs())
	}
	if err := mgr.Restart(ctx, connectID); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if !runner.calledWith("--user", "restart", "vllm.service") {
		t.Fatalf("restart not invoked; calls: %v", runner.verbs())
	}

	wantVerbs := []string{"start", "is-active", "show", "stop", "restart"}
	if got := runner.verbs(); !reflect.DeepEqual(got, wantVerbs) {
		t.Fatalf("systemctl verbs = %v, want %v", got, wantVerbs)
	}
}

func TestSystemdUserErrorPropagation(t *testing.T) {
	runner := &fakeRunner{respond: func(_ string, args []string) (string, error) {
		if len(args) < 2 {
			return "", nil
		}
		switch args[1] {
		case "start":
			return "Job for broken.service failed", errors.New("exit status 1")
		case "stop":
			return "", errors.New("exit status 5")
		case "restart":
			return "", errors.New("exit status 1")
		case "is-active":
			return "", errors.New("exit status 4")
		}
		return "", nil
	}}
	mgr := newTestManager(t, t.TempDir(), WithCommandRunner(runner.run))

	const connectID = "systemd-broken"
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: connectID,
		Mode:      model.UpstreamModeSystemdUser,
		Unit:      "broken.service",
	}); err != nil {
		t.Fatalf("SaveBinding: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := mgr.Start(ctx, connectID)
	if err == nil {
		t.Fatal("Start succeeded, want error")
	}
	for _, want := range []string{"systemctl --user start broken.service", "Job for broken.service failed"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Start error = %q, want substring %q", err, want)
		}
	}
	if err := mgr.Stop(ctx, connectID); err == nil {
		t.Fatal("Stop succeeded, want error")
	}
	if err := mgr.Restart(ctx, connectID); err == nil {
		t.Fatal("Restart succeeded, want error")
	}

	status := mgr.Status(ctx, connectID)
	if status.Running {
		t.Fatalf("status running after failed is-active: %+v", status)
	}
	if !strings.Contains(status.LastError, "systemctl --user is-active broken.service") {
		t.Fatalf("LastError = %q, want is-active failure", status.LastError)
	}
}

func TestSystemdUserInactiveState(t *testing.T) {
	runner := &fakeRunner{respond: func(_ string, args []string) (string, error) {
		if len(args) >= 2 && args[1] == "is-active" {
			// systemctl exits non-zero for inactive units.
			return "inactive\n", errors.New("exit status 3")
		}
		return "", nil
	}}
	mgr := newTestManager(t, t.TempDir(), WithCommandRunner(runner.run))
	const connectID = "systemd-inactive"
	if err := mgr.SaveBinding(model.UpstreamBinding{
		ConnectID: connectID,
		Mode:      model.UpstreamModeSystemdUser,
		Unit:      "idle.service",
	}); err != nil {
		t.Fatalf("SaveBinding: %v", err)
	}

	status := mgr.Status(context.Background(), connectID)
	if status.Running {
		t.Fatalf("inactive unit reported running: %+v", status)
	}
	if status.LastError != "" {
		t.Fatalf("LastError = %q, want empty for inactive unit", status.LastError)
	}
	if status.LastExit != "inactive" {
		t.Fatalf("LastExit = %q, want inactive", status.LastExit)
	}
	if runner.calledWith("--user", "show", "-p", "MainPID", "--value", "idle.service") {
		t.Fatal("MainPID queried for an inactive unit")
	}
}

func TestStatusUnbound(t *testing.T) {
	mgr := New(t.TempDir())
	status := mgr.Status(context.Background(), "unknown")
	if status.Bound || status.Running || status.Binding != nil {
		t.Fatalf("unbound status = %+v, want zero value", status)
	}
	if err := mgr.Start(context.Background(), "unknown"); !errors.Is(err, ErrNotBound) {
		t.Fatalf("Start unbound error = %v, want ErrNotBound", err)
	}
	if err := mgr.Stop(context.Background(), "unknown"); !errors.Is(err, ErrNotBound) {
		t.Fatalf("Stop unbound error = %v, want ErrNotBound", err)
	}
}

func waitForStatus(t *testing.T, mgr *Manager, connectID string, pred func(model.UpstreamServiceStatus) bool) model.UpstreamServiceStatus {
	t.Helper()
	var last model.UpstreamServiceStatus
	requireEventually(t, 5*time.Second, "upstream status condition", func() bool {
		last = mgr.Status(context.Background(), connectID)
		return pred(last)
	})
	return last
}

func requireEventually(t *testing.T, timeout time.Duration, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if fn() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func readPIDFile(t *testing.T, path string) int {
	t.Helper()
	var pid int
	requireEventually(t, 5*time.Second, "child pid file", func() bool {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		value, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || value <= 0 {
			return false
		}
		pid = value
		return true
	})
	return pid
}

func waitProcessGone(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	requireEventually(t, timeout, fmt.Sprintf("process %d to exit", pid), func() bool {
		return !processAlive(pid)
	})
}

// processAlive reads /proc so zombies (already dead, awaiting reaping by init)
// do not count as running. On systems without procfs the process is assumed
// gone, which keeps the test helpers portable.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	closeParen := strings.LastIndex(string(data), ") ")
	if closeParen < 0 || closeParen+2 >= len(data) {
		return true
	}
	state := data[closeParen+2]
	return state != 'Z' && state != 'X'
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
