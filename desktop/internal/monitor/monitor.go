// Package monitor keeps a desktop-side view of inferlink tunnel state.
//
// It runs two independent loops: a fast loop that refreshes list state every
// FastInterval, and a slower check loop that actively probes the relay and
// upstream every CheckInterval. Probe results from the slow loop are merged
// into fast updates so a cheap list never wipes the last known probe state.
package monitor

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/MarioJames/inferlink/desktop/internal/model"
)

const (
	// DefaultFastInterval is the default cheap list refresh cadence.
	DefaultFastInterval = 2 * time.Second
	// DefaultCheckInterval is the default active probe cadence.
	DefaultCheckInterval = 10 * time.Second
)

// Options configures refresh cadences. Zero or negative values fall back to
// the defaults.
type Options struct {
	FastInterval  time.Duration
	CheckInterval time.Duration
}

type probeState struct {
	probe  *model.UpstreamProbe
	ok     *bool
	detail string
	relay  *bool
}

// Monitor owns the refreshes, the immutable snapshot cache and transition
// notifications. It is safe for concurrent use.
type Monitor struct {
	client   model.CLIClient
	upstream model.UpstreamManager
	opts     Options

	mu            sync.RWMutex
	snapshot      model.Snapshot
	probes        map[string]probeState
	health        map[string]model.HealthLevel
	baselineReady bool

	subsMu  sync.Mutex
	subs    map[uint64]func(model.Snapshot)
	nextSub uint64

	transitionMu sync.Mutex
	transitions  []func(model.StateTransition)

	fastWake  chan struct{}
	checkWake chan struct{}

	startOnce sync.Once
	stopOnce  sync.Once
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

var _ interface {
	Snapshot() model.Snapshot
	Refresh(check bool)
	Start(ctx context.Context)
	Stop()
} = (*Monitor)(nil)

// New builds a monitor. upstreamMgr may be nil when desktop-side upstream
// service bindings are not in use.
func New(client model.CLIClient, upstreamMgr model.UpstreamManager, opts Options) *Monitor {
	if opts.FastInterval <= 0 {
		opts.FastInterval = DefaultFastInterval
	}
	if opts.CheckInterval <= 0 {
		opts.CheckInterval = DefaultCheckInterval
	}
	m := &Monitor{
		client:    client,
		upstream:  upstreamMgr,
		opts:      opts,
		probes:    make(map[string]probeState),
		health:    make(map[string]model.HealthLevel),
		subs:      make(map[uint64]func(model.Snapshot)),
		fastWake:  make(chan struct{}, 1),
		checkWake: make(chan struct{}, 1),
	}
	if client != nil {
		m.snapshot.CLIPath = client.BinaryPath()
	}
	return m
}

// Snapshot returns an immutable copy of the current read model.
func (m *Monitor) Snapshot() model.Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snapshotLocked()
}

func (m *Monitor) snapshotLocked() model.Snapshot {
	snap := m.snapshot
	snap.Instances = cloneInstances(snap.Instances)
	if snap.CLIVersion != nil {
		version := *snap.CLIVersion
		snap.CLIVersion = &version
	}
	if snap.UpstreamServices != nil {
		services := make(map[string]model.UpstreamServiceStatus, len(snap.UpstreamServices))
		for id, status := range snap.UpstreamServices {
			services[id] = cloneUpstreamStatus(status)
		}
		snap.UpstreamServices = services
	}
	return snap
}

func cloneInstances(items []model.InstanceStatus) []model.InstanceStatus {
	if items == nil {
		return nil
	}
	out := make([]model.InstanceStatus, len(items))
	for i, item := range items {
		out[i] = item
		if item.UpstreamProbe != nil {
			probe := *item.UpstreamProbe
			probe.Models = append([]string(nil), item.UpstreamProbe.Models...)
			out[i].UpstreamProbe = &probe
		}
		if item.RelayReachable != nil {
			value := *item.RelayReachable
			out[i].RelayReachable = &value
		}
		if item.UpstreamOK != nil {
			value := *item.UpstreamOK
			out[i].UpstreamOK = &value
		}
		if item.StartedAt != nil {
			value := *item.StartedAt
			out[i].StartedAt = &value
		}
		if item.CertExpiresAt != nil {
			value := *item.CertExpiresAt
			out[i].CertExpiresAt = &value
		}
	}
	return out
}

