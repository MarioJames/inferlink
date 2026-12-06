package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MarioJames/inferlink/desktop/internal/cli"
	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/MarioJames/inferlink/desktop/internal/monitor"
	"github.com/MarioJames/inferlink/desktop/internal/upstreammgr"
	"github.com/egoist/mygo"
)

// --- icons -----------------------------------------------------------------

func TestHealthIconsDecodeAndDiffer(t *testing.T) {
	levels := []model.HealthLevel{
		model.HealthHealthy,
		model.HealthUpstreamWarn,
		model.HealthTunnelError,
		model.HealthStopped,
	}
	dominant := make(map[model.HealthLevel]string, len(levels))
	for _, level := range levels {
		data := healthIcon(level)
		if len(data) == 0 {
			t.Fatalf("healthIcon(%q) returned no data", level)
		}
		if !bytes.Equal(data, healthIcon(level)) {
			t.Fatalf("healthIcon(%q) is not cached deterministically", level)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("png.Decode(%q): %v", level, err)
		}
		if got := img.Bounds(); got.Dx() != iconSize || got.Dy() != iconSize {
			t.Fatalf("healthIcon(%q) size = %dx%d, want %dx%d", level, got.Dx(), got.Dy(), iconSize, iconSize)
		}
		colorKey, colors := dominantOpaqueColor(img)
		if colors == 0 {
			t.Fatalf("healthIcon(%q) is fully transparent", level)
		}
		dominant[level] = colorKey
	}

	seen := make(map[string]model.HealthLevel, len(levels))
	centers := make(map[string]model.HealthLevel, len(levels))
	for _, level := range levels {
		key := dominant[level]
		if previous, ok := seen[key]; ok {
			t.Fatalf("health icons %q and %q share dominant color %s", previous, level, key)
		}
		seen[key] = level

		img, err := png.Decode(bytes.NewReader(healthIcon(level)))
		if err != nil {
			t.Fatal(err)
		}
		center := color.NRGBAModel.Convert(img.At(iconSize/2, iconSize/2)).(color.NRGBA)
		if center.A != 0xff {
			t.Fatalf("healthIcon(%q) center is not opaque: %+v", level, center)
		}
		centerKey := fmt.Sprintf("%02x%02x%02x", center.R, center.G, center.B)
		if previous, ok := centers[centerKey]; ok {
			t.Fatalf("health icons %q and %q share center color %s", previous, level, centerKey)
		}
		centers[centerKey] = level
	}

	app := appWindowIcon()
	if len(app) == 0 {
		t.Fatal("appWindowIcon returned no data")
	}
	img, err := png.Decode(bytes.NewReader(app))
	if err != nil {
		t.Fatalf("png.Decode(app icon): %v", err)
	}
	if got := img.Bounds(); got.Dx() != iconSize || got.Dy() != iconSize {
		t.Fatalf("app icon size = %dx%d, want %dx%d", got.Dx(), got.Dy(), iconSize, iconSize)
	}
	appKey, colors := dominantOpaqueColor(img)
	if colors == 0 {
		t.Fatal("app icon is fully transparent")
	}
	if previous, ok := seen[appKey]; ok {
		t.Fatalf("app icon shares dominant color with health icon %q", previous)
	}
	if !bytes.Equal(healthIcon(model.HealthLevel("mystery")), healthIcon(model.HealthStopped)) {
		t.Fatal("unknown health level did not fall back to the stopped icon")
	}
}

