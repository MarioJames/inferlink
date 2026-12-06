package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MarioJames/inferlink/desktop/internal/model"
)

func fakeBinary(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "inferlink")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
	return path
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func argsRecorder(t *testing.T) (argsPath, prefix string) {
	t.Helper()
	argsPath = filepath.Join(t.TempDir(), "argv.txt")
	prefix = "printf '%s\\n' \"$@\" > " + shellQuote(argsPath) + "\n"
	return argsPath, prefix
}

func readArgs(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read recorded args: %v", err)
	}
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func waitLine(t *testing.T, lines <-chan string) string {
	t.Helper()
	select {
	case line, ok := <-lines:
		if !ok {
			t.Fatal("log stream closed before a line arrived")
		}
		return line
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a log line")
		return ""
	}
}

func waitClosed(t *testing.T, lines <-chan string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-lines:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("log stream channel was not closed")
		}
	}
}

func TestResolveBinaryExplicit(t *testing.T) {
	path := fakeBinary(t, "exit 0\n")
	got, err := ResolveBinary(path)
	if err != nil {
		t.Fatalf("ResolveBinary: %v", err)
	}
	if got != path {
		t.Fatalf("ResolveBinary = %q, want %q", got, path)
	}
}

func TestResolveBinaryEnvironment(t *testing.T) {
	path := fakeBinary(t, "exit 0\n")
	t.Setenv(envBinary, path)
	got, err := ResolveBinary("")
	if err != nil {
		t.Fatalf("ResolveBinary: %v", err)
	}
	if got != path {
		t.Fatalf("ResolveBinary = %q, want %q", got, path)
	}
}

func TestResolveBinaryRejectsBadExplicitPath(t *testing.T) {
	_, err := ResolveBinary(filepath.Join(t.TempDir(), "missing-inferlink"))
	if err == nil {
		t.Fatal("expected an error for a missing explicit binary")
	}
}

func TestResolveBinaryNotFound(t *testing.T) {
	t.Setenv(envBinary, "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if _, err := ResolveBinary(""); err == nil {
		t.Fatal("expected an error when no binary exists")
	}
}

func TestVersion(t *testing.T) {
	binary := fakeBinary(t, `cat <<'EOF'
{"ok":true,"version":"1.2.3","commit":"abc","buildDate":"2026-12-06","os":"linux","arch":"amd64","goVersion":"go1.27","jsonContractVersion":1}
EOF
`)
	client := NewClient(binary, "")
	info, err := client.Version(context.Background())
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if info.Version != "1.2.3" || info.JSONContractVersion != 1 || !info.OK {
		t.Fatalf("unexpected version info: %+v", info)
	}
	if client.BinaryPath() != binary {
		t.Fatalf("BinaryPath = %q", client.BinaryPath())
	}
}

func TestListPassesStateRootAndCheck(t *testing.T) {
	argsPath, prefix := argsRecorder(t)
	binary := fakeBinary(t, prefix+`cat <<'EOF'
[{"connectId":"abc","name":"local","stateDir":"/tmp/x","running":true,"sessionsReady":2,"sessionsTarget":2,"upstreamProbe":{"state":"ready","detail":"ok","checkedAt":"2026-12-06T17:15:02+08:00"}}]
EOF
`)
	client := NewClient(binary, "/tmp/state root")

	items, err := client.List(context.Background(), false)
	if err != nil {
		t.Fatalf("List(false): %v", err)
	}
	if len(items) != 1 || items[0].ConnectID != "abc" || items[0].UpstreamProbe == nil || items[0].UpstreamProbe.State != "ready" {
		t.Fatalf("unexpected list result: %+v", items)
	}
	want := []string{"list", "--json", "--state-root", "/tmp/state root"}
	if got := readArgs(t, argsPath); !reflect.DeepEqual(got, want) {
		t.Fatalf("list argv = %#v, want %#v", got, want)
	}

	if _, err := client.List(context.Background(), true); err != nil {
		t.Fatalf("List(true): %v", err)
	}
	got := readArgs(t, argsPath)
	if !contains(got, "--check") {
		t.Fatalf("list --check argv missing --check: %#v", got)
	}
}