func cloneUpstreamStatus(status model.UpstreamServiceStatus) model.UpstreamServiceStatus {
	out := status
	if status.Binding != nil {
		binding := *status.Binding
		out.Binding = &binding
	}
	out.RecentLogs = append([]string(nil), status.RecentLogs...)
	return out
}

// Subscribe registers a snapshot observer. The returned function removes the
// observer and is safe to call more than once.
func (m *Monitor) Subscribe(fn func(model.Snapshot)) func() {
	if fn == nil {
		return func() {}
	}
	m.subsMu.Lock()
	id := m.nextSub
	m.nextSub++
	m.subs[id] = fn
	m.subsMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			m.subsMu.Lock()
			delete(m.subs, id)
			m.subsMu.Unlock()
		})
	}
}

// OnTransition registers a health-level edge observer.
func (m *Monitor) OnTransition(fn func(model.StateTransition)) {
	if fn == nil {
		return
	}
	m.transitionMu.Lock()
	m.transitions = append(m.transitions, fn)
	m.transitionMu.Unlock()
}

// Refresh schedules an immediate refresh. Multiple requests that arrive while
// a refresh is already pending or running collapse into one extra pass.
func (m *Monitor) Refresh(check bool) {
	wake := m.fastWake
	if check {
		wake = m.checkWake
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

// Start launches the monitor loops. It returns immediately; ctx cancellation
// stops the monitor just like Stop.
func (m *Monitor) Start(ctx context.Context) {
	m.startOnce.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		runCtx, cancel := context.WithCancel(ctx)
		m.cancel = cancel
		m.wg.Add(3)
		go m.versionLoop(runCtx)
		go m.fastLoop(runCtx)
		go m.checkLoop(runCtx)
	})
}

// Stop cancels all loops and waits for them to exit. It is idempotent.
func (m *Monitor) Stop() {
	m.stopOnce.Do(func() {
		if m.cancel != nil {
			m.cancel()
		}
		m.wg.Wait()
	})
}

// --- loops -----------------------------------------------------------------

func (m *Monitor) versionLoop(ctx context.Context) {
	defer m.wg.Done()
	if m.client == nil {
		return
	}
	info, err := m.client.Version(ctx)
	if ctx.Err() != nil {
		return
	}

	m.mu.Lock()
	if err != nil {
		m.snapshot.SyncError = fmt.Sprintf("无法读取 inferlink CLI 版本：%v", err)
		m.snapshot.CLICompatError = fmt.Sprintf("无法验证 inferlink CLI 兼容性：%v。请确认 inferlink 可执行并升级到支持 JSON 契约 v%d 的版本后重启桌面端。", err, model.MinJSONContractVersion)
	} else {
		m.snapshot.CLIVersion = &info
		m.snapshot.CLICompatError = compatibilityError(info)
	}
	m.mu.Unlock()
	m.publish()
}

func compatibilityError(info model.VersionInfo) string {
	if info.JSONContractVersion >= model.MinJSONContractVersion {
		return ""
	}
	label := ""
	if info.Version != "" {
		label = fmt.Sprintf("（%s）", info.Version)
	}
	if info.JSONContractVersion == 0 {
		return fmt.Sprintf("当前 inferlink CLI%s 未声明 JSON 契约版本，桌面端需要版本 >= %d。请升级 inferlink CLI 后重启桌面端。", label, model.MinJSONContractVersion)
	}
	return fmt.Sprintf("当前 inferlink CLI%s 的 JSON 契约版本为 %d，低于桌面端要求的 %d。请升级 inferlink CLI 后重启桌面端。", label, info.JSONContractVersion, model.MinJSONContractVersion)
}