func TestParseOptions(t *testing.T) {
	opts, err := parseOptions([]string{"--cli", "/opt/inferlink", "--state-root", "/var/lib/inferlink", "--start-hidden"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.cliPath != "/opt/inferlink" || opts.stateRoot != "/var/lib/inferlink" || !opts.startHidden {
		t.Fatalf("parseOptions = %+v", opts)
	}
	if _, err := parseOptions([]string{"--start-hidden", "unexpected"}); err == nil {
		t.Fatal("parseOptions accepted an unexpected positional argument")
	}
	if _, err := parseOptions([]string{"--help"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("parseOptions(--help) error = %v, want flag.ErrHelp", err)
	}
}

func dominantOpaqueColor(img image.Image) (string, int) {
	b := img.Bounds()
	counts := make(map[string]int)
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			if c.A < 128 {
				continue
			}
			key := fmt.Sprintf("%02x%02x%02x", c.R, c.G, c.B)
			counts[key]++
		}
	}
	best, bestCount := "", 0
	for key, count := range counts {
		if count > bestCount {
			best, bestCount = key, count
		}
	}
	return best, len(counts)
}

// --- tray menu -------------------------------------------------------------

func TestBuildTrayMenuEmptySnapshot(t *testing.T) {
	snap := model.Snapshot{}
	menu := mygo.NewMenu(buildTrayMenuItems(snap, trayActions{}))
	items := menu.Items()

	if !menuHasLabel(items, "共 0 个实例 · 暂无隧道") {
		t.Fatalf("missing empty summary, labels: %v", menuLabels(items))
	}
	for _, label := range []string{"打开快捷面板", "打开主窗口", "还没有已配对的隧道实例", "新增隧道连接…", "退出桌面端"} {
		if !menuHasLabel(items, label) {
			t.Errorf("empty menu missing %q; labels: %v", label, menuLabels(items))
		}
	}
	if item := findMenuItem(items, "open-flyout"); item == nil {
		t.Error("empty menu missing open-flyout item")
	}
	if item := findMenuItem(items, "open-main"); item == nil {
		t.Error("empty menu missing open-main item")
	}
	for _, item := range flattenMenu(items) {
		if strings.HasPrefix(item.ID, "instance-") {
			t.Errorf("empty menu unexpectedly has instance item %q", item.ID)
		}
	}
	if tooltip := trayTooltip(snap); !strings.Contains(tooltip, "inferlink Desktop") {
		t.Errorf("tooltip = %q, want app name", tooltip)
	}
}

func TestBuildTrayMenuHealthySnapshot(t *testing.T) {
	var calls []string
	actions := trayActions{
		showFlyout:    func() { calls = append(calls, "flyout") },
		openMain:      func(id string) { calls = append(calls, "main:"+id) },
		openConnect:   func() { calls = append(calls, "connect") },
		startTunnel:   func(id string) { calls = append(calls, "start:"+id) },
		stopTunnel:    func(id string) { calls = append(calls, "stop:"+id) },
		restartTunnel: func(id string) { calls = append(calls, "restart:"+id) },
		startUpstream: func(id string) { calls = append(calls, "upstream-start:"+id) },
		stopUpstream:  func(id string) { calls = append(calls, "upstream-stop:"+id) },
		quit:          func() { calls = append(calls, "quit") },
	}
	snap := model.Snapshot{
		Instances: []model.InstanceStatus{{
			ConnectID:      "cid-healthy",
			Name:           "lab-vllm",
			Running:        true,
			SessionsReady:  2,
			SessionsTarget: 2,
			UpstreamProbe:  &model.UpstreamProbe{State: "ready", Engine: "vllm", Models: []string{"qwen"}},
		}},
		UpstreamServices: map[string]model.UpstreamServiceStatus{
			"cid-healthy": {Bound: true, Running: false},
		},
	}
	menu := mygo.NewMenu(buildTrayMenuItems(snap, actions))
	items := menu.Items()

	if !menuHasLabel(items, "共 1 个实例 · 在线 1") {
		t.Fatalf("healthy summary missing; labels: %v", menuLabels(items))
	}
	instance := findMenuItem(items, "instance-cid-healthy")
	if instance == nil {
		t.Fatalf("missing instance submenu; labels: %v", menuLabels(items))
	}
	for _, label := range []string{"在线 · 会话 2/2", "重启隧道", "停止隧道", "启动本地推理服务", "打开详情"} {
		if !menuHasLabel(instance.Submenu, label) {
			t.Errorf("healthy submenu missing %q; labels: %v", label, menuLabels(instance.Submenu))
		}
	}
	if menuHasLabel(instance.Submenu, "启动隧道") {
		t.Error("running instance should not offer 启动隧道")
	}
	if menuHasLabel(instance.Submenu, "停止本地推理服务") {
		t.Error("stopped bound service should not offer 停止本地推理服务")
	}

	clickMenuItem(t, items, "open-flyout")
	clickMenuItem(t, items, "instance-cid-healthy-restart")
	clickMenuItem(t, items, "instance-cid-healthy-upstream")
	clickMenuItem(t, items, "connect")
	clickMenuItem(t, items, "quit")
	want := []string{"flyout", "restart:cid-healthy", "upstream-start:cid-healthy", "connect", "quit"}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("menu actions = %v, want %v", calls, want)
	}
}