func TestStatusArgs(t *testing.T) {
	argsPath, prefix := argsRecorder(t)
	binary := fakeBinary(t, prefix+`echo '{"connectId":"demo","stateDir":"/tmp/x","running":true,"sessionsReady":2,"sessionsTarget":2}'`)
	client := NewClient(binary, "")

	status, err := client.Status(context.Background(), "demo", true)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.ConnectID != "demo" || !status.Running {
		t.Fatalf("unexpected status: %+v", status)
	}
	want := []string{"status", "demo", "--check", "--json"}
	if got := readArgs(t, argsPath); !reflect.DeepEqual(got, want) {
		t.Fatalf("status argv = %#v, want %#v", got, want)
	}
}

func TestErrorEnvelopeFromStdout(t *testing.T) {
	binary := fakeBinary(t, `cat <<'EOF'
{"ok":false,"error":{"code":"PAIRING_REJECTED","message":"配对被拒绝","retryable":false,"hint":"请重新生成配对码"}}
EOF
exit 1
`)
	client := NewClient(binary, "")
	_, err := client.List(context.Background(), false)
	if err == nil {
		t.Fatal("expected an error")
	}
	var cliErr *model.CLIError
	if !errors.As(err, &cliErr) {
		t.Fatalf("error is %T, want *model.CLIError: %v", err, err)
	}
	if cliErr.Code != "PAIRING_REJECTED" || cliErr.Message != "配对被拒绝" || cliErr.ExitCode != 1 {
		t.Fatalf("unexpected CLI error: %+v", cliErr)
	}
	if !strings.Contains(cliErr.Hint, "配对码") {
		t.Fatalf("hint was not preserved: %+v", cliErr)
	}
}

func TestErrorFallbackToStderr(t *testing.T) {
	binary := fakeBinary(t, "printf '  daemon exploded  \\n' >&2\nexit 75\n")
	client := NewClient(binary, "")
	_, err := client.List(context.Background(), false)
	var cliErr *model.CLIError
	if !errors.As(err, &cliErr) {
		t.Fatalf("error is %T, want *model.CLIError: %v", err, err)
	}
	if cliErr.Message != "daemon exploded" || cliErr.ExitCode != 75 || cliErr.Code != "" {
		t.Fatalf("unexpected CLI error: %+v", cliErr)
	}
}

