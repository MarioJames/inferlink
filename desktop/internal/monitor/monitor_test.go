package monitor

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MarioJames/inferlink/desktop/internal/model"
)

type fakeClient struct {
	mu      sync.Mutex
	binary  string
	version model.VersionInfo
	verErr  error

	fastFn    func() ([]model.InstanceStatus, error)
	checkFn   func() ([]model.InstanceStatus, error)
	fastHook  func()
	checkHook func()

	versionCalls int
	fastCalls    int
	checkCalls   int
}

func newFakeClient() *fakeClient {
	return &fakeClient{
		binary:  "/fake/inferlink",
		version: model.VersionInfo{OK: true, Version: "1.0.0", JSONContractVersion: model.MinJSONContractVersion},
	}
}

func (f *fakeClient) BinaryPath() string { return f.binary }

func (f *fakeClient) Version(context.Context) (model.VersionInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versionCalls++
	return f.version, f.verErr
}

func (f *fakeClient) List(_ context.Context, check bool) ([]model.InstanceStatus, error) {
	f.mu.Lock()
	var fn func() ([]model.InstanceStatus, error)
	var hook func()
	if check {
		f.checkCalls++
		fn, hook = f.checkFn, f.checkHook
	} else {
		f.fastCalls++
		fn, hook = f.fastFn, f.fastHook
	}
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if fn != nil {
		return fn()
	}
	return nil, nil
}

func (f *fakeClient) setVersion(version model.VersionInfo) {
	f.mu.Lock()
	f.version = version
	f.mu.Unlock()
}

func (f *fakeClient) setVersionError(err error) {
	f.mu.Lock()
	f.verErr = err
	f.mu.Unlock()
}

func (f *fakeClient) setFast(items ...model.InstanceStatus) {
	copied := append([]model.InstanceStatus(nil), items...)
	f.mu.Lock()
	f.fastFn = func() ([]model.InstanceStatus, error) { return copied, nil }
	f.mu.Unlock()
}

func (f *fakeClient) setCheck(items ...model.InstanceStatus) {
	copied := append([]model.InstanceStatus(nil), items...)
	f.mu.Lock()
	f.checkFn = func() ([]model.InstanceStatus, error) { return copied, nil }
	f.mu.Unlock()
}

func (f *fakeClient) setFastHook(hook func()) {
	f.mu.Lock()
	f.fastHook = hook
	f.mu.Unlock()
}

func (f *fakeClient) counts() (fast, check int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fastCalls, f.checkCalls
}

func (f *fakeClient) Status(context.Context, string, bool) (model.InstanceStatus, error) {
	return model.InstanceStatus{}, errors.New("not implemented")
}
func (f *fakeClient) Doctor(context.Context, string) (model.DoctorReport, error) {
	return model.DoctorReport{}, errors.New("not implemented")
}
func (f *fakeClient) Connect(context.Context, model.ConnectRequest) (model.ConnectResult, error) {
	return model.ConnectResult{}, errors.New("not implemented")
}
func (f *fakeClient) Start(context.Context, string, bool) (model.LifecycleResult, error) {
	return model.LifecycleResult{}, errors.New("not implemented")
}
func (f *fakeClient) Stop(context.Context, string, bool) (model.LifecycleResult, error) {
	return model.LifecycleResult{}, errors.New("not implemented")
}
func (f *fakeClient) Restart(context.Context, string, bool) (model.LifecycleResult, error) {
	return model.LifecycleResult{}, errors.New("not implemented")
}
func (f *fakeClient) Install(context.Context, string) (model.InstallResult, error) {
	return model.InstallResult{}, errors.New("not implemented")
}
func (f *fakeClient) Uninstall(context.Context, string, bool, bool) (model.UninstallResult, error) {
	return model.UninstallResult{}, errors.New("not implemented")
}
func (f *fakeClient) Remove(context.Context, string, bool) (model.RemoveResult, error) {
	return model.RemoveResult{}, errors.New("not implemented")
}
func (f *fakeClient) StreamLogs(context.Context, string, int) (model.LogStream, error) {
	return nil, errors.New("not implemented")
}

type fakeUpstream struct {
	mu       sync.Mutex
	statuses map[string]model.UpstreamServiceStatus
	calls    []string
}

func (f *fakeUpstream) GetBinding(string) (model.UpstreamBinding, bool) {
	return model.UpstreamBinding{}, false
}
func (f *fakeUpstream) SaveBinding(model.UpstreamBinding) error { return nil }
func (f *fakeUpstream) DeleteBinding(string) error              { return nil }