func TestBuildTrayMenuUpstreamWarningWithRunningService(t *testing.T) {
	var calls []string
	actions := trayActions{
		stopUpstream:  func(id string) { calls = append(calls, "upstream-stop:"+id) },
		startUpstream: func(id string) { calls = append(calls, "upstream-start:"+id) },
	}
	snap := model.Snapshot{
		Instances: []model.InstanceStatus{{
			ConnectID:      "cid-warn",
			Name:           "lab-warn",
			Running:        true,
			SessionsReady:  1,
			SessionsTarget: 1,
			UpstreamProbe:  &model.UpstreamProbe{State: "unreachable"},
			UpstreamOK:     boolPtr(false),
		}},
		UpstreamServices: map[string]model.UpstreamServiceStatus{
			"cid-warn": {Bound: true, Running: true},
		},
	}
	menu := mygo.NewMenu(buildTrayMenuItems(snap, actions))
	items := menu.Items()

	if !menuHasLabel(items, "共 1 个实例 · 在线 0 · 上游异常 1") {
		t.Fatalf("warning summary wrong; labels: %v", menuLabels(items))
	}
	instance := findMenuItem(items, "instance-cid-warn")
	if instance == nil {
		t.Fatalf("missing warning instance submenu; labels: %v", menuLabels(items))
	}
	if !menuHasLabel(instance.Submenu, "上游异常（unreachable） · 会话 1/1") {
		t.Errorf("warning status label wrong; labels: %v", menuLabels(instance.Submenu))
	}
	for _, label := range []string{"重启隧道", "停止隧道", "停止本地推理服务"} {
		if !menuHasLabel(instance.Submenu, label) {
			t.Errorf("warning submenu missing %q; labels: %v", label, menuLabels(instance.Submenu))
		}
	}
	if menuHasLabel(instance.Submenu, "启动本地推理服务") {
		t.Error("running bound service should not offer 启动本地推理服务")
	}
	clickMenuItem(t, items, "instance-cid-warn-upstream")
	if len(calls) != 1 || calls[0] != "upstream-stop:cid-warn" {
		t.Fatalf("upstream action calls = %v, want [upstream-stop:cid-warn]", calls)
	}
}

func TestBuildTrayMenuStoppedInstance(t *testing.T) {
	snap := model.Snapshot{Instances: []model.InstanceStatus{{
		ConnectID: "cid-stopped",
		Name:      "offline",
	}}}
	menu := mygo.NewMenu(buildTrayMenuItems(snap, trayActions{}))
	instance := findMenuItem(menu.Items(), "instance-cid-stopped")
	if instance == nil {
		t.Fatalf("missing stopped submenu; labels: %v", menuLabels(menu.Items()))
	}
	if !menuHasLabel(instance.Submenu, "启动隧道") {
		t.Errorf("stopped submenu missing 启动隧道; labels: %v", menuLabels(instance.Submenu))
	}
	if menuHasLabel(instance.Submenu, "停止隧道") || menuHasLabel(instance.Submenu, "重启隧道") {
		t.Errorf("stopped submenu should not offer running actions; labels: %v", menuLabels(instance.Submenu))
	}
}

func TestTrayMenuKeyTracksVisibleState(t *testing.T) {
	base := model.Snapshot{Instances: []model.InstanceStatus{{
		ConnectID: "cid", Running: true, SessionsReady: 1, SessionsTarget: 1,
	}}}
	changed := model.Snapshot{Instances: []model.InstanceStatus{{
		ConnectID: "cid", Running: true, SessionsReady: 0, SessionsTarget: 1,
	}}}
	if trayMenuKey(base) == trayMenuKey(changed) {
		t.Fatal("trayMenuKey did not change with session state")
	}
}

func menuHasLabel(items []*mygo.MenuItem, label string) bool {
	for _, item := range flattenMenu(items) {
		if item.Label == label {
			return true
		}
	}
	return false
}

func menuLabels(items []*mygo.MenuItem) []string {
	var labels []string
	for _, item := range flattenMenu(items) {
		labels = append(labels, item.Label)
	}
	return labels
}

func flattenMenu(items []*mygo.MenuItem) []*mygo.MenuItem {
	var out []*mygo.MenuItem
	for _, item := range items {
		out = append(out, item)
		out = append(out, flattenMenu(item.Submenu)...)
	}
	return out
}

func findMenuItem(items []*mygo.MenuItem, id string) *mygo.MenuItem {
	for _, item := range flattenMenu(items) {
		if item.ID == id {
			return item
		}
	}
	return nil
}

func clickMenuItem(t *testing.T, items []*mygo.MenuItem, id string) {
	t.Helper()
	item := findMenuItem(items, id)
	if item == nil {
		t.Fatalf("menu item %q not found", id)
	}
	if item.Click == nil {
		t.Fatalf("menu item %q has no click handler", id)
	}
	item.Click(item, nil)
}

func boolPtr(value bool) *bool { return &value }

// --- controller unit tests -------------------------------------------------

type fakeMonitor struct {
	mu        sync.Mutex
	snapshot  model.Snapshot
	refreshes []bool
}

func (f *fakeMonitor) Snapshot() model.Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snapshot
}

func (f *fakeMonitor) Refresh(check bool) {
	f.mu.Lock()
	f.refreshes = append(f.refreshes, check)
	f.mu.Unlock()
}

func (f *fakeMonitor) refreshCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.refreshes)
}

type fakeCLIClient struct {
	binaryPath string

	versionFn   func(context.Context) (model.VersionInfo, error)
	listFn      func(context.Context, bool) ([]model.InstanceStatus, error)
	statusFn    func(context.Context, string, bool) (model.InstanceStatus, error)
	doctorFn    func(context.Context, string) (model.DoctorReport, error)
	connectFn   func(context.Context, model.ConnectRequest) (model.ConnectResult, error)
	startFn     func(context.Context, string, bool) (model.LifecycleResult, error)
	stopFn      func(context.Context, string, bool) (model.LifecycleResult, error)
	restartFn   func(context.Context, string, bool) (model.LifecycleResult, error)
	installFn   func(context.Context, string) (model.InstallResult, error)
	uninstallFn func(context.Context, string, bool, bool) (model.UninstallResult, error)
	removeFn    func(context.Context, string, bool) (model.RemoveResult, error)
	logsFn      func(context.Context, string, int) (model.LogStream, error)
}

