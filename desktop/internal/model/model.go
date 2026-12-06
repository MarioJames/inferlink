package model

import (
	"context"
	"fmt"
	"time"
)

const MinJSONContractVersion = 1

// HealthLevel is the combined user-facing health classification for an instance
// or the overall desktop tray icon.
type HealthLevel string

const (
	HealthHealthy      HealthLevel = "healthy"
	HealthUpstreamWarn HealthLevel = "upstream_warn"
	HealthTunnelError  HealthLevel = "tunnel_error"
	HealthStopped      HealthLevel = "stopped"
)

// UpstreamProbe mirrors docs/cli-json-contract.md.
type UpstreamProbe struct {
	State     string   `json:"state"`
	Reason    string   `json:"reason,omitempty"`
	Engine    string   `json:"engine,omitempty"`
	Models    []string `json:"models,omitempty"`
	LatencyMs int64    `json:"latencyMs,omitempty"`
	Endpoint  string   `json:"endpoint,omitempty"`
	Status    int      `json:"status,omitempty"`
	Detail    string   `json:"detail"`
	CheckedAt string   `json:"checkedAt"`
}

// InstanceStatus mirrors `inferlink list --json` and `inferlink status --json`.
type InstanceStatus struct {
	Name           string         `json:"name,omitempty"`
	ConnectID      string         `json:"connectId"`
	Domain         string         `json:"domain,omitempty"`
	Server         string         `json:"server,omitempty"`
	Upstream       string         `json:"upstream,omitempty"`
	Fingerprint    string         `json:"fingerprint,omitempty"`
	StateDir       string         `json:"stateDir"`
	Running        bool           `json:"running"`
	Mode           string         `json:"mode,omitempty"`
	PID            int            `json:"pid,omitempty"`
	StartedAt      *time.Time     `json:"startedAt,omitempty"`
	SessionsReady  int            `json:"sessionsReady"`
	SessionsTarget int            `json:"sessionsTarget"`
	LastError      string         `json:"lastError,omitempty"`
	LogFile        string         `json:"logFile,omitempty"`
	CertExpiresAt  *time.Time     `json:"certExpiresAt,omitempty"`
	CertDaysLeft   int            `json:"certDaysLeft"`
	SystemdUnit    string         `json:"systemdUnit,omitempty"`
	SystemdActive  bool           `json:"systemdActive,omitempty"`
	RelayReachable *bool          `json:"relayReachable,omitempty"`
	UpstreamOK     *bool          `json:"upstreamOk,omitempty"`
	UpstreamDetail string         `json:"upstreamDetail,omitempty"`
	UpstreamProbe  *UpstreamProbe `json:"upstreamProbe,omitempty"`
}

// DisplayName returns a human-readable label for the instance.
func (s InstanceStatus) DisplayName() string {
	if s.Name != "" {
		return s.Name
	}
	return s.ConnectID
}

// Health computes the combined tunnel + upstream health level.
func (s InstanceStatus) Health() HealthLevel {
	if !s.Running {
		return HealthStopped
	}
	if s.SessionsReady <= 0 {
		return HealthTunnelError
	}
	if s.UpstreamProbe != nil {
		switch s.UpstreamProbe.State {
		case "ready", "auth_required":
			return HealthHealthy
		default:
			return HealthUpstreamWarn
		}
	}
	if s.UpstreamOK != nil && !*s.UpstreamOK {
		return HealthUpstreamWarn
	}
	return HealthHealthy
}

// DoctorCheck mirrors a single check entry in `inferlink doctor --json`.
type DoctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok", "warn", "fail"
	Detail string `json:"detail"`
}

// DoctorReport mirrors `inferlink doctor --json`.
type DoctorReport struct {
	StateDir      string         `json:"stateDir"`
	ConnectID     string         `json:"connectId,omitempty"`
	Name          string         `json:"name,omitempty"`
	OK            bool           `json:"ok"`
	Checks        []DoctorCheck  `json:"checks"`
	UpstreamProbe *UpstreamProbe `json:"upstreamProbe,omitempty"`
}

// VersionInfo mirrors `inferlink version --json`.
type VersionInfo struct {
	OK                  bool   `json:"ok"`
	Version             string `json:"version"`
	Commit              string `json:"commit"`
	BuildDate           string `json:"buildDate"`
	OS                  string `json:"os"`
	Arch                string `json:"arch"`
	GoVersion           string `json:"goVersion"`
	JSONContractVersion int    `json:"jsonContractVersion"`
}

