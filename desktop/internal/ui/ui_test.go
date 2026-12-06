package ui

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo/ui"
)

type fakeController struct {
	mu sync.Mutex

	snap  model.Snapshot
	calls []string

	removeCalls    []bool
	removeFailures int
	removeErr      error
	connectReqs    []model.ConnectRequest
	connectErr     error
	copied         []string
	openedWith     []string
	quit           bool
	bindingSaves   []model.UpstreamBinding
	bindingDeletes []string
	doctorReport   model.DoctorReport
	doctorErr      error
	lastLog        *fakeLogStream
	logTargets     []string
	refreshChecks  []bool
	autostartCalls []string
}

func (f *fakeController) Snapshot() model.Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneSnapshot(f.snap)
}

func (f *fakeController) record(call string) {
	f.calls = append(f.calls, call)
}

func (f *fakeController) called(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if len(call) >= len(prefix) && call[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

func (f *fakeController) Refresh(check bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshChecks = append(f.refreshChecks, check)
	f.record(fmt.Sprintf("Refresh(%v)", check))
}

func (f *fakeController) StartTunnel(target string, all bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("StartTunnel:" + target)
	return nil
}

func (f *fakeController) StopTunnel(target string, all bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("StopTunnel:" + target)
	return nil
}

func (f *fakeController) RestartTunnel(target string, all bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("RestartTunnel:" + target)
	return nil
}

func (f *fakeController) Connect(req model.ConnectRequest) (model.ConnectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Connect:" + req.Server)
	f.connectReqs = append(f.connectReqs, req)
	if f.connectErr != nil {
		return model.ConnectResult{}, f.connectErr
	}
	result := model.ConnectResult{OK: true, ConnectID: "newpair01", Domain: "newpair01.example.test"}
	f.snap.Instances = append(f.snap.Instances, model.InstanceStatus{
		Name: req.Name, ConnectID: result.ConnectID, Domain: result.Domain, Server: req.Server,
		Upstream: req.Upstream, Running: true, Mode: "daemon", PID: 4242,
		SessionsReady: 2, SessionsTarget: 2, StateDir: "/tmp/newpair01",
	})
	return result, nil
}

func (f *fakeController) SetAutostart(target string, enabled bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(fmt.Sprintf("SetAutostart:%s:%v", target, enabled))
	f.autostartCalls = append(f.autostartCalls, fmt.Sprintf("%s=%v", target, enabled))
	return nil
}

func (f *fakeController) RemoveTunnel(target string, localOnly bool) (model.RemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(fmt.Sprintf("RemoveTunnel:%s:%v", target, localOnly))
	f.removeCalls = append(f.removeCalls, localOnly)
	if f.removeFailures > 0 {
		f.removeFailures--
		err := f.removeErr
		if err == nil {
			err = &model.CLIError{
				Code:    "UNPAIR_FAILED",
				Message: "通知中继解绑失败：中继返回 HTTP 401 (CERT_INVALID)",
				Hint:    "证书可能已过期超过 30 天，可勾选「仅清理本地状态」继续移除",
			}
		}
		return model.RemoveResult{OK: false, ConnectID: target}, err
	}
	var kept []model.InstanceStatus
	for _, inst := range f.snap.Instances {
		if inst.ConnectID != target {
			kept = append(kept, inst)
		}
	}
	f.snap.Instances = kept
	delete(f.snap.UpstreamServices, target)
	return model.RemoveResult{OK: true, ConnectID: target, Removed: true, LocalOnly: localOnly}, nil
}

func (f *fakeController) RunDoctor(target string) (model.DoctorReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("RunDoctor:" + target)
	if f.doctorErr != nil {
		return model.DoctorReport{}, f.doctorErr
	}
	report := f.doctorReport
	if report.ConnectID == "" {
		report = sampleDoctorReport(target)
	}
	return report, nil
}

func (f *fakeController) OpenLogStream(ctx context.Context, target string, lines int) (model.LogStream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("OpenLogStream:" + target)
	f.logTargets = append(f.logTargets, target)
	stream := &fakeLogStream{lines: make(chan string, 64), closed: make(chan struct{})}
	f.lastLog = stream
	return stream, nil
}

func (f *fakeController) SaveUpstreamBinding(binding model.UpstreamBinding) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("SaveUpstreamBinding:" + binding.ConnectID)
	f.bindingSaves = append(f.bindingSaves, binding)
	return nil
}

func (f *fakeController) DeleteUpstreamBinding(connectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DeleteUpstreamBinding:" + connectID)
	f.bindingDeletes = append(f.bindingDeletes, connectID)
	return nil
}

func (f *fakeController) StartUpstreamService(connectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("StartUpstream:" + connectID)
	return nil
}

func (f *fakeController) StopUpstreamService(connectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("StopUpstream:" + connectID)
	return nil
}

func (f *fakeController) RestartUpstreamService(connectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("RestartUpstream:" + connectID)
	return nil
}

func (f *fakeController) CopyText(text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("CopyText")
	f.copied = append(f.copied, text)
	return nil
}

func (f *fakeController) OpenMainWindow(selectConnectID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("OpenMainWindow:" + selectConnectID)
	f.openedWith = append(f.openedWith, selectConnectID)
}

func (f *fakeController) QuitDesktop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("QuitDesktop")
	f.quit = true
}