func (f *fakeCLIClient) BinaryPath() string {
	if f.binaryPath == "" {
		return "/fake/inferlink"
	}
	return f.binaryPath
}

func (f *fakeCLIClient) Version(ctx context.Context) (model.VersionInfo, error) {
	if f.versionFn != nil {
		return f.versionFn(ctx)
	}
	return model.VersionInfo{}, nil
}

func (f *fakeCLIClient) List(ctx context.Context, check bool) ([]model.InstanceStatus, error) {
	if f.listFn != nil {
		return f.listFn(ctx, check)
	}
	return nil, nil
}

func (f *fakeCLIClient) Status(ctx context.Context, target string, check bool) (model.InstanceStatus, error) {
	if f.statusFn != nil {
		return f.statusFn(ctx, target, check)
	}
	return model.InstanceStatus{}, nil
}

func (f *fakeCLIClient) Doctor(ctx context.Context, target string) (model.DoctorReport, error) {
	if f.doctorFn != nil {
		return f.doctorFn(ctx, target)
	}
	return model.DoctorReport{}, nil
}

func (f *fakeCLIClient) Connect(ctx context.Context, req model.ConnectRequest) (model.ConnectResult, error) {
	if f.connectFn != nil {
		return f.connectFn(ctx, req)
	}
	return model.ConnectResult{}, nil
}

func (f *fakeCLIClient) Start(ctx context.Context, target string, all bool) (model.LifecycleResult, error) {
	if f.startFn != nil {
		return f.startFn(ctx, target, all)
	}
	return model.LifecycleResult{}, nil
}

func (f *fakeCLIClient) Stop(ctx context.Context, target string, all bool) (model.LifecycleResult, error) {
	if f.stopFn != nil {
		return f.stopFn(ctx, target, all)
	}
	return model.LifecycleResult{}, nil
}

func (f *fakeCLIClient) Restart(ctx context.Context, target string, all bool) (model.LifecycleResult, error) {
	if f.restartFn != nil {
		return f.restartFn(ctx, target, all)
	}
	return model.LifecycleResult{}, nil
}

func (f *fakeCLIClient) Install(ctx context.Context, target string) (model.InstallResult, error) {
	if f.installFn != nil {
		return f.installFn(ctx, target)
	}
	return model.InstallResult{}, nil
}

func (f *fakeCLIClient) Uninstall(ctx context.Context, target string, purge, localOnly bool) (model.UninstallResult, error) {
	if f.uninstallFn != nil {
		return f.uninstallFn(ctx, target, purge, localOnly)
	}
	return model.UninstallResult{}, nil
}

func (f *fakeCLIClient) Remove(ctx context.Context, target string, localOnly bool) (model.RemoveResult, error) {
	if f.removeFn != nil {
		return f.removeFn(ctx, target, localOnly)
	}
	return model.RemoveResult{}, nil
}

func (f *fakeCLIClient) StreamLogs(ctx context.Context, target string, lines int) (model.LogStream, error) {
	if f.logsFn != nil {
		return f.logsFn(ctx, target, lines)
	}
	return nil, nil
}

var _ model.CLIClient = (*fakeCLIClient)(nil)

type fakeUpstreamManager struct {
	mu       sync.Mutex
	bindings map[string]model.UpstreamBinding
	calls    []string
	closed   bool
}

func (f *fakeUpstreamManager) record(call string) {
	f.calls = append(f.calls, call)
}

func (f *fakeUpstreamManager) GetBinding(connectID string) (model.UpstreamBinding, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	binding, ok := f.bindings[connectID]
	return binding, ok
}

func (f *fakeUpstreamManager) SaveBinding(binding model.UpstreamBinding) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bindings == nil {
		f.bindings = map[string]model.UpstreamBinding{}
	}
	f.bindings[binding.ConnectID] = binding
	f.record("save:" + binding.ConnectID)
	return nil
}

func (f *fakeUpstreamManager) DeleteBinding(connectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.bindings, connectID)
	f.record("delete:" + connectID)
	return nil
}

func (f *fakeUpstreamManager) Status(context.Context, string) model.UpstreamServiceStatus {
	return model.UpstreamServiceStatus{}
}

func (f *fakeUpstreamManager) Start(_ context.Context, connectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("start:" + connectID)
	return nil
}

func (f *fakeUpstreamManager) Stop(_ context.Context, connectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("stop:" + connectID)
	return nil
}

func (f *fakeUpstreamManager) Restart(_ context.Context, connectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("restart:" + connectID)
	return nil
}