func (f *fakeUpstream) Status(_ context.Context, connectID string) model.UpstreamServiceStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, connectID)
	return f.statuses[connectID]
}

func (f *fakeUpstream) Start(context.Context, string) error   { return nil }
func (f *fakeUpstream) Stop(context.Context, string) error    { return nil }
func (f *fakeUpstream) Restart(context.Context, string) error { return nil }
func (f *fakeUpstream) Close() error                          { return nil }

func (f *fakeUpstream) calledIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func waitFor(t *testing.T, timeout time.Duration, description string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

func boolPtr(value bool) *bool { return &value }

func healthyInstance(id, name string) model.InstanceStatus {
	return model.InstanceStatus{
		ConnectID:      id,
		Name:           name,
		Running:        true,
		SessionsReady:  2,
		SessionsTarget: 2,
		UpstreamOK:     boolPtr(true),
		UpstreamDetail: "http://127.0.0.1:8000 GET /v1/models 200",
		RelayReachable: boolPtr(true),
		UpstreamProbe: &model.UpstreamProbe{
			State:     "ready",
			Detail:    "http://127.0.0.1:8000 GET /v1/models 200",
			CheckedAt: "2026-12-06T17:15:02+08:00",
		},
	}
}

func warnInstance(id, name string) model.InstanceStatus {
	instance := healthyInstance(id, name)
	instance.UpstreamOK = boolPtr(false)
	instance.UpstreamDetail = "connection refused"
	instance.UpstreamProbe = &model.UpstreamProbe{
		State:     "unreachable",
		Reason:    "connection_refused",
		Detail:    "http://127.0.0.1:8000 连接被拒绝",
		CheckedAt: "2026-12-06T17:15:02+08:00",
	}
	return instance
}

func runningOnlyInstance(id, name string) model.InstanceStatus {
	return model.InstanceStatus{
		ConnectID:      id,
		Name:           name,
		Running:        true,
		SessionsReady:  2,
		SessionsTarget: 2,
	}
}

func TestStartupValidatesJSONContract(t *testing.T) {
	t.Run("compatible", func(t *testing.T) {
		fake := newFakeClient()
		monitor := New(fake, nil, Options{FastInterval: 10 * time.Millisecond, CheckInterval: time.Hour})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		monitor.Start(ctx)
		defer monitor.Stop()

		waitFor(t, time.Second, "version info", func() bool {
			return monitor.Snapshot().CLIVersion != nil
		})
		snapshot := monitor.Snapshot()
		if snapshot.CLICompatError != "" {
			t.Fatalf("unexpected compatibility error: %q", snapshot.CLICompatError)
		}
		if snapshot.CLIPath != fake.BinaryPath() {
			t.Fatalf("CLIPath = %q, want %q", snapshot.CLIPath, fake.BinaryPath())
		}
	})

	t.Run("missing contract", func(t *testing.T) {
		fake := newFakeClient()
		fake.setVersion(model.VersionInfo{OK: true, Version: "0.8.0"})
		monitor := New(fake, nil, Options{FastInterval: 10 * time.Millisecond, CheckInterval: time.Hour})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		monitor.Start(ctx)
		defer monitor.Stop()

		waitFor(t, time.Second, "compatibility error", func() bool {
			return monitor.Snapshot().CLICompatError != ""
		})
		message := monitor.Snapshot().CLICompatError
		for _, fragment := range []string{"0.8.0", "JSON 契约版本", "升级 inferlink", "重启桌面端"} {
			if !containsText(message, fragment) {
				t.Fatalf("compatibility message %q missing %q", message, fragment)
			}
		}
	})

	t.Run("version probe failure", func(t *testing.T) {
		fake := newFakeClient()
		fake.setVersionError(errors.New("binary exploded"))
		monitor := New(fake, nil, Options{FastInterval: 10 * time.Millisecond, CheckInterval: time.Hour})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		monitor.Start(ctx)
		defer monitor.Stop()

		waitFor(t, time.Second, "compatibility error", func() bool {
			return monitor.Snapshot().CLICompatError != ""
		})
		message := monitor.Snapshot().CLICompatError
		for _, fragment := range []string{"binary exploded", "升级", "重启桌面端"} {
			if !containsText(message, fragment) {
				t.Fatalf("compatibility message %q missing %q", message, fragment)
			}
		}
	})
}

func TestFastRefreshPreservesProbeState(t *testing.T) {
	fake := newFakeClient()
	fake.setFast(runningOnlyInstance("abc", "本地实例"))
	fake.setCheck(healthyInstance("abc", "本地实例"))

	monitor := New(fake, nil, Options{FastInterval: 10 * time.Millisecond, CheckInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	monitor.Start(ctx)
	defer monitor.Stop()

	waitFor(t, 2*time.Second, "initial check with probe", func() bool {
		snapshot := monitor.Snapshot()
		return !snapshot.LastCheckAt.IsZero() && len(snapshot.Instances) == 1 && snapshot.Instances[0].UpstreamProbe != nil
	})

	fastBefore, checkBefore := fake.counts()
	waitFor(t, 2*time.Second, "a later fast refresh", func() bool {
		fast, _ := fake.counts()
		return fast > fastBefore
	})
	_, checkAfter := fake.counts()
	if checkAfter != checkBefore {
		t.Fatalf("check loop ran unexpectedly: before=%d after=%d", checkBefore, checkAfter)
	}

	snapshot := monitor.Snapshot()
	instance := snapshot.Instances[0]
	if instance.UpstreamProbe == nil || instance.UpstreamProbe.State != "ready" {
		t.Fatalf("fast refresh wiped the probe: %+v", instance.UpstreamProbe)
	}
	if instance.UpstreamOK == nil || !*instance.UpstreamOK {
		t.Fatalf("fast refresh wiped upstreamOk: %+v", instance.UpstreamOK)
	}
	if instance.UpstreamDetail == "" || instance.RelayReachable == nil || !*instance.RelayReachable {
		t.Fatalf("fast refresh wiped probe detail/relay state: %+v", instance)
	}
	if snapshot.LastCheckAt.IsZero() || snapshot.LastSyncAt.IsZero() {
		t.Fatalf("timestamps missing: %+v", snapshot)
	}
}

func TestInitialBaselineDoesNotNotifyAndTransitionsAreEdges(t *testing.T) {
	fake := newFakeClient()
	fake.setFast(runningOnlyInstance("abc", "本地实例"))
	fake.setCheck(warnInstance("abc", "本地实例"))

	monitor := New(fake, nil, Options{FastInterval: 10 * time.Millisecond, CheckInterval: time.Hour})
	transitions := make(chan model.StateTransition, 16)
	monitor.OnTransition(func(event model.StateTransition) { transitions <- event })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	monitor.Start(ctx)
	defer monitor.Stop()

	waitFor(t, 2*time.Second, "baseline check", func() bool {
		return !monitor.Snapshot().LastCheckAt.IsZero()
	})
	time.Sleep(40 * time.Millisecond)
	select {
	case event := <-transitions:
		t.Fatalf("startup produced a transition: %+v", event)
	default:
	}

	fake.setCheck(healthyInstance("abc", "本地实例"))
	monitor.Refresh(true)
	var recovered model.StateTransition
	select {
	case recovered = <-transitions:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for upstream recovery transition")
	}
	if recovered.From != model.HealthUpstreamWarn || recovered.To != model.HealthHealthy {
		t.Fatalf("unexpected transition: %+v", recovered)
	}
	if recovered.Title != "上游服务已恢复" || recovered.Body == "" || recovered.DisplayName != "本地实例" || recovered.OccurredAt.IsZero() {
		t.Fatalf("transition message incomplete: %+v", recovered)
	}

	_, checksBefore := fake.counts()
	monitor.Refresh(true)
	waitFor(t, 2*time.Second, "repeat check", func() bool {
		_, checks := fake.counts()
		return checks > checksBefore
	})
	time.Sleep(40 * time.Millisecond)
	select {
	case event := <-transitions:
		t.Fatalf("same health level produced another transition: %+v", event)
	default:
	}

	fake.setCheck(warnInstance("abc", "本地实例"))
	monitor.Refresh(true)
	var degraded model.StateTransition
	select {
	case degraded = <-transitions:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for upstream warning transition")
	}
	if degraded.From != model.HealthHealthy || degraded.To != model.HealthUpstreamWarn {
		t.Fatalf("unexpected transition: %+v", degraded)
	}
	if degraded.Title != "上游服务异常" || !containsText(degraded.Body, "本地实例") || !containsText(degraded.Body, "连接被拒绝") {
		t.Fatalf("unexpected warning message: %+v", degraded)
	}
}

func TestFastLoopDetectsTunnelErrors(t *testing.T) {
	fake := newFakeClient()
	fake.setFast(runningOnlyInstance("abc", "本地实例"))
	fake.setCheck(healthyInstance("abc", "本地实例"))

	monitor := New(fake, nil, Options{FastInterval: 10 * time.Millisecond, CheckInterval: time.Hour})
	transitions := make(chan model.StateTransition, 16)
	monitor.OnTransition(func(event model.StateTransition) { transitions <- event })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	monitor.Start(ctx)
	defer monitor.Stop()

	waitFor(t, 2*time.Second, "healthy baseline", func() bool {
		snapshot := monitor.Snapshot()
		return !snapshot.LastCheckAt.IsZero() && len(snapshot.Instances) == 1 && snapshot.Instances[0].Health() == model.HealthHealthy
	})

	broken := runningOnlyInstance("abc", "本地实例")
	broken.SessionsReady = 0
	fake.setFast(broken)

	var down model.StateTransition
	select {
	case down = <-transitions:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for tunnel error transition")
	}
	if down.From != model.HealthHealthy || down.To != model.HealthTunnelError {
		t.Fatalf("unexpected transition: %+v", down)
	}
	if down.Title != "隧道连接异常" || !containsText(down.Body, "0/2") {
		t.Fatalf("unexpected tunnel message: %+v", down)
	}

	fake.setFast(runningOnlyInstance("abc", "本地实例"))
	var up model.StateTransition
	select {
	case up = <-transitions:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for tunnel recovery transition")
	}
	if up.From != model.HealthTunnelError || up.To != model.HealthHealthy || up.Title != "隧道连接已恢复" {
		t.Fatalf("unexpected transition: %+v", up)
	}
}

func TestRefreshCoalescesBursts(t *testing.T) {
	fake := newFakeClient()
	fake.setFast()
	fake.setCheck()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	fake.setFastHook(func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	})

	monitor := New(fake, nil, Options{FastInterval: time.Hour, CheckInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	monitor.Start(ctx)
	defer monitor.Stop()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("initial fast refresh did not start")
	}
	for i := 0; i < 20; i++ {
		monitor.Refresh(false)
	}
	close(release)
	waitFor(t, 2*time.Second, "coalesced refresh", func() bool {
		fast, _ := fake.counts()
		return fast == 2
	})
	time.Sleep(50 * time.Millisecond)
	if fast, _ := fake.counts(); fast != 2 {
		t.Fatalf("burst of refreshes was not coalesced: fast calls = %d", fast)
	}
}

func TestSubscribeAndUnsubscribe(t *testing.T) {
	monitor := New(newFakeClient(), nil, Options{})
	received := make(chan model.Snapshot, 4)
	unsubscribe := monitor.Subscribe(func(snapshot model.Snapshot) { received <- snapshot })

	monitor.publish()
	select {
	case <-received:
	case <-time.After(time.Second):
		t.Fatal("subscriber did not receive the snapshot")
	}
	unsubscribe()
	unsubscribe()
	monitor.publish()
	select {
	case <-received:
		t.Fatal("unsubscribed callback was still invoked")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestCheckRefreshPopulatesUpstreamServices(t *testing.T) {
	fake := newFakeClient()
	fake.setFast()
	fake.setCheck(
		healthyInstance("one", "实例一"),
		healthyInstance("two", "实例二"),
	)
	upstream := &fakeUpstream{statuses: map[string]model.UpstreamServiceStatus{
		"one": {Bound: true, Running: true, PID: 123, Binding: &model.UpstreamBinding{ConnectID: "one", Mode: model.UpstreamModeCommand, Command: "vllm serve"}},
		"two": {Bound: false},
	}}

	monitor := New(fake, upstream, Options{FastInterval: time.Hour, CheckInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	monitor.Start(ctx)
	defer monitor.Stop()

	waitFor(t, 2*time.Second, "upstream services", func() bool {
		snapshot := monitor.Snapshot()
		return !snapshot.LastCheckAt.IsZero() && len(snapshot.UpstreamServices) == 2
	})
	snapshot := monitor.Snapshot()
	if got := snapshot.UpstreamServices["one"]; !got.Bound || !got.Running || got.PID != 123 || got.Binding == nil || got.Binding.Command != "vllm serve" {
		t.Fatalf("unexpected service status: %+v", got)
	}
	if got := snapshot.UpstreamServices["two"]; got.Bound {
		t.Fatalf("unexpected service status: %+v", got)
	}
	if got := upstream.calledIDs(); len(got) != 2 {
		t.Fatalf("upstream Status calls = %#v, want both instances", got)
	}
}

func TestCheckRefreshWithoutUpstreamManager(t *testing.T) {
	fake := newFakeClient()
	fake.setFast()
	fake.setCheck(healthyInstance("abc", "本地实例"))

	monitor := New(fake, nil, Options{FastInterval: time.Hour, CheckInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	monitor.Start(ctx)
	defer monitor.Stop()

	waitFor(t, 2*time.Second, "check refresh", func() bool {
		return !monitor.Snapshot().LastCheckAt.IsZero()
	})
	if services := monitor.Snapshot().UpstreamServices; services != nil {
		t.Fatalf("UpstreamServices = %#v, want nil without a manager", services)
	}
}

func TestSnapshotReturnsDeepCopy(t *testing.T) {
	monitor := New(newFakeClient(), nil, Options{})
	monitor.mu.Lock()
	monitor.snapshot.Instances = []model.InstanceStatus{healthyInstance("abc", "本地实例")}
	monitor.snapshot.UpstreamServices = map[string]model.UpstreamServiceStatus{
		"abc": {Bound: true, Binding: &model.UpstreamBinding{ConnectID: "abc"}, RecentLogs: []string{"line"}},
	}
	monitor.snapshot.CLIVersion = &model.VersionInfo{Version: "1.0.0"}
	monitor.mu.Unlock()

	snapshot := monitor.Snapshot()
	snapshot.Instances[0].Running = false
	snapshot.Instances[0].UpstreamProbe.State = "error"
	snapshot.Instances[0].UpstreamProbe.Models = append(snapshot.Instances[0].UpstreamProbe.Models, "mutated")
	*snapshot.Instances[0].UpstreamOK = false
	snapshot.UpstreamServices["abc"].Binding.Command = "mutated"
	snapshot.UpstreamServices["abc"].RecentLogs[0] = "mutated"
	snapshot.CLIVersion.Version = "mutated"

	again := monitor.Snapshot()
	instance := again.Instances[0]
	if !instance.Running || instance.UpstreamProbe == nil || instance.UpstreamProbe.State != "ready" {
		t.Fatalf("instance snapshot was not isolated: %+v", instance)
	}
	if instance.UpstreamOK == nil || !*instance.UpstreamOK {
		t.Fatalf("upstreamOk pointer was not isolated: %+v", instance.UpstreamOK)
	}
	if again.UpstreamServices["abc"].Binding == nil || again.UpstreamServices["abc"].Binding.Command != "" {
		t.Fatalf("upstream binding was not isolated: %+v", again.UpstreamServices["abc"])
	}
	if again.UpstreamServices["abc"].RecentLogs[0] != "line" {
		t.Fatalf("recent logs were not isolated: %+v", again.UpstreamServices["abc"].RecentLogs)
	}
	if again.CLIVersion == nil || again.CLIVersion.Version != "1.0.0" {
		t.Fatalf("version pointer was not isolated: %+v", again.CLIVersion)
	}
}

func TestRefreshBeforeStartIsSafe(t *testing.T) {
	monitor := New(newFakeClient(), nil, Options{})
	monitor.Refresh(false)
	monitor.Refresh(true)
	monitor.Stop()
}

func TestNilClientIsSafe(t *testing.T) {
	monitor := New(nil, nil, Options{FastInterval: time.Millisecond, CheckInterval: time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	monitor.Start(ctx)
	time.Sleep(10 * time.Millisecond)
	monitor.Stop()
	if snapshot := monitor.Snapshot(); snapshot.CLIPath != "" {
		t.Fatalf("unexpected CLIPath: %q", snapshot.CLIPath)
	}
}

func TestCompatibilityErrorMessages(t *testing.T) {
	message := compatibilityError(model.VersionInfo{Version: "0.7.0", JSONContractVersion: 0})
	for _, fragment := range []string{"0.7.0", "未声明", "升级 inferlink"} {
		if !containsText(message, fragment) {
			t.Fatalf("message %q missing %q", message, fragment)
		}
	}
	if message := compatibilityError(model.VersionInfo{Version: "1.0.0", JSONContractVersion: 1}); message != "" {
		t.Fatalf("compatible version produced error %q", message)
	}
}

func containsText(haystack, needle string) bool {
	return strings.Contains(haystack, needle)
}