func (m *Monitor) fastLoop(ctx context.Context) {
	defer m.wg.Done()
	m.refreshFast(ctx)
	ticker := time.NewTicker(m.opts.FastInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-m.fastWake:
		}
		m.refreshFast(ctx)
		if ctx.Err() != nil {
			return
		}
	}
}

func (m *Monitor) checkLoop(ctx context.Context) {
	defer m.wg.Done()
	m.refreshCheck(ctx)
	ticker := time.NewTicker(m.opts.CheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-m.checkWake:
		}
		m.refreshCheck(ctx)
		if ctx.Err() != nil {
			return
		}
	}
}

// --- refreshes -------------------------------------------------------------

func (m *Monitor) refreshFast(ctx context.Context) {
	if m.client == nil {
		return
	}
	items, err := m.client.List(ctx, false)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		m.recordSyncError(err)
		return
	}
	now := time.Now()

	m.mu.Lock()
	merged := m.mergeProbesLocked(items)
	m.snapshot.Instances = cloneInstances(merged)
	m.snapshot.LastSyncAt = now
	m.snapshot.SyncError = ""
	events := m.detectTransitionsLocked(merged, false)
	m.mu.Unlock()

	m.publish()
	m.emitTransitions(events)
}

func (m *Monitor) refreshCheck(ctx context.Context) {
	if m.client == nil {
		return
	}
	items, err := m.client.List(ctx, true)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		m.recordSyncError(err)
		return
	}
	services := m.collectUpstreamServices(ctx, items)
	if ctx.Err() != nil {
		return
	}
	now := time.Now()

	m.mu.Lock()
	m.rememberProbesLocked(items)
	m.snapshot.Instances = cloneInstances(items)
	m.snapshot.LastSyncAt = now
	m.snapshot.LastCheckAt = now
	m.snapshot.SyncError = ""
	if m.upstream != nil {
		m.snapshot.UpstreamServices = services
	}
	events := m.detectTransitionsLocked(items, true)
	m.mu.Unlock()

	m.publish()
	m.emitTransitions(events)
}

func (m *Monitor) collectUpstreamServices(ctx context.Context, items []model.InstanceStatus) map[string]model.UpstreamServiceStatus {
	if m.upstream == nil {
		return nil
	}
	services := make(map[string]model.UpstreamServiceStatus, len(items))
	for _, item := range items {
		if ctx.Err() != nil {
			break
		}
		services[item.ConnectID] = m.upstream.Status(ctx, item.ConnectID)
	}
	return services
}

func (m *Monitor) recordSyncError(err error) {
	m.mu.Lock()
	m.snapshot.SyncError = fmt.Sprintf("同步隧道状态失败：%v", err)
	m.mu.Unlock()
	m.publish()
}

// mergeProbesLocked overlays the probe fields captured at the most recent
// active check onto a cheap list result.
func (m *Monitor) mergeProbesLocked(items []model.InstanceStatus) []model.InstanceStatus {
	if len(items) == 0 {
		return items
	}
	merged := make([]model.InstanceStatus, len(items))
	for i, item := range items {
		merged[i] = item
		state, ok := m.probes[item.ConnectID]
		if !ok {
			continue
		}
		merged[i].UpstreamProbe = state.probe
		merged[i].UpstreamOK = state.ok
		merged[i].UpstreamDetail = state.detail
		merged[i].RelayReachable = state.relay
	}
	return merged
}

func (m *Monitor) rememberProbesLocked(items []model.InstanceStatus) {
	next := make(map[string]probeState, len(items))
	for _, item := range items {
		var probe *model.UpstreamProbe
		if item.UpstreamProbe != nil {
			value := *item.UpstreamProbe
			value.Models = append([]string(nil), item.UpstreamProbe.Models...)
			probe = &value
		}
		next[item.ConnectID] = probeState{
			probe:  probe,
			ok:     cloneBool(item.UpstreamOK),
			detail: item.UpstreamDetail,
			relay:  cloneBool(item.RelayReachable),
		}
	}
	m.probes = next
}

func cloneBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

// --- transitions -----------------------------------------------------------