// CLIError represents the structured error envelope returned by CLI `--json`.
type CLIError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable,omitempty"`
	Hint      string `json:"hint,omitempty"`
	ExitCode  int    `json:"-"`
}

func (e *CLIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Message
}

type ErrorEnvelope struct {
	OK    bool      `json:"ok"`
	Error *CLIError `json:"error,omitempty"`
}

type ConnectRequest struct {
	Server               string
	Token                string
	Upstream             string
	Name                 string
	Daemon               bool
	PairOnly             bool
	EnableAutostart      bool
	AllowManagementPaths bool
}

type ConnectResult struct {
	OK             bool      `json:"ok"`
	ConnectID      string    `json:"connectId"`
	Name           string    `json:"name,omitempty"`
	Domain         string    `json:"domain,omitempty"`
	Server         string    `json:"server,omitempty"`
	Upstream       string    `json:"upstream,omitempty"`
	Fingerprint    string    `json:"fingerprint,omitempty"`
	StateDir       string    `json:"stateDir"`
	Running        bool      `json:"running"`
	PID            int       `json:"pid,omitempty"`
	SessionsReady  int       `json:"sessionsReady,omitempty"`
	SessionsTarget int       `json:"sessionsTarget,omitempty"`
	LogFile        string    `json:"logFile,omitempty"`
	Error          *CLIError `json:"error,omitempty"`
}

type LifecycleItemResult struct {
	ConnectID      string    `json:"connectId"`
	Name           string    `json:"name,omitempty"`
	StateDir       string    `json:"stateDir,omitempty"`
	Status         string    `json:"status"`
	PID            int       `json:"pid,omitempty"`
	SessionsReady  int       `json:"sessionsReady,omitempty"`
	SessionsTarget int       `json:"sessionsTarget,omitempty"`
	Unit           string    `json:"unit,omitempty"`
	Message        string    `json:"message,omitempty"`
	Error          *CLIError `json:"error,omitempty"`
}

type LifecycleResult struct {
	OK      bool                  `json:"ok"`
	Action  string                `json:"action"`
	Results []LifecycleItemResult `json:"results"`
	Error   *CLIError             `json:"error,omitempty"`
}

type InstallResult struct {
	OK        bool      `json:"ok"`
	ConnectID string    `json:"connectId"`
	StateDir  string    `json:"stateDir,omitempty"`
	Unit      string    `json:"unit,omitempty"`
	UnitPath  string    `json:"unitPath,omitempty"`
	Enabled   bool      `json:"enabled"`
	Error     *CLIError `json:"error,omitempty"`
}

type UninstallResult struct {
	OK             bool      `json:"ok"`
	ConnectID      string    `json:"connectId"`
	StateDir       string    `json:"stateDir,omitempty"`
	Unit           string    `json:"unit,omitempty"`
	UnitPath       string    `json:"unitPath,omitempty"`
	RemovedUnit    bool      `json:"removedUnit"`
	Purged         bool      `json:"purged"`
	RemoteUnpaired bool      `json:"remoteUnpaired"`
	Error          *CLIError `json:"error,omitempty"`
}

type RemoveResult struct {
	OK             bool      `json:"ok"`
	ConnectID      string    `json:"connectId"`
	StateDir       string    `json:"stateDir,omitempty"`
	RemoteUnpaired bool      `json:"remoteUnpaired"`
	LocalOnly      bool      `json:"localOnly"`
	Removed        bool      `json:"removed"`
	Error          *CLIError `json:"error,omitempty"`
}

// LogStream yields live log lines from `inferlink logs -f`.
type LogStream interface {
	Lines() <-chan string
	Close() error
}

// CLIClient wraps all `inferlink` CLI commands for the desktop UI.
type CLIClient interface {
	BinaryPath() string
	Version(ctx context.Context) (VersionInfo, error)
	List(ctx context.Context, check bool) ([]InstanceStatus, error)
	Status(ctx context.Context, target string, check bool) (InstanceStatus, error)
	Doctor(ctx context.Context, target string) (DoctorReport, error)
	Connect(ctx context.Context, req ConnectRequest) (ConnectResult, error)
	Start(ctx context.Context, target string, all bool) (LifecycleResult, error)
	Stop(ctx context.Context, target string, all bool) (LifecycleResult, error)
	Restart(ctx context.Context, target string, all bool) (LifecycleResult, error)
	Install(ctx context.Context, target string) (InstallResult, error)
	Uninstall(ctx context.Context, target string, purge, localOnly bool) (UninstallResult, error)
	Remove(ctx context.Context, target string, localOnly bool) (RemoveResult, error)
	StreamLogs(ctx context.Context, target string, lines int) (LogStream, error)
}

