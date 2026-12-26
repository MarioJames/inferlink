package connector

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/MarioJames/inferlink/internal/i18n"
	"github.com/MarioJames/inferlink/internal/proto"
)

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

func Status(dir string, out io.Writer) error {
	return StatusWithOptions(context.Background(), dir, false, false, out)
}

func StatusWithOptions(ctx context.Context, dir string, jsonOut, check bool, out io.Writer) error {
	info, err := Inspect(ctx, dir, check)
	if errors.Is(err, os.ErrNotExist) {
		if jsonOut {
			return json.NewEncoder(out).Encode(map[string]any{"paired": false, "stateDir": dir})
		}
		_, err := fmt.Fprintln(out, i18n.T("status.unpaired"))
		return err
	}
	if err != nil {
		return i18n.Errorf("conn.read_state_dir", dir, err)
	}
	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(info)
	}

	statusText := i18n.T("status.paired_stopped")
	if info.Running {
		if info.SessionsTarget > 0 {
			statusText = i18n.T("status.running_sessions", info.SessionsReady, info.SessionsTarget)
		} else {
			statusText = i18n.T("status.running")
		}
	}
	namePart := ""
	if info.Name != "" {
		namePart = fmt.Sprintf("name=%s  ", info.Name)
	}
	fmt.Fprint(out, i18n.T("status.header", statusText, namePart, info.ConnectID, info.Fingerprint))
	if info.Running && info.PID > 0 {
		mode := info.Mode
		if mode == "" {
			mode = "unknown"
		}
		fmt.Fprint(out, i18n.T("status.process", info.PID, mode))
		if info.StartedAt != nil {
			fmt.Fprint(out, i18n.T("status.started_at", info.StartedAt.Local().Format(time.RFC3339)))
		}
		fmt.Fprintln(out)
	}
	if info.LastError != "" {
		fmt.Fprint(out, i18n.T("status.last_error", info.LastError))
	}
	fmt.Fprint(out, i18n.T("status.relay", info.Server))
	fmt.Fprint(out, i18n.T("status.upstream", info.Upstream))
	if info.Domain != "" {
		fmt.Fprint(out, i18n.T("status.domain", info.Domain))
	}
	if info.CertExpiresAt != nil {
		fmt.Fprint(out, i18n.T("status.cert_expiry", info.CertExpiresAt.Local().Format("2006-01-02 15:04"), info.CertDaysLeft))
	}
	if info.SystemdUnit != "" {
		stateLabel := i18n.T("status.unit_inactive")
		if info.SystemdActive {
			stateLabel = i18n.T("status.unit_active")
		}
		fmt.Fprint(out, i18n.T("status.service", info.SystemdUnit, stateLabel))
	}
	if info.LogFile != "" {
		fmt.Fprint(out, i18n.T("status.log", info.LogFile))
	}
	fmt.Fprint(out, i18n.T("status.state_dir", info.StateDir))
	if info.RelayReachable != nil {
		rText := i18n.T("status.unreachable")
		if *info.RelayReachable {
			rText = i18n.T("status.reachable")
		}
		fmt.Fprint(out, i18n.T("status.relay_probe", rText))
	}
	if info.UpstreamOK != nil {
		uText := i18n.T("status.unreachable")
		if *info.UpstreamOK {
			uText = i18n.T("status.reachable")
		}
		fmt.Fprint(out, i18n.T("status.upstream_probe", uText, info.UpstreamDetail))
	}
	return nil
}

func Inspect(ctx context.Context, dir string, check bool) (InstanceStatus, error) {
	absDir, err := filepath.Abs(dir)
	if err == nil {
		dir = absDir
	}
	state, err := readState(dir)
	if err != nil {
		return InstanceStatus{}, err
	}
	running, err := stateInUse(dir)
	if err != nil {
		return InstanceStatus{}, err
	}

	opts := Defaults()
	_ = applySavedOptions(&opts, state.Options)

	info := InstanceStatus{
		Name:           state.Name,
		ConnectID:      state.ConnectID,
		Domain:         state.Domain,
		Server:         state.Server,
		Upstream:       state.Upstream,
		Fingerprint:    state.Fingerprint,
		StateDir:       dir,
		Running:        running,
		SessionsTarget: opts.Sessions,
	}
	if exp := parseCertNotAfter(state.Certificate); !exp.IsZero() {
		info.CertExpiresAt = &exp
		days := int(time.Until(exp).Hours() / 24)
		info.CertDaysLeft = days
	}
	if unit, _, found := findInstalledUnitSimple(dir, state.ConnectID); found {
		info.SystemdUnit = unit
		_, _, info.SystemdActive = activeSystemdUnit(ctx, dir, state.ConnectID)
	}
	if _, err := os.Stat(defaultLogPath(dir)); err == nil {
		info.LogFile = defaultLogPath(dir)
	}

	if running {
		if rt, err := queryControlStatus(dir); err == nil {
			info.PID = rt.PID
			info.Mode = rt.Mode
			started := rt.StartedAt
			info.StartedAt = &started
			info.SessionsReady = rt.SessionsReady
			if rt.SessionsTarget > 0 {
				info.SessionsTarget = rt.SessionsTarget
			}
			info.LastError = rt.LastError
			if rt.LogFile != "" {
				info.LogFile = rt.LogFile
			}
		} else {
			info.PID = readLockPID(dir)
			if info.SystemdActive {
				info.Mode = "systemd"
			}
		}
	}

	if check {
		relayOK, _ := probeRelayHealth(ctx, state.Server, opts.CAFile)
		info.RelayReachable = &relayOK
		if u, err := parseURL(state.Upstream, "--upstream"); err == nil {
			if tlsCfg, err := clientTLS(opts.UpstreamCAFile, false); err == nil {
				tr := &http.Transport{Proxy: nil, DisableCompression: true, TLSClientConfig: tlsCfg}
				defer tr.CloseIdleConnections()
				p := ProbeUpstreamDetailed(ctx, tr, u)
				info.UpstreamProbe = &p
				ok := p.State == "ready"
				info.UpstreamOK = &ok
				info.UpstreamDetail = p.Detail
			}
		}
	}
	return info, nil
}