// detectTransitionsLocked records health levels and returns edge changes.
// establishBaseline must only be set by a fully probed check refresh; the
// first baseline is recorded without emitting anything (no startup spam).
func (m *Monitor) detectTransitionsLocked(items []model.InstanceStatus, establishBaseline bool) []model.StateTransition {
	current := make(map[string]model.HealthLevel, len(items))
	for _, item := range items {
		current[item.ConnectID] = item.Health()
	}
	if !m.baselineReady {
		if !establishBaseline {
			return nil
		}
		m.health = current
		m.baselineReady = true
		return nil
	}

	var events []model.StateTransition
	for _, item := range items {
		level := current[item.ConnectID]
		previous, seen := m.health[item.ConnectID]
		if !seen || previous == level {
			continue
		}
		events = append(events, newTransition(item, previous, level))
	}
	m.health = current
	return events
}

func newTransition(item model.InstanceStatus, from, to model.HealthLevel) model.StateTransition {
	name := item.DisplayName()
	transition := model.StateTransition{
		ConnectID:   item.ConnectID,
		DisplayName: name,
		From:        from,
		To:          to,
		OccurredAt:  time.Now(),
	}
	switch to {
	case model.HealthHealthy:
		switch from {
		case model.HealthUpstreamWarn:
			transition.Title = "上游服务已恢复"
			transition.Body = fmt.Sprintf("%s 的上游推理服务已恢复，隧道连接可用。", name)
		case model.HealthTunnelError:
			transition.Title = "隧道连接已恢复"
			transition.Body = fmt.Sprintf("%s 的中继会话已重新就绪，隧道连接可用。", name)
		case model.HealthStopped:
			transition.Title = "隧道已启动"
			transition.Body = fmt.Sprintf("%s 已启动并恢复连接。", name)
		default:
			transition.Title = "连接已恢复"
			transition.Body = fmt.Sprintf("%s 的连接已恢复。", name)
		}
	case model.HealthUpstreamWarn:
		transition.Title = "上游服务异常"
		transition.Body = fmt.Sprintf("%s 的隧道仍在运行，但上游推理服务不可用：%s。", name, upstreamDetail(item))
	case model.HealthTunnelError:
		transition.Title = "隧道连接异常"
		if item.SessionsTarget > 0 {
			transition.Body = fmt.Sprintf("%s 的中继会话未就绪（%d/%d），请检查网络或重启隧道。", name, item.SessionsReady, item.SessionsTarget)
		} else {
			transition.Body = fmt.Sprintf("%s 的中继会话未就绪，请检查网络或重启隧道。", name)
		}
	case model.HealthStopped:
		transition.Title = "隧道已停止"
		transition.Body = fmt.Sprintf("%s 已停止运行。", name)
	default:
		transition.Title = "连接状态变化"
		transition.Body = fmt.Sprintf("%s 的连接状态由 %s 变为 %s。", name, from, to)
	}
	return transition
}

func upstreamDetail(item model.InstanceStatus) string {
	if item.UpstreamProbe != nil {
		if item.UpstreamProbe.Detail != "" {
			return item.UpstreamProbe.Detail
		}
		if item.UpstreamProbe.State != "" {
			return item.UpstreamProbe.State
		}
	}
	if item.UpstreamDetail != "" {
		return item.UpstreamDetail
	}
	return "上游探测失败"
}

// --- publishing ------------------------------------------------------------

func (m *Monitor) publish() {
	snapshot := m.Snapshot()

	m.subsMu.Lock()
	callbacks := make([]func(model.Snapshot), 0, len(m.subs))
	for _, fn := range m.subs {
		callbacks = append(callbacks, fn)
	}
	m.subsMu.Unlock()

	for _, fn := range callbacks {
		fn(snapshot)
	}
}

func (m *Monitor) emitTransitions(events []model.StateTransition) {
	if len(events) == 0 {
		return
	}
	m.transitionMu.Lock()
	callbacks := append([]func(model.StateTransition){}, m.transitions...)
	m.transitionMu.Unlock()
	for _, event := range events {
		for _, fn := range callbacks {
			fn(event)
		}
	}
}