// UpstreamBindingMode selects how desktop manages a local inference service.
type UpstreamBindingMode string

const (
	UpstreamModeCommand     UpstreamBindingMode = "command"
	UpstreamModeSystemdUser UpstreamBindingMode = "systemd_user"
)

// UpstreamBinding stores optional local inference start/stop configuration
// bound to a specific inferlink tunnel connectId (D1).
type UpstreamBinding struct {
	ConnectID string              `json:"connectId"`
	Mode      UpstreamBindingMode `json:"mode"`
	Label     string              `json:"label,omitempty"`
	Command   string              `json:"command,omitempty"`
	WorkDir   string              `json:"workDir,omitempty"`
	Unit      string              `json:"unit,omitempty"`
}

// UpstreamServiceStatus describes the runtime state of a bound local inference service.
type UpstreamServiceStatus struct {
	Bound      bool             `json:"bound"`
	Binding    *UpstreamBinding `json:"binding,omitempty"`
	Running    bool             `json:"running"`
	PID        int              `json:"pid,omitempty"`
	LastError  string           `json:"lastError,omitempty"`
	LastExit   string           `json:"lastExit,omitempty"`
	RecentLogs []string         `json:"recentLogs,omitempty"`
}

// UpstreamManager manages optional local inference service bindings & start/stop.
type UpstreamManager interface {
	GetBinding(connectID string) (UpstreamBinding, bool)
	SaveBinding(binding UpstreamBinding) error
	DeleteBinding(connectID string) error
	Status(ctx context.Context, connectID string) UpstreamServiceStatus
	Start(ctx context.Context, connectID string) error
	Stop(ctx context.Context, connectID string) error
	Restart(ctx context.Context, connectID string) error
	Close() error
}

// StateTransition records an edge change (e.g. ready -> unreachable) used for
// desktop notifications without alert spam.
type StateTransition struct {
	ConnectID   string
	DisplayName string
	From        HealthLevel
	To          HealthLevel
	Title       string
	Body        string
	OccurredAt  time.Time
}

// Snapshot is the immutable read model rendered by the MyGo UI.
type Snapshot struct {
	CLIPath          string
	CLIVersion       *VersionInfo
	CLICompatError   string
	Instances        []InstanceStatus
	UpstreamServices map[string]UpstreamServiceStatus
	LastSyncAt       time.Time
	LastCheckAt      time.Time
	SyncError        string
}

// OverallHealth returns the worst active health across all paired instances.
func (s Snapshot) OverallHealth() HealthLevel {
	if len(s.Instances) == 0 {
		return HealthStopped
	}
	hasRunning := false
	hasWarn := false
	for _, inst := range s.Instances {
		switch inst.Health() {
		case HealthTunnelError:
			return HealthTunnelError
		case HealthUpstreamWarn:
			hasRunning = true
			hasWarn = true
		case HealthHealthy:
			hasRunning = true
		}
	}
	if hasWarn {
		return HealthUpstreamWarn
	}
	if hasRunning {
		return HealthHealthy
	}
	return HealthStopped
}

// Controller is the single UI-to-backend facade consumed by desktop/internal/ui.
type Controller interface {
	Snapshot() Snapshot
	Refresh(check bool)
	StartTunnel(target string, all bool) error
	StopTunnel(target string, all bool) error
	RestartTunnel(target string, all bool) error
	Connect(req ConnectRequest) (ConnectResult, error)
	SetAutostart(target string, enabled bool) error
	RemoveTunnel(target string, localOnly bool) (RemoveResult, error)
	RunDoctor(target string) (DoctorReport, error)
	OpenLogStream(ctx context.Context, target string, lines int) (LogStream, error)

	// Local inference service controls (D1).
	SaveUpstreamBinding(binding UpstreamBinding) error
	DeleteUpstreamBinding(connectID string) error
	StartUpstreamService(connectID string) error
	StopUpstreamService(connectID string) error
	RestartUpstreamService(connectID string) error

	// Desktop shell callbacks.
	CopyText(text string) error
	OpenMainWindow(selectConnectID string)
	QuitDesktop()
}