func (f *fakeUpstreamManager) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	f.record("close")
	return nil
}

func (f *fakeUpstreamManager) callsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

var _ model.UpstreamManager = (*fakeUpstreamManager)(nil)

func TestControllerConnectAutostartNonFatal(t *testing.T) {
	var installTargets []string
	client := &fakeCLIClient{
		connectFn: func(ctx context.Context, req model.ConnectRequest) (model.ConnectResult, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("Connect received an unbounded context")
			}
			if !req.EnableAutostart {
				t.Error("Connect request lost EnableAutostart")
			}
			return model.ConnectResult{OK: true, ConnectID: "cid-42", Name: "lab"}, nil
		},
		installFn: func(ctx context.Context, target string) (model.InstallResult, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("Install received an unbounded context")
			}
			installTargets = append(installTargets, target)
			return model.InstallResult{}, errors.New("systemd --user unavailable")
		},
	}
	mon := &fakeMonitor{}
	manager := &fakeUpstreamManager{bindings: map[string]model.UpstreamBinding{}}
	controller := newDesktopController(client, mon, manager)
	var notices []string
	controller.notify = func(kind, message string) {
		notices = append(notices, kind+":"+message)
	}

	result, err := controller.Connect(model.ConnectRequest{
		Server:          "https://relay.example",
		Token:           "secret",
		Upstream:        "http://127.0.0.1:8000",
		EnableAutostart: true,
	})
	if err != nil {
		t.Fatalf("Connect returned an error for a successful pairing: %v", err)
	}
	if result.ConnectID != "cid-42" {
		t.Fatalf("Connect result ConnectID = %q, want cid-42", result.ConnectID)
	}
	if len(installTargets) != 1 || installTargets[0] != "cid-42" {
		t.Fatalf("Install targets = %v, want [cid-42]", installTargets)
	}
	if len(notices) != 1 {
		t.Fatalf("notices = %v, want one autostart warning", notices)
	}
	if !strings.HasPrefix(notices[0], "warning:") ||
		!strings.Contains(notices[0], "已连接") ||
		!strings.Contains(notices[0], "开机自启") {
		t.Fatalf("autostart warning = %q, want non-fatal warning", notices[0])
	}
	if mon.refreshCount() != 1 {
		t.Fatalf("refresh count = %d, want 1", mon.refreshCount())
	}
}

func TestControllerConnectFailureDoesNotInstall(t *testing.T) {
	installCalled := false
	client := &fakeCLIClient{
		connectFn: func(context.Context, model.ConnectRequest) (model.ConnectResult, error) {
			return model.ConnectResult{}, errors.New("pairing rejected")
		},
		installFn: func(context.Context, string) (model.InstallResult, error) {
			installCalled = true
			return model.InstallResult{}, nil
		},
	}
	mon := &fakeMonitor{}
	controller := newDesktopController(client, mon, &fakeUpstreamManager{})

	if _, err := controller.Connect(model.ConnectRequest{EnableAutostart: true}); err == nil {
		t.Fatal("Connect succeeded despite a pairing failure")
	}
	if installCalled {
		t.Fatal("Install was called after a failed pairing")
	}
	if mon.refreshCount() != 1 {
		t.Fatalf("refresh count = %d after failed connect, want 1", mon.refreshCount())
	}
}