func (f *fakeController) callCount(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, call := range f.calls {
		if len(call) >= len(prefix) && call[:len(prefix)] == prefix {
			n++
		}
	}
	return n
}

func (f *fakeController) logStream() *fakeLogStream {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastLog
}

func (f *fakeController) removeState() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]bool(nil), f.removeCalls...)
}

func (f *fakeController) connectState() []model.ConnectRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.ConnectRequest(nil), f.connectReqs...)
}

func (f *fakeController) savedBindings() []model.UpstreamBinding {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.UpstreamBinding(nil), f.bindingSaves...)
}

type fakeLogStream struct {
	lines  chan string
	closed chan struct{}
	once   sync.Once
}

func (s *fakeLogStream) Lines() <-chan string { return s.lines }

func (s *fakeLogStream) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func (s *fakeLogStream) push(line string) {
	select {
	case s.lines <- line:
	case <-s.closed:
	}
}

func cloneSnapshot(s model.Snapshot) model.Snapshot {
	out := s
	if s.CLIVersion != nil {
		v := *s.CLIVersion
		out.CLIVersion = &v
	}
	out.Instances = make([]model.InstanceStatus, len(s.Instances))
	for i, inst := range s.Instances {
		out.Instances[i] = inst
		if inst.UpstreamProbe != nil {
			probe := *inst.UpstreamProbe
			probe.Models = append([]string(nil), inst.UpstreamProbe.Models...)
			out.Instances[i].UpstreamProbe = &probe
		}
		if inst.CertExpiresAt != nil {
			cert := *inst.CertExpiresAt
			out.Instances[i].CertExpiresAt = &cert
		}
		if inst.StartedAt != nil {
			started := *inst.StartedAt
			out.Instances[i].StartedAt = &started
		}
	}
	out.UpstreamServices = make(map[string]model.UpstreamServiceStatus, len(s.UpstreamServices))
	for id, svc := range s.UpstreamServices {
		copied := svc
		if svc.Binding != nil {
			b := *svc.Binding
			copied.Binding = &b
		}
		copied.RecentLogs = append([]string(nil), svc.RecentLogs...)
		out.UpstreamServices[id] = copied
	}
	return out
}

func sampleInstance() model.InstanceStatus {
	cert := time.Date(2027, 1, 3, 7, 36, 0, 0, time.Local)
	return model.InstanceStatus{
		Name:           "本地 vLLM",
		ConnectID:      "6g6s4i8m1uzn",
		Domain:         "6g6s4i8m1uzn.124.174.70.107.sslip.io",
		Server:         "https://124.174.70.107/inferlink",
		Upstream:       "http://127.0.0.1:8000",
		StateDir:       "/home/me/.local/state/inferlink/6g6s4i8m1uzn",
		Running:        true,
		Mode:           "daemon",
		PID:            511635,
		SessionsReady:  2,
		SessionsTarget: 2,
		CertExpiresAt:  &cert,
		CertDaysLeft:   28,
	}
}

