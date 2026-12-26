package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"time"

	"github.com/MarioJames/inferlink/internal/i18n"
	"github.com/MarioJames/inferlink/internal/proto"
)

type DoctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok", "warn", "fail"
	Detail string `json:"detail"`
}

type DoctorReport struct {
	StateDir      string         `json:"stateDir"`
	ConnectID     string         `json:"connectId,omitempty"`
	Name          string         `json:"name,omitempty"`
	OK            bool           `json:"ok"`
	Checks        []DoctorCheck  `json:"checks"`
	UpstreamProbe *UpstreamProbe `json:"upstreamProbe,omitempty"`
}

// Doctor runs read-only diagnostics on a paired connector instance: identity
// integrity, certificate lifetime, local process status, relay connectivity +
// clock skew, and upstream reachability.
func Doctor(ctx context.Context, stateDir string, jsonOut bool, out io.Writer) error {
	absDir, err := filepath.Abs(stateDir)
	if err == nil {
		stateDir = absDir
	}
	report := DoctorReport{StateDir: stateDir, OK: true}
	add := func(name, status, detail string) {
		report.Checks = append(report.Checks, DoctorCheck{Name: name, Status: status, Detail: detail})
		if status == "fail" {
			report.OK = false
		}
	}

	state, err := readState(stateDir)
	if err != nil {
		add("state", "fail", i18n.T("doctor.read_state", err))
		return emitDoctorReport(report, jsonOut, out)
	}
	report.ConnectID = state.ConnectID
	report.Name = state.Name

	key, err := readKey(stateDir)
	if err != nil {
		add("state", "fail", i18n.T("doctor.read_key", err))
		return emitDoctorReport(report, jsonOut, out)
	}
	id, err := makeIdentity(state, key)
	if err != nil {
		add("state", "fail", i18n.T("doctor.identity", err))
		return emitDoctorReport(report, jsonOut, out)
	}
	if err := verifyIssued(id); err != nil {
		add("cert", "fail", i18n.T("doctor.cert_invalid", err))
	} else {
		remaining := time.Until(id.cert.Leaf.NotAfter)
		days := int(remaining.Hours() / 24)
		switch {
		case remaining <= 0:
			add("cert", "fail", i18n.T("doctor.cert_expired", id.cert.Leaf.NotAfter.Local().Format(time.RFC3339)))
		case remaining < proto.RenewBefore:
			add("cert", "warn", i18n.T("doctor.cert_renew", days))
		default:
			add("cert", "ok", i18n.T("doctor.cert_ok", days, id.cert.Leaf.NotAfter.Local().Format("2006-01-02")))
		}
	}
	add("state", "ok", i18n.T("doctor.identity_ok", state.Fingerprint))

	info, _ := Inspect(ctx, stateDir, false)
	if info.Running {
		if info.SessionsReady > 0 {
			add("process", "ok", i18n.T("doctor.running", info.PID, info.Mode, info.SessionsReady, info.SessionsTarget))
		} else {
			add("process", "warn", i18n.T("doctor.no_sessions", info.PID, info.LastError))
		}
	} else {
		add("process", "warn", i18n.T("doctor.not_running"))
	}

	opts := Defaults()
	_ = applySavedOptions(&opts, state.Options)

	relayOK, skew := probeRelayHealth(ctx, state.Server, opts.CAFile)
	if !relayOK {
		add("relay", "fail", i18n.T("doctor.relay_down", state.Server, proto.PathHealth))
	} else if skew != nil {
		absSkew := skew.Abs()
		if absSkew > proto.MaxClockSkew {
			add("relay", "fail", i18n.T("doctor.clock_skew", absSkew.Round(time.Second), proto.MaxClockSkew))
		} else {
			add("relay", "ok", i18n.T("doctor.relay_ok_skew", absSkew.Round(time.Millisecond)))
		}
	} else {
		add("relay", "ok", i18n.T("doctor.relay_ok", state.Server))
	}

	if u, err := parseURL(state.Upstream, "--upstream"); err != nil {
		add("upstream", "fail", err.Error())
	} else if tlsCfg, err := clientTLS(opts.UpstreamCAFile, false); err != nil {
		add("upstream", "fail", i18n.T("doctor.upstream_ca", err))
	} else {
		tr := &http.Transport{Proxy: nil, DisableCompression: true, TLSClientConfig: tlsCfg}
		defer tr.CloseIdleConnections()
		p := ProbeUpstreamDetailed(ctx, tr, u)
		report.UpstreamProbe = &p
		add("upstream", doctorUpstreamStatus(p.State), p.Detail)
	}

	return emitDoctorReport(report, jsonOut, out)
}

func doctorUpstreamStatus(state string) string {
	switch state {
	case "ready":
		return "ok"
	case "auth_required", "starting":
		return "warn"
	default:
		return "fail"
	}
}

func emitDoctorReport(report DoctorReport, jsonOut bool, out io.Writer) error {
	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		for _, c := range report.Checks {
			tag := "[OK]  "
			switch c.Status {
			case "warn":
				tag = "[WARN]"
			case "fail":
				tag = "[FAIL]"
			}
			fmt.Fprintf(out, "%s %-10s %s\n", tag, c.Name, c.Detail)
		}
	}
	if !report.OK {
		return errors.New(i18n.T("doctor.found_issues"))
	}
	return nil
}