func TestControllerDelegatesOperationsAndRefreshes(t *testing.T) {
	checkDeadline := func(name string, ctx context.Context) {
		t.Helper()
		if _, ok := ctx.Deadline(); !ok {
			t.Errorf("%s received an unbounded context", name)
		}
	}
	client := &fakeCLIClient{
		startFn: func(ctx context.Context, target string, all bool) (model.LifecycleResult, error) {
			checkDeadline("Start", ctx)
			if target != "cid" || all {
				t.Errorf("Start(%q, %t), want (cid, false)", target, all)
			}
			return model.LifecycleResult{OK: true}, nil
		},
		stopFn: func(ctx context.Context, target string, all bool) (model.LifecycleResult, error) {
			checkDeadline("Stop", ctx)
			return model.LifecycleResult{OK: true}, nil
		},
		restartFn: func(ctx context.Context, target string, all bool) (model.LifecycleResult, error) {
			checkDeadline("Restart", ctx)
			return model.LifecycleResult{OK: true}, nil
		},
		installFn: func(ctx context.Context, target string) (model.InstallResult, error) {
			checkDeadline("Install", ctx)
			return model.InstallResult{OK: true}, nil
		},
		uninstallFn: func(ctx context.Context, target string, purge, localOnly bool) (model.UninstallResult, error) {
			checkDeadline("Uninstall", ctx)
			if purge || localOnly {
				t.Errorf("SetAutostart(false) used purge=%t localOnly=%t, want false/false", purge, localOnly)
			}
			return model.UninstallResult{OK: true}, nil
		},
		removeFn: func(ctx context.Context, target string, localOnly bool) (model.RemoveResult, error) {
			checkDeadline("Remove", ctx)
			if !localOnly {
				t.Error("Remove lost localOnly=true")
			}
			return model.RemoveResult{OK: true, Removed: true}, nil
		},
		doctorFn: func(ctx context.Context, target string) (model.DoctorReport, error) {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("Doctor received an unbounded context")
			}
			if remaining := time.Until(deadline); remaining <= 10*time.Second || remaining > defaultDoctorTimeout {
				t.Errorf("Doctor deadline remaining = %s, want <= %s", remaining, defaultDoctorTimeout)
			}
			return model.DoctorReport{OK: true}, nil
		},
	}
	mon := &fakeMonitor{}
	manager := &fakeUpstreamManager{bindings: map[string]model.UpstreamBinding{}}
	controller := newDesktopController(client, mon, manager)

	if err := controller.StartTunnel("cid", false); err != nil {
		t.Fatal(err)
	}
	if err := controller.StopTunnel("cid", false); err != nil {
		t.Fatal(err)
	}
	if err := controller.RestartTunnel("cid", false); err != nil {
		t.Fatal(err)
	}
	if err := controller.SetAutostart("cid", true); err != nil {
		t.Fatal(err)
	}
	if err := controller.SetAutostart("cid", false); err != nil {
		t.Fatal(err)
	}
	if result, err := controller.RemoveTunnel("cid", true); err != nil || !result.Removed {
		t.Fatalf("RemoveTunnel = %+v, %v", result, err)
	}
	if _, err := controller.RunDoctor("cid"); err != nil {
		t.Fatal(err)
	}
	if err := controller.SaveUpstreamBinding(model.UpstreamBinding{
		ConnectID: "cid", Mode: model.UpstreamModeCommand, Command: "sleep 1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := controller.DeleteUpstreamBinding("cid"); err != nil {
		t.Fatal(err)
	}
	if err := controller.StartUpstreamService("cid"); err != nil {
		t.Fatal(err)
	}
	if err := controller.StopUpstreamService("cid"); err != nil {
		t.Fatal(err)
	}
	if err := controller.RestartUpstreamService("cid"); err != nil {
		t.Fatal(err)
	}

	wantCalls := []string{
		"save:cid", "delete:cid", "start:cid", "stop:cid", "restart:cid",
	}
	if got := manager.callsSnapshot(); strings.Join(got, "|") != strings.Join(wantCalls, "|") {
		t.Fatalf("upstream manager calls = %v, want %v", got, wantCalls)
	}
	// Three tunnel lifecycle calls, two autostart calls, remove and five
	// upstream-manager mutations all refresh the monitor. Doctor is a read and
	// does not trigger a refresh.
	const wantRefreshes = 11
	if got := mon.refreshCount(); got != wantRefreshes {
		t.Fatalf("refresh count = %d, want %d", got, wantRefreshes)
	}
	for _, check := range mon.refreshes {
		if !check {
			t.Fatal("operation refresh used check=false, want a full check")
		}
	}
}

func TestControllerSnapshotCopyAndShell(t *testing.T) {
	mon := &fakeMonitor{snapshot: model.Snapshot{
		Instances: []model.InstanceStatus{{ConnectID: "cid", Name: "alpha"}},
	}}
	controller := newDesktopController(&fakeCLIClient{}, mon, &fakeUpstreamManager{})

	got := controller.Snapshot()
	if len(got.Instances) != 1 || got.Instances[0].Name != "alpha" {
		t.Fatalf("Snapshot = %+v, want the fake monitor snapshot", got)
	}

	var copied string
	controller.clipboard = func(text string) { copied = text }
	if err := controller.CopyText("hello, 世界"); err != nil {
		t.Fatal(err)
	}
	if copied != "hello, 世界" {
		t.Fatalf("clipboard = %q", copied)
	}

	var opened, quit bool
	controller.openMain = func(connectID string) {
		opened = connectID != ""
	}
	controller.quit = func() { quit = true }
	controller.OpenMainWindow("cid-1")
	if !opened {
		t.Fatal("OpenMainWindow did not reach the shell callback")
	}
	controller.QuitDesktop()
	if !quit {
		t.Fatal("QuitDesktop did not reach the shell callback")
	}
}

func TestControllerUsesBoundedDefaults(t *testing.T) {
	controller := newDesktopController(&fakeCLIClient{}, &fakeMonitor{}, &fakeUpstreamManager{})
	if controller.operationTimeout != 30*time.Second {
		t.Errorf("operation timeout = %s, want 30s", controller.operationTimeout)
	}
	if controller.doctorTimeout != 15*time.Second {
		t.Errorf("doctor timeout = %s, want 15s", controller.doctorTimeout)
	}
}