func unreachableProbe() *model.UpstreamProbe {
	return &model.UpstreamProbe{
		State:     "unreachable",
		Reason:    "connection_refused",
		Endpoint:  "http://127.0.0.1:8000",
		Detail:    "127.0.0.1:8000 端口无监听（推理服务未启动或已退出）",
		CheckedAt: "2026-12-06T17:15:02+08:00",
	}
}

func readyProbe() *model.UpstreamProbe {
	return &model.UpstreamProbe{
		State:     "ready",
		Engine:    "vllm",
		Models:    []string{"Qwen/Qwen2.5-72B-Instruct"},
		LatencyMs: 12,
		Endpoint:  "http://127.0.0.1:8000",
		Status:    200,
		Detail:    "上游就绪（2 个模型）",
		CheckedAt: "2026-12-06T17:15:02+08:00",
	}
}

func sampleDoctorReport(connectID string) model.DoctorReport {
	return model.DoctorReport{
		StateDir:  "/home/me/.local/state/inferlink/" + connectID,
		ConnectID: connectID,
		Name:      "本地 vLLM",
		OK:        false,
		Checks: []model.DoctorCheck{
			{Name: "cert", Status: "ok", Detail: "证书有效（剩余 28 天，到期 2027-01-03）"},
			{Name: "state", Status: "ok", Detail: "身份与指纹一致（SHA256:KToAnsF3+…）"},
			{Name: "process", Status: "ok", Detail: "运行中（pid=511635，模式=daemon，会话 2/2）"},
			{Name: "relay", Status: "ok", Detail: "中继可达（时钟偏差 570ms）"},
			{Name: "upstream", Status: "fail", Detail: "http://127.0.0.1:8000：dial tcp 127.0.0.1:8000: connection refused"},
		},
	}
}

func newTester(t *testing.T, f *fakeController, w, h int) (*AppView, *ui.Tester) {
	t.Helper()
	aw := NewAppView(f)
	tt := ui.NewTester(aw.MainView, w, h)
	return aw, tt
}