func findInstalledUnitSimple(dir, connectID string) (string, string, bool) {
	u, p, _, found := findInstalledUnit(dir, connectID)
	return u, p, found
}

func List(ctx context.Context, root string, jsonOut bool, out io.Writer) error {
	return ListWithOptions(ctx, root, jsonOut, false, out)
}

func ListWithOptions(ctx context.Context, root string, jsonOut, check bool, out io.Writer) error {
	refs, err := DiscoverInstances(root)
	if err != nil {
		return err
	}
	items := make([]InstanceStatus, 0, len(refs))
	if check {
		items = append(items, inspectInstancesConcurrently(ctx, refs)...)
	} else {
		for _, ref := range refs {
			info, err := Inspect(ctx, ref.Dir, false)
			if err != nil {
				continue
			}
			if info.Name == "" && ref.Legacy {
				info.Name = "default"
			}
			items = append(items, info)
		}
	}
	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(items)
	}
	if len(items) == 0 {
		_, err := fmt.Fprintln(out, i18n.T("list.empty"))
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tCONNECT_ID\tSTATUS\tMODE\tPID\tCERT_LEFT\tUPSTREAM")
	for _, it := range items {
		name := it.Name
		if name == "" {
			name = "-"
		}
		statusCol := i18n.T("list.stopped")
		if it.Running {
			if it.SessionsReady > 0 {
				statusCol = i18n.T("list.online", it.SessionsReady, it.SessionsTarget)
			} else if it.LastError != "" {
				statusCol = i18n.T("list.reconnecting", it.LastError)
			} else {
				statusCol = i18n.T("list.connecting", it.SessionsTarget)
			}
		}
		mode := it.Mode
		if mode == "" {
			if it.SystemdUnit != "" {
				mode = "systemd"
			} else {
				mode = "-"
			}
		}
		pid := "-"
		if it.Running && it.PID > 0 {
			pid = fmt.Sprintf("%d", it.PID)
		}
		certLeft := "-"
		if it.CertExpiresAt != nil {
			if it.CertDaysLeft < 0 {
				certLeft = i18n.T("list.cert_expired")
			} else {
				certLeft = fmt.Sprintf("%dd", it.CertDaysLeft)
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			name, it.ConnectID, statusCol, mode, pid, certLeft, it.Upstream)
	}
	return tw.Flush()
}

const listProbeConcurrency = 8

// inspectInstancesConcurrently probes discovered instances with a bounded
// worker pool and preserves the discovery order of the results.
func inspectInstancesConcurrently(ctx context.Context, refs []InstanceRef) []InstanceStatus {
	results := make([]*InstanceStatus, len(refs))
	indexes := make(chan int, len(refs))
	for i := range refs {
		indexes <- i
	}
	close(indexes)

	workers := min(len(refs), listProbeConcurrency)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for index := range indexes {
				ref := refs[index]
				info, err := Inspect(ctx, ref.Dir, true)
				if err != nil {
					continue
				}
				if info.Name == "" && ref.Legacy {
					info.Name = "default"
				}
				results[index] = &info
			}
		}()
	}
	wg.Wait()

	items := make([]InstanceStatus, 0, len(refs))
	for _, info := range results {
		if info != nil {
			items = append(items, *info)
		}
	}
	return items
}

func parseCertNotAfter(certPEM string) time.Time {
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil {
		return time.Time{}
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}
	}
	return cert.NotAfter
}

func probeRelayHealth(ctx context.Context, rawServer, caFile string) (bool, *time.Duration) {
	u, err := parseURL(rawServer, "--server")
	if err != nil {
		return false, nil
	}
	tlsCfg, err := clientTLS(caFile, true)
	if err != nil {
		return false, nil
	}
	client := relayClient(tlsCfg, true)
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, appendPath(u, proto.PathHealth, proto.PathHealth).String(), nil)
	if err != nil {
		return false, nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, nil
	}
	defer resp.Body.Close()
	var skew *time.Duration
	if dateHeader := resp.Header.Get("Date"); dateHeader != "" {
		if serverTime, err := http.ParseTime(dateHeader); err == nil {
			diff := time.Since(serverTime)
			skew = &diff
		}
	}
	return resp.StatusCode >= 200 && resp.StatusCode < 300, skew
}

func stateInUse(dir string) (bool, error) {
	fd, err := os.Open(filepath.Join(dir, "connector.lock"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer fd.Close()
	err = syscall.Flock(int(fd.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	return false, err
}