func TestControllerMissingBinaryFailsClearly(t *testing.T) {
	mon := &fakeMonitor{}
	controller := newDesktopController(&fakeCLIClient{}, mon, &fakeUpstreamManager{})
	controller.binaryErr = fmt.Errorf("%w：not found", errCLIUnavailable)

	if err := controller.StartTunnel("cid", false); !errors.Is(err, errCLIUnavailable) {
		t.Fatalf("StartTunnel error = %v, want errCLIUnavailable", err)
	}
	if mon.refreshCount() != 0 {
		t.Fatal("missing binary should fail before any monitor refresh")
	}
}

// --- real CLI integration --------------------------------------------------

func TestDesktopIntegrationWithRealCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test builds and runs the real inferlink binary")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the integration fixture uses Unix control sockets and flock")
	}
	flockPath, err := exec.LookPath("flock")
	if err != nil {
		t.Skip("flock is required to simulate a running connector")
	}

	cliPath := buildInferlinkCLI(t)
	root := shortTempDir(t)
	connectID := "cid-e2e-vllm"

	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(relay.Close)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"Qwen2.5-7B-Instruct","owned_by":"vllm"},{"id":"Qwen2.5-32B-Instruct","owned_by":"vllm"}]}`))
	}))
	t.Cleanup(upstream.Close)

	tunnelDir := writeFakeTunnelState(t, root, connectID, relay.URL, upstream.URL)
	startFakeControlServer(t, tunnelDir, connectID)
	holdConnectorLock(t, flockPath, tunnelDir)

	client := cli.NewClient(cliPath, root)

	versionCtx, versionCancel := context.WithTimeout(context.Background(), 20*time.Second)
	version, err := client.Version(versionCtx)
	versionCancel()
	if err != nil {
		t.Fatalf("version --json: %v", err)
	}
	if version.JSONContractVersion != model.MinJSONContractVersion {
		t.Fatalf("jsonContractVersion = %d, want %d", version.JSONContractVersion, model.MinJSONContractVersion)
	}

	listCtx, listCancel := context.WithTimeout(context.Background(), 20*time.Second)
	items, err := client.List(listCtx, true)
	listCancel()
	if err != nil {
		t.Fatalf("list --check --json: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("list returned %d instances, want 1 (%+v)", len(items), items)
	}
	instance := items[0]
	if instance.Name != "e2e-vllm" || instance.ConnectID != connectID {
		t.Fatalf("instance identity = %q/%q", instance.Name, instance.ConnectID)
	}
	if !instance.Running || instance.SessionsReady != 1 || instance.SessionsTarget != 1 {
		t.Fatalf("instance is not reported running: %+v", instance)
	}
	if instance.Health() != model.HealthHealthy {
		t.Fatalf("instance health = %q, want healthy (%+v)", instance.Health(), instance)
	}
	if instance.UpstreamProbe == nil || instance.UpstreamProbe.State != "ready" {
		t.Fatalf("upstream probe = %+v, want ready", instance.UpstreamProbe)
	}
	if instance.UpstreamProbe.Engine != "vllm" {
		t.Fatalf("engine = %q, want vllm", instance.UpstreamProbe.Engine)
	}
	for _, want := range []string{"Qwen2.5-7B-Instruct", "Qwen2.5-32B-Instruct"} {
		if !containsString(instance.UpstreamProbe.Models, want) {
			t.Fatalf("models = %v, missing %q", instance.UpstreamProbe.Models, want)
		}
	}

	manager := upstreammgr.New(filepath.Join(root, "desktop-config"))
	t.Cleanup(func() { _ = manager.Close() })
	mon := monitor.New(client, manager, monitor.Options{
		FastInterval:  100 * time.Millisecond,
		CheckInterval: 250 * time.Millisecond,
	})
	transitions := make(chan model.StateTransition, 16)
	mon.OnTransition(func(tr model.StateTransition) {
		select {
		case transitions <- tr:
		default:
		}
	})
	mon.Start(context.Background())
	t.Cleanup(mon.Stop)

	controller := newDesktopController(client, mon, manager)
	waitForCondition(t, 15*time.Second, "healthy monitor baseline", func() bool {
		snap := mon.Snapshot()
		if len(snap.Instances) != 1 || snap.LastCheckAt.IsZero() {
			return false
		}
		inst := snap.Instances[0]
		return inst.UpstreamProbe != nil && inst.UpstreamProbe.State == "ready" && inst.Health() == model.HealthHealthy
	})

	upstream.Close()
	waitForCondition(t, 15*time.Second, "upstream warning", func() bool {
		snap := mon.Snapshot()
		return len(snap.Instances) == 1 && snap.Instances[0].Health() == model.HealthUpstreamWarn
	})

	select {
	case tr := <-transitions:
		if tr.ConnectID != connectID {
			t.Fatalf("transition connectId = %q, want %q", tr.ConnectID, connectID)
		}
		if tr.From != model.HealthHealthy || tr.To != model.HealthUpstreamWarn {
			t.Fatalf("transition = %s -> %s, want healthy -> upstream_warn", tr.From, tr.To)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("monitor did not emit a StateTransition after the upstream stopped")
	}

	// The desktop-managed upstream service is a real child process; Start and
	// Stop must leave nothing behind.
	serviceID := connectID
	if err := controller.SaveUpstreamBinding(model.UpstreamBinding{
		ConnectID: serviceID,
		Mode:      model.UpstreamModeCommand,
		Label:     "mock vllm",
		Command:   "exec sleep 60",
	}); err != nil {
		t.Fatalf("SaveUpstreamBinding: %v", err)
	}
	if err := controller.StartUpstreamService(serviceID); err != nil {
		t.Fatalf("StartUpstreamService: %v", err)
	}
	status := manager.Status(context.Background(), serviceID)
	if !status.Running || status.PID <= 0 {
		t.Fatalf("service status after start = %+v, want running with PID", status)
	}
	pid := status.PID
	if runtime.GOOS == "linux" && !processExists(pid) {
		t.Fatalf("started service PID %d is not alive", pid)
	}
	if err := controller.StopUpstreamService(serviceID); err != nil {
		t.Fatalf("StopUpstreamService: %v", err)
	}
	waitForCondition(t, 10*time.Second, "service stop", func() bool {
		return !manager.Status(context.Background(), serviceID).Running
	})
	if runtime.GOOS == "linux" && processExists(pid) {
		t.Fatalf("service PID %d is still alive after Stop", pid)
	}
}

func buildInferlinkCLI(t *testing.T) string {
	t.Helper()
	root := findRepoRoot(t)
	target := filepath.Join(t.TempDir(), "inferlink")
	cmd := exec.Command("go", "build", "-o", target, "./cmd/inferlink")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("building inferlink from %s: %v\n%s", root, err, output)
	}
	return target
}

func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil && strings.HasPrefix(string(data), "module github.com/MarioJames/inferlink\n") {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate the inferlink repository root")
		}
		dir = parent
	}
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	base := os.TempDir()
	if info, err := os.Stat("/tmp/opencode"); err == nil && info.IsDir() {
		base = "/tmp/opencode"
	}
	dir, err := os.MkdirTemp(base, "ild-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func writeFakeTunnelState(t *testing.T, root, connectID, serverURL, upstreamURL string) string {
	t.Helper()
	dir := filepath.Join(root, "tunnels", connectID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state := map[string]any{
		"version":   1,
		"connectId": connectID,
		"tenantId":  "tenant-e2e",
		"name":      "e2e-vllm",
		"server":    serverURL,
		"upstream":  upstreamURL,
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// fakeControlSocketPath mirrors connector.controlSocketPath so the test can
// provide the status socket even when the state directory is long.
func fakeControlSocketPath(stateDir string) string {
	abs, err := filepath.Abs(stateDir)
	if err == nil {
		stateDir = abs
	}
	direct := filepath.Join(stateDir, "control.sock")
	if len(direct) <= 96 {
		return direct
	}
	sum := sha256.Sum256([]byte(stateDir))
	name := hex.EncodeToString(sum[:8]) + ".sock"
	if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(runtimeDir) {
		candidate := filepath.Join(runtimeDir, "inferlink", name)
		if len(candidate) <= 96 {
			return candidate
		}
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("inferlink-%d", os.Geteuid()), name)
}

type fakeRuntimeInfo struct {
	PID            int       `json:"pid"`
	Mode           string    `json:"mode"`
	StartedAt      time.Time `json:"startedAt"`
	SessionsReady  int       `json:"sessionsReady"`
	SessionsTarget int       `json:"sessionsTarget"`
	LastError      string    `json:"lastError,omitempty"`
	ConnectID      string    `json:"connectId"`
	Name           string    `json:"name,omitempty"`
}

func startFakeControlServer(t *testing.T, stateDir, connectID string) {
	t.Helper()
	sockPath := fakeControlSocketPath(stateDir)
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen on %s: %v", sockPath, err)
	}
	info := fakeRuntimeInfo{
		PID:            os.Getpid(),
		Mode:           "daemon",
		StartedAt:      time.Now().Add(-time.Minute),
		SessionsReady:  1,
		SessionsTarget: 1,
		ConnectID:      connectID,
		Name:           "e2e-vllm",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(info)
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		_ = os.Remove(sockPath)
	})
}

func holdConnectorLock(t *testing.T, flockPath, stateDir string) {
	t.Helper()
	lockPath := filepath.Join(stateDir, "connector.lock")
	cmd := exec.Command(flockPath, "-F", "-x", lockPath, "sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start flock: %v", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
	})

	waitForCondition(t, 5*time.Second, "connector lock", func() bool {
		probe := exec.Command(flockPath, "-n", "-x", lockPath, "-c", "true")
		return probe.Run() != nil
	})
}

func waitForCondition(t *testing.T, timeout time.Duration, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, what)
}

func processExists(pid int) bool {
	if pid <= 0 {
		return false
	}
	_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	return err == nil
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