func waitFor(t *testing.T, tt *ui.Tester, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if condition() {
			tt.Frame()
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("等待状态超时，页面文本：%q", tt.Texts())
}

func TestEmptyStateShowsPairingCTA(t *testing.T) {
	f := &fakeController{}
	_, tt := newTester(t, f, 1040, 700)
	if !tt.HasText("还没有隧道实例") {
		t.Fatalf("缺少空态标题：%q", tt.Texts())
	}
	if !tt.HasText("新增隧道连接") {
		t.Fatalf("缺少配对按钮：%q", tt.Texts())
	}
}

func TestUpstreamUnreachableShowsPortDetail(t *testing.T) {
	inst := sampleInstance()
	inst.UpstreamProbe = unreachableProbe()
	f := &fakeController{snap: model.Snapshot{Instances: []model.InstanceStatus{inst}}}
	_, tt := newTester(t, f, 1100, 900)

	for _, want := range []string{
		"上游异常",
		"在线 2/2",
		"127.0.0.1:8000 端口无监听（推理服务未启动或已退出）",
		"未启动",
	} {
		if !tt.HasText(want) {
			t.Fatalf("缺少 %q：%q", want, tt.Texts())
		}
	}
}

func TestUpstreamReadyShowsEngineAndModel(t *testing.T) {
	inst := sampleInstance()
	inst.UpstreamProbe = readyProbe()
	f := &fakeController{snap: model.Snapshot{Instances: []model.InstanceStatus{inst}}}
	_, tt := newTester(t, f, 1100, 900)

	for _, want := range []string{"完全可用", "就绪", "vllm", "Qwen/Qwen2.5-72B-Instruct"} {
		if !tt.HasText(want) {
			t.Fatalf("缺少 %q：%q", want, tt.Texts())
		}
	}
}

func TestTunnelErrorShowsBanner(t *testing.T) {
	inst := sampleInstance()
	inst.UpstreamProbe = readyProbe()
	inst.SessionsReady = 0
	inst.LastError = "中继返回 HTTP 401 (CERT_INVALID)"
	f := &fakeController{snap: model.Snapshot{Instances: []model.InstanceStatus{inst}}}
	_, tt := newTester(t, f, 1040, 700)

	for _, want := range []string{"隧道异常", "中继返回 HTTP 401 (CERT_INVALID)", "在线 0/2"} {
		if !tt.HasText(want) {
			t.Fatalf("缺少 %q：%q", want, tt.Texts())
		}
	}
}

func TestBoundUpstreamServiceActions(t *testing.T) {
	inst := sampleInstance()
	inst.UpstreamProbe = unreachableProbe()
	binding := &model.UpstreamBinding{
		ConnectID: inst.ConnectID,
		Mode:      model.UpstreamModeCommand,
		Label:     "本地 vLLM",
		Command:   "vllm serve Qwen/Qwen2.5-72B-Instruct --port 8000",
		WorkDir:   "/home/me/models",
	}
	f := &fakeController{snap: model.Snapshot{
		Instances: []model.InstanceStatus{inst},
		UpstreamServices: map[string]model.UpstreamServiceStatus{
			inst.ConnectID: {
				Bound: true, Binding: binding, Running: false,
				RecentLogs: []string{"loading weights", "server listening on :8000"},
			},
		},
	}}
	_, tt := newTester(t, f, 1040, 700)

	for _, want := range []string{"启动上游服务", "停止上游服务", "重启上游服务", "编辑绑定", "本地推理服务托管"} {
		if !tt.HasText(want) {
			t.Fatalf("缺少 %q：%q", want, tt.Texts())
		}
	}

	if err := tt.Click("启动上游服务"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool { return f.callCount("StartUpstream:") == 1 })

	if err := tt.Click("停止上游服务"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool { return f.callCount("StopUpstream:") == 1 })
}

func TestUnpairFailedRevealsLocalOnlyRetry(t *testing.T) {
	inst := sampleInstance()
	inst.UpstreamProbe = readyProbe()
	f := &fakeController{
		snap:           model.Snapshot{Instances: []model.InstanceStatus{inst}},
		removeFailures: 1,
	}
	aw, tt := newTester(t, f, 1040, 700)

	if err := tt.Click("解绑并移除"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("解绑并移除隧道？") {
		t.Fatalf("确认弹窗未打开：%q", tt.Texts())
	}
	if err := tt.Click("确认解绑并移除"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("UNPAIR_FAILED") })

	if !tt.HasText("通知中继解绑失败") {
		t.Fatalf("缺少解绑失败详情：%q", tt.Texts())
	}
	if !tt.HasText("仅清理本地状态（--local-only）") {
		t.Fatalf("缺少 --local-only 重试入口：%q", tt.Texts())
	}
	if err := tt.Click("仅清理本地状态（--local-only）"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool {
		aw.mu.Lock()
		defer aw.mu.Unlock()
		return !aw.remove.open
	})
	got := f.removeState()
	if len(got) != 2 || got[0] || !got[1] {
		t.Fatalf("RemoveTunnel 调用 = %v，期望 [false true]", got)
	}
}

func TestFlyoutSummaryAlertAndActions(t *testing.T) {
	warn := sampleInstance()
	warn.ConnectID = "warn0001"
	warn.Name = "上游异常实例"
	warn.UpstreamProbe = unreachableProbe()

	healthy := sampleInstance()
	healthy.ConnectID = "ok000001"
	healthy.Name = "在线实例"
	healthy.UpstreamProbe = readyProbe()

	stopped := sampleInstance()
	stopped.ConnectID = "stop0001"
	stopped.Name = "已停止实例"
	stopped.Running = false
	stopped.SessionsReady = 0
	stopped.PID = 0

	f := &fakeController{snap: model.Snapshot{Instances: []model.InstanceStatus{healthy, warn, stopped}}}
	aw := NewAppView(f)
	tt := ui.NewTester(aw.FlyoutView, 380, 440)

	for _, want := range []string{
		"共 3 个实例 · 在线 1 · 上游异常 1",
		"127.0.0.1:8000 端口无监听（推理服务未启动或已退出）",
		"打开主窗口",
		"新增隧道",
		"退出桌面端",
	} {
		if !tt.HasText(want) {
			t.Fatalf("缺少 %q：%q", want, tt.Texts())
		}
	}
	if !tt.HasText("启动") || !tt.HasText("停止") {
		t.Fatalf("快捷启停按钮缺失：%q", tt.Texts())
	}
	if err := tt.Click("打开主窗口"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool { return f.callCount("OpenMainWindow:") >= 1 })
}

func TestConnectDrawerParsesAndClearsToken(t *testing.T) {
	f := &fakeController{}
	aw, tt := newTester(t, f, 1040, 700)

	if err := tt.Click("新增隧道连接"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	tt.Frame()
	command := "inferlink connect --server 'https://124.174.70.107/inferlink' --token 'tw1.abc.secret' --upstream http://127.0.0.1:8000 --name local-vllm -d"
	aw.mu.Lock()
	aw.connect.paste = command
	aw.mu.Unlock()
	tt.Frame()

	if err := tt.Click("解析命令"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	aw.mu.Lock()
	server, token, upstream, name := aw.connect.server, aw.connect.token, aw.connect.upstream, aw.connect.name
	aw.mu.Unlock()
	if server != "https://124.174.70.107/inferlink" || token != "tw1.abc.secret" ||
		upstream != "http://127.0.0.1:8000" || name != "local-vllm" {
		t.Fatalf("解析字段 = %q / %q / %q / %q", server, token, upstream, name)
	}

	if err := tt.Click("校验并连接"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool {
		aw.mu.Lock()
		defer aw.mu.Unlock()
		return !aw.connect.open && aw.connect.token == ""
	})
	if len(f.connectState()) != 1 {
		t.Fatalf("Connect 调用次数 = %d", len(f.connectState()))
	}
	req := f.connectState()[0]
	if req.Server == "" || req.Token != "tw1.abc.secret" || req.Upstream == "" || !req.Daemon {
		t.Fatalf("Connect 请求 = %+v", req)
	}
	aw.mu.Lock()
	defer aw.mu.Unlock()
	if aw.connect.paste != "" {
		t.Fatalf("成功后粘贴命令未清空：%q", aw.connect.paste)
	}
}

func TestLogTabStreamsPausesAndCloses(t *testing.T) {
	inst := sampleInstance()
	inst.UpstreamProbe = readyProbe()
	f := &fakeController{snap: model.Snapshot{Instances: []model.InstanceStatus{inst}}}
	_, tt := newTester(t, f, 1100, 900)

	if err := tt.Click("实时日志"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.lastLog != nil
	})
	stream := f.logStream()
	stream.push("上游不可达 http://127.0.0.1:8000：connection refused")
	stream.push("已连接 2 条会话")
	waitFor(t, tt, func() bool { return tt.HasText("已连接 2 条会话") })

	if err := tt.Click("暂停"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	stream.push("暂停期间的新行")
	time.Sleep(10 * time.Millisecond)
	tt.Frame()
	if tt.HasText("暂停期间的新行") {
		t.Fatalf("暂停后仍显示新日志：%q", tt.Texts())
	}
	if err := tt.Click("继续"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("暂停期间的新行") })

	if err := tt.Click("概览"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stream.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("切回概览后日志流没有 Close")
	}
}

func TestDoctorRunsAndShowsFiveChecks(t *testing.T) {
	inst := sampleInstance()
	inst.UpstreamProbe = unreachableProbe()
	f := &fakeController{snap: model.Snapshot{Instances: []model.InstanceStatus{inst}}}
	_, tt := newTester(t, f, 1100, 900)

	if err := tt.Click("体检诊断"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("重新体检"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("connection refused") })
	for _, want := range []string{"cert", "state", "process", "relay", "upstream", "connection refused", "FAIL"} {
		if !tt.HasText(want) {
			t.Fatalf("缺少 %q：%q", want, tt.Texts())
		}
	}
}

func TestRemoveGenericErrorStaysOpenWithoutRetry(t *testing.T) {
	inst := sampleInstance()
	inst.UpstreamProbe = readyProbe()
	f := &fakeController{
		snap:           model.Snapshot{Instances: []model.InstanceStatus{inst}},
		removeFailures: 1,
		removeErr:      errors.New("permission denied"),
	}
	_, tt := newTester(t, f, 1040, 700)

	if err := tt.Click("解绑并移除"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("确认解绑并移除"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("permission denied") })
	if tt.HasText("仅清理本地状态（--local-only）") {
		t.Fatal("普通错误不应展示 --local-only 重试")
	}
}

func TestCLICompatErrorIsProminent(t *testing.T) {
	f := &fakeController{snap: model.Snapshot{CLICompatError: "CLI JSON 契约版本 1 != 桌面端期望 2"}}
	_, tt := newTester(t, f, 1040, 700)
	if !tt.HasText("CLI 兼容性检查失败") || !tt.HasText("CLI JSON 契约版本 1 != 桌面端期望 2") {
		t.Fatalf("缺少兼容性告警：%q", tt.Texts())
	}
}

func TestBindingDrawerSavesCommand(t *testing.T) {
	inst := sampleInstance()
	inst.UpstreamProbe = unreachableProbe()
	f := &fakeController{snap: model.Snapshot{Instances: []model.InstanceStatus{inst}}}
	aw, tt := newTester(t, f, 1040, 700)

	if err := tt.Click("绑定本地启动命令"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	tt.Frame()
	aw.mu.Lock()
	aw.binding.command = "vllm serve Qwen/Qwen2.5-72B-Instruct --port 8000"
	aw.binding.label = "本地 vLLM"
	aw.binding.workDir = "/home/me/models"
	aw.mu.Unlock()
	tt.Frame()

	if err := tt.Click("保存绑定"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool { return len(f.savedBindings()) == 1 })
	saved := f.savedBindings()[0]
	if saved.ConnectID != inst.ConnectID || saved.Mode != model.UpstreamModeCommand ||
		saved.Command == "" || saved.Label != "本地 vLLM" || saved.WorkDir != "/home/me/models" {
		t.Fatalf("绑定 = %+v", saved)
	}
}

func TestMainViewResponsiveMinimum(t *testing.T) {
	inst := sampleInstance()
	inst.UpstreamProbe = unreachableProbe()
	f := &fakeController{snap: model.Snapshot{Instances: []model.InstanceStatus{inst}}}
	_, tt := newTester(t, f, 860, 580)
	if !tt.HasText("本地 vLLM") || !tt.HasText("上游异常") {
		t.Fatalf("窄窗口缺少详情：%q", tt.Texts())
	}
}

func TestDarkThemeRenders(t *testing.T) {
	inst := sampleInstance()
	inst.UpstreamProbe = readyProbe()
	f := &fakeController{snap: model.Snapshot{Instances: []model.InstanceStatus{inst}}}
	aw := NewAppView(f)
	tt := ui.NewTesterWith(aw.MainView, 1040, 700, ui.TesterOptions{Dark: true})
	for _, want := range []string{"inferlink Desktop", "完全可用", "Qwen/Qwen2.5-72B-Instruct"} {
		if !tt.HasText(want) {
			t.Fatalf("暗色主题缺少 %q：%q", want, tt.Texts())
		}
	}
}

func TestPublicNavigationHelpers(t *testing.T) {
	first := sampleInstance()
	first.UpstreamProbe = readyProbe()
	second := sampleInstance()
	second.ConnectID = "second01"
	second.Name = "第二个实例"
	second.Domain = "second01.example.test"
	second.UpstreamProbe = unreachableProbe()

	f := &fakeController{snap: model.Snapshot{Instances: []model.InstanceStatus{first, second}}}
	aw, tt := newTester(t, f, 1040, 700)
	if !tt.HasText(first.Domain) {
		t.Fatalf("默认未选中第一个实例：%q", tt.Texts())
	}

	aw.SelectInstance(second.ConnectID)
	tt.Frame()
	if !tt.HasText(second.Domain) {
		t.Fatalf("SelectInstance 未切换详情：%q", tt.Texts())
	}

	aw.OpenConnectDrawer()
	tt.Advance(time.Second)
	tt.Frame()
	if !tt.HasText("配对令牌（--token）") {
		t.Fatalf("OpenConnectDrawer 未打开抽屉：%q", tt.Texts())
	}

	aw.NotifyToast("success", "操作完成")
	waitFor(t, tt, func() bool { return tt.HasText("操作完成") })
}