func TestTransportFailureIsNotCLIError(t *testing.T) {
	client := NewClient(filepath.Join(t.TempDir(), "does-not-exist"), "")
	_, err := client.List(context.Background(), false)
	if err == nil {
		t.Fatal("expected an error")
	}
	var cliErr *model.CLIError
	if errors.As(err, &cliErr) {
		t.Fatalf("start failure should not be a CLIError: %v", err)
	}
	if !strings.Contains(err.Error(), "执行 inferlink 失败") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestInvalidSuccessOutput(t *testing.T) {
	binary := fakeBinary(t, "printf 'not json\\n'\n")
	client := NewClient(binary, "")
	_, err := client.List(context.Background(), false)
	if err == nil || !strings.Contains(err.Error(), "解析 inferlink list 的 JSON 输出失败") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDoctorUnhealthyReportIsNotAnError(t *testing.T) {
	binary := fakeBinary(t, `cat <<'EOF'
{"stateDir":"/tmp/x","connectId":"abc","ok":false,"checks":[{"name":"relay","status":"fail","detail":"中继不可达"}]}
EOF
exit 1
`)
	client := NewClient(binary, "")
	report, err := client.Doctor(context.Background(), "abc")
	if err != nil {
		t.Fatalf("Doctor returned error for a valid unhealthy report: %v", err)
	}
	if report.OK || len(report.Checks) != 1 || report.Checks[0].Status != "fail" {
		t.Fatalf("unexpected report: %+v", report)
	}
	if report.ConnectID != "abc" {
		t.Fatalf("unexpected connect id: %+v", report)
	}
}

func TestDoctorEnvelopeIsAnError(t *testing.T) {
	binary := fakeBinary(t, `cat <<'EOF'
{"ok":false,"error":{"code":"NOT_FOUND","message":"实例不存在"}}
EOF
exit 1
`)
	client := NewClient(binary, "")
	_, err := client.Doctor(context.Background(), "missing")
	var cliErr *model.CLIError
	if !errors.As(err, &cliErr) || cliErr.Code != "NOT_FOUND" || cliErr.ExitCode != 1 {
		t.Fatalf("unexpected doctor error: %v", err)
	}
}

func TestConnectKeepsTokenOffArgv(t *testing.T) {
	argsPath, prefix := argsRecorder(t)
	stdinPath := filepath.Join(t.TempDir(), "stdin.txt")
	binary := fakeBinary(t, prefix+"cat > "+shellQuote(stdinPath)+`
cat <<'EOF'
{"ok":true,"connectId":"abc","stateDir":"/tmp/x","running":true}
EOF
`)
	client := NewClient(binary, "/tmp/root")
	req := model.ConnectRequest{
		Server:               "https://relay.example/inferlink",
		Token:                "SECRET-pairing-token",
		Upstream:             "http://127.0.0.1:8000",
		Name:                 "local-vllm",
		AllowManagementPaths: true,
	}
	result, err := client.Connect(context.Background(), req)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if result.ConnectID != "abc" || !result.Running {
		t.Fatalf("unexpected connect result: %+v", result)
	}

	args := readArgs(t, argsPath)
	joined := strings.Join(args, "\x00")
	if strings.Contains(joined, req.Token) {
		t.Fatalf("pairing token leaked into argv: %#v", args)
	}
	for _, flag := range []string{"connect", "--token-stdin", "--daemon", "--json", "--server", req.Server, "--upstream", req.Upstream, "--name", "local-vllm", "--allow-admin-paths", "--state-root", "/tmp/root"} {
		if !contains(args, flag) {
			t.Fatalf("connect argv missing %q: %#v", flag, args)
		}
	}
	stdin, err := os.ReadFile(stdinPath)
	if err != nil {
		t.Fatalf("read stdin capture: %v", err)
	}
	if string(stdin) != req.Token+"\n" {
		t.Fatalf("stdin = %q, want token plus newline", string(stdin))
	}
}

func TestConnectPairOnlyOmitsDaemon(t *testing.T) {
	argsPath, prefix := argsRecorder(t)
	binary := fakeBinary(t, prefix+"cat >/dev/null\n"+`echo '{"ok":true,"connectId":"abc","stateDir":"/tmp/x"}'`)
	client := NewClient(binary, "")
	_, err := client.Connect(context.Background(), model.ConnectRequest{
		Server:   "https://relay.example",
		Token:    "token",
		Upstream: "http://127.0.0.1:8000",
		PairOnly: true,
	})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	args := readArgs(t, argsPath)
	if contains(args, "--daemon") {
		t.Fatalf("pair-only connect must not pass --daemon: %#v", args)
	}
	if !contains(args, "--pair-only") || !contains(args, "--token-stdin") {
		t.Fatalf("pair-only flags missing: %#v", args)
	}
}

func TestLifecycleCommandArguments(t *testing.T) {
	tests := []struct {
		name     string
		call     func(client *Client) error
		expected []string
	}{
		{
			name: "start target",
			call: func(client *Client) error {
				result, err := client.Start(context.Background(), "demo", false)
				if err == nil && (result.Action != "start" || !result.OK) {
					t.Fatalf("unexpected start result: %+v", result)
				}
				return err
			},
			expected: []string{"start", "demo", "--json", "--state-root", "/root"},
		},
		{
			name: "stop all",
			call: func(client *Client) error {
				_, err := client.Stop(context.Background(), "", true)
				return err
			},
			expected: []string{"stop", "--all", "--json", "--state-root", "/root"},
		},
		{
			name: "restart target",
			call: func(client *Client) error {
				_, err := client.Restart(context.Background(), "demo", false)
				return err
			},
			expected: []string{"restart", "demo", "--json", "--state-root", "/root"},
		},
		{
			name: "install",
			call: func(client *Client) error {
				result, err := client.Install(context.Background(), "demo")
				if err == nil && !result.Enabled {
					t.Fatalf("unexpected install result: %+v", result)
				}
				return err
			},
			expected: []string{"install", "demo", "--json", "--state-root", "/root"},
		},
		{
			name: "uninstall",
			call: func(client *Client) error {
				_, err := client.Uninstall(context.Background(), "demo", true, true)
				return err
			},
			expected: []string{"uninstall", "demo", "--purge", "--local-only", "--json", "--state-root", "/root"},
		},
		{
			name: "remove local only",
			call: func(client *Client) error {
				_, err := client.Remove(context.Background(), "demo", true)
				return err
			},
			expected: []string{"remove", "demo", "--local-only", "--json", "--state-root", "/root"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			argsPath, prefix := argsRecorder(t)
			binary := fakeBinary(t, prefix+`case "$1" in
start|stop|restart) echo '{"ok":true,"action":"'"$1"'","results":[]}' ;;
install) echo '{"ok":true,"connectId":"demo","enabled":true}' ;;
uninstall) echo '{"ok":true,"connectId":"demo","removedUnit":true,"purged":true}' ;;
remove) echo '{"ok":true,"connectId":"demo","removed":true,"localOnly":true}' ;;
*) echo '{}' ;;
esac
`)
			client := NewClient(binary, "/root")
			if err := test.call(client); err != nil {
				t.Fatalf("%s: %v", test.name, err)
			}
			if got := readArgs(t, argsPath); !reflect.DeepEqual(got, test.expected) {
				t.Fatalf("argv = %#v, want %#v", got, test.expected)
			}
		})
	}
}

func TestStreamLogsLinesAndCleanClose(t *testing.T) {
	argsPath, prefix := argsRecorder(t)
	binary := fakeBinary(t, prefix+`trap 'exit 0' INT TERM
printf 'log one\nlog two\nlog three\n'
while :; do sleep 0.02; done
`)
	client := NewClient(binary, "/root")
	stream, err := client.StreamLogs(context.Background(), "demo", 25)
	if err != nil {
		t.Fatalf("StreamLogs: %v", err)
	}
	t.Cleanup(func() { _ = stream.Close() })

	for _, want := range []string{"log one", "log two", "log three"} {
		if got := waitLine(t, stream.Lines()); got != want {
			t.Fatalf("line = %q, want %q", got, want)
		}
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	waitClosed(t, stream.Lines())

	want := []string{"logs", "demo", "-n", "25", "-f", "--state-root", "/root"}
	if got := readArgs(t, argsPath); !reflect.DeepEqual(got, want) {
		t.Fatalf("logs argv = %#v, want %#v", got, want)
	}
}

func TestStreamLogsStopsOnContextCancel(t *testing.T) {
	binary := fakeBinary(t, `trap 'exit 0' INT TERM
printf 'before cancel\n'
while :; do sleep 0.02; done
`)
	client := NewClient(binary, "")
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := client.StreamLogs(ctx, "demo", 10)
	if err != nil {
		t.Fatalf("StreamLogs: %v", err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	if got := waitLine(t, stream.Lines()); got != "before cancel" {
		t.Fatalf("line = %q", got)
	}
	cancel()
	waitClosed(t, stream.Lines())
	if err := stream.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestStreamLogsStartFailure(t *testing.T) {
	client := NewClient(filepath.Join(t.TempDir(), "missing"), "")
	if _, err := client.StreamLogs(context.Background(), "demo", 10); err == nil {
		t.Fatal("expected an error for a missing binary")
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
