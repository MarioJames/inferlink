package connector

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const legacyUnitName = "inferlink.service"

// ErrUnpairFailed marks failures to unpair the connector on the relay before
// local cleanup. Callers can offer --local-only as a fallback.
var ErrUnpairFailed = errors.New("通知中继解绑失败")

type systemctlRunner func(context.Context, ...string) error

// InstallOutcome describes a successful Install call for structured CLI output.
type InstallOutcome struct {
	ConnectID string
	StateDir  string
	Unit      string
	UnitPath  string
	Enabled   bool
}

// UninstallOutcome describes a successful Uninstall call for structured CLI
// output.
type UninstallOutcome struct {
	ConnectID      string
	StateDir       string
	Unit           string
	UnitPath       string
	RemovedUnit    bool
	Purged         bool
	RemoteUnpaired bool
}

// RemoveOutcome describes a successful Remove call for structured CLI output.
type RemoveOutcome struct {
	ConnectID      string
	StateDir       string
	RemoteUnpaired bool
	LocalOnly      bool
	Removed        bool
}

func UnitName(connectID string) string {
	if connectID == "" {
		return legacyUnitName
	}
	return fmt.Sprintf("inferlink-%s.service", connectID)
}

func systemdUnitDir(user bool) (string, error) {
	if !user {
		return "/etc/systemd/system", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user"), nil
}

func runSystemctl(ctx context.Context, errOut io.Writer, user bool, args ...string) error {
	full := args
	if user {
		full = append([]string{"--user"}, args...)
	}
	cmd := exec.CommandContext(ctx, "systemctl", full...)
	cmd.Stdout, cmd.Stderr = errOut, errOut
	return cmd.Run()
}

// findInstalledUnit locates a systemd unit file belonging to stateDir (either
// the multi-instance inferlink-<connectId>.service or a legacy inferlink.service
// whose ExecStart references stateDir).
func findInstalledUnit(stateDir, connectID string) (unit string, unitPath string, user bool, found bool) {
	user = os.Geteuid() != 0
	unitDir, err := systemdUnitDir(user)
	if err != nil {
		return "", "", user, false
	}
	if connectID != "" {
		name := UnitName(connectID)
		p := filepath.Join(unitDir, name)
		if _, err := os.Stat(p); err == nil {
			return name, p, user, true
		}
	}
	legacyPath := filepath.Join(unitDir, legacyUnitName)
	if data, err := os.ReadFile(legacyPath); err == nil {
		absDir, _ := filepath.Abs(stateDir)
		if absDir != "" && strings.Contains(string(data), systemdArg(absDir)) {
			return legacyUnitName, legacyPath, user, true
		}
	}
	return "", "", user, false
}

func activeSystemdUnit(ctx context.Context, stateDir, connectID string) (unit string, user bool, active bool) {
	name, _, u, found := findInstalledUnit(stateDir, connectID)
	if !found {
		return "", u, false
	}
	args := []string{"is-active", "--quiet", name}
	if u {
		args = append([]string{"--user"}, args...)
	}
	cmd := exec.CommandContext(ctx, "systemctl", args...)
	if err := cmd.Run(); err == nil {
		return name, u, true
	}
	return name, u, false
}

func Install(ctx context.Context, stateDir string, out, errOut io.Writer) error {
	_, err := InstallWithOutcome(ctx, stateDir, out, errOut)
	return err
}

// InstallWithOutcome installs and enables the systemd unit, returning the
// details needed by `inferlink install --json`.
func InstallWithOutcome(ctx context.Context, stateDir string, out, errOut io.Writer) (InstallOutcome, error) {
	var outcome InstallOutcome
	absDir, err := filepath.Abs(stateDir)
	if err != nil {
		return outcome, err
	}
	outcome.StateDir = absDir
	state, err := readState(absDir)
	if err != nil {
		return outcome, fmt.Errorf("安装服务前请先完成配对（读取 %q 失败：%w）", absDir, err)
	}
	outcome.ConnectID = state.ConnectID
	key, err := readKey(absDir)
	if err != nil {
		return outcome, fmt.Errorf("安装服务前需要有效私钥：%w", err)
	}
	if _, err := makeIdentity(state, key); err != nil {
		return outcome, fmt.Errorf("实例身份无效：%w", err)
	}

	// If a standalone daemon is already running for this directory, stop it
	// cleanly before handing control over to systemd.
	if _, _, active := activeSystemdUnit(ctx, absDir, state.ConnectID); !active {
		if _, err := stopNonSystemd(ctx, absDir); err != nil {
			return outcome, fmt.Errorf("停止现有进程以便 systemd 接管失败：%w", err)
		}
	}

	binary, err := os.Executable()
	if err != nil {
		return outcome, err
	}
	user := os.Geteuid() != 0
	unitDir, err := systemdUnitDir(user)
	if err != nil {
		return outcome, err
	}
	name := UnitName(state.ConnectID)
	outcome.Unit = name
	outcome.UnitPath = filepath.Join(unitDir, name)
	run := func(ctx context.Context, args ...string) error {
		cmd := exec.CommandContext(ctx, "systemctl", args...)
		cmd.Stdout, cmd.Stderr = errOut, errOut
		return cmd.Run()
	}
	if err := install(ctx, binary, absDir, unitDir, name, state.Name, user, run); err != nil {
		return outcome, err
	}
	outcome.Enabled = true
	fmt.Fprintf(out, "已安装并启用  %s\n", filepath.Join(unitDir, name))
	return outcome, nil
}

func install(ctx context.Context, binary, stateDir, unitDir, name, displayName string, user bool, run systemctlRunner) error {
	binary, err := filepath.Abs(binary)
	if err != nil {
		return err
	}
	stateDir, err = filepath.Abs(stateDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(unitDir, 0755); err != nil {
		return err
	}

	target := "multi-user.target"
	var scope []string
	if user {
		target = "default.target"
		scope = []string{"--user"}
	}
	desc := "inferlink private inference connector"
	if displayName != "" {
		desc += " (" + displayName + ")"
	}
	unit := fmt.Sprintf(`[Unit]
Description=%s
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=%s run --state-dir %s
Restart=on-failure
RestartSec=5
RestartPreventExitStatus=1

[Install]
WantedBy=%s
`, desc, systemdArg(binary), systemdArg(stateDir), target)

	if err := atomicWrite(unitDir, name, []byte(unit), 0644); err != nil {
		return err
	}
	if err := run(ctx, append(scope, "daemon-reload")...); err != nil {
		return fmt.Errorf("systemctl daemon-reload 失败：%w", err)
	}
	if err := run(ctx, append(scope, "enable", "--now", name)...); err != nil {
		return fmt.Errorf("systemctl enable --now 失败：%w", err)
	}
	return nil
}

// Uninstall disables and removes the systemd unit for stateDir. When purge is
// true, it also removes the local instance state directory (unpairing on the
// relay first unless localOnly is true).
func Uninstall(ctx context.Context, stateDir string, purge, localOnly bool, out, errOut io.Writer) error {
	_, err := UninstallWithOutcome(ctx, stateDir, purge, localOnly, out, errOut)
	return err
}

// UninstallWithOutcome disables and removes the systemd unit and optionally
// purges local state, returning the details needed by
// `inferlink uninstall --json`.
func UninstallWithOutcome(ctx context.Context, stateDir string, purge, localOnly bool, out, errOut io.Writer) (UninstallOutcome, error) {
	var outcome UninstallOutcome
	absDir, err := filepath.Abs(stateDir)
	if err != nil {
		return outcome, err
	}
	outcome.StateDir = absDir
	var connectID string
	if state, err := readState(absDir); err == nil {
		connectID = state.ConnectID
		outcome.ConnectID = connectID
	}
	name, unitPath, user, found := findInstalledUnit(absDir, connectID)
	if found {
		outcome.Unit = name
		outcome.UnitPath = unitPath
		run := func(ctx context.Context, args ...string) error {
			cmd := exec.CommandContext(ctx, "systemctl", args...)
			cmd.Stdout, cmd.Stderr = errOut, errOut
			return cmd.Run()
		}
		if err := uninstall(ctx, unitPath, name, user, run); err != nil {
			return outcome, err
		}
		outcome.RemovedUnit = true
		fmt.Fprintf(out, "已卸载服务  %s\n", unitPath)
	} else if !purge {
		fmt.Fprintf(out, "未找到对应的 systemd 服务单元\n")
	}
	if purge {
		removeOutcome, err := RemoveWithOutcome(ctx, absDir, localOnly, out, errOut)
		if removeOutcome.ConnectID != "" {
			outcome.ConnectID = removeOutcome.ConnectID
		}
		outcome.RemoteUnpaired = removeOutcome.RemoteUnpaired
		outcome.Purged = err == nil
		if err != nil {
			return outcome, err
		}
	}
	return outcome, nil
}

func uninstall(ctx context.Context, unitPath, name string, user bool, run systemctlRunner) error {
	var scope []string
	if user {
		scope = []string{"--user"}
	}
	// Best-effort disable --now; unit might already be inactive.
	_ = run(ctx, append(scope, "disable", "--now", name)...)
	if err := os.Remove(unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := run(ctx, append(scope, "daemon-reload")...); err != nil {
		return fmt.Errorf("systemctl daemon-reload 失败：%w", err)
	}
	return nil
}

// Remove unpairs the connector on the relay (unless localOnly is true), stops
// any running process / systemd unit for stateDir, securely wipes key.pem, and
// removes local connector files.
func Remove(ctx context.Context, stateDir string, localOnly bool, out, errOut io.Writer) error {
	_, err := RemoveWithOutcome(ctx, stateDir, localOnly, out, errOut)
	return err
}

// RemoveWithOutcome unpairs, stops and wipes local state, returning the details
// needed by `inferlink remove --json`.
func RemoveWithOutcome(ctx context.Context, stateDir string, localOnly bool, out, errOut io.Writer) (RemoveOutcome, error) {
	var outcome RemoveOutcome
	absDir, err := filepath.Abs(stateDir)
	if err != nil {
		return outcome, err
	}
	outcome.StateDir = absDir
	outcome.LocalOnly = localOnly
	state, stateErr := readState(absDir)
	label := absDir
	var connectID string
	if stateErr == nil {
		label = displayID(state)
		connectID = state.ConnectID
		outcome.ConnectID = connectID
	}

	remoteNote := "（未通知中继解绑）"
	if !localOnly && stateErr == nil {
		key, keyErr := readKey(absDir)
		if keyErr == nil {
			id, idErr := makeIdentity(state, key)
			if idErr == nil {
				opts := Defaults()
				_ = applySavedOptions(&opts, state.Options)
				server, parseErr := parseURL(state.Server, "--server")
				if parseErr != nil {
					return outcome, parseErr
				}
				tlsCfg, tlsErr := clientTLS(opts.CAFile, true)
				if tlsErr != nil {
					return outcome, tlsErr
				}
				client := relayClient(tlsCfg, true)
				defer client.CloseIdleConnections()
				alreadyInvalid, unpairErr := unpair(ctx, client, server, id)
				if unpairErr != nil {
					return outcome, fmt.Errorf("%w：%w（如需仅清理本机状态，请加 --local-only）", ErrUnpairFailed, unpairErr)
				}
				outcome.RemoteUnpaired = true
				if alreadyInvalid {
					remoteNote = "（中继侧凭证已失效或已解绑）"
				} else {
					remoteNote = "（已向中继解绑）"
				}
			}
		}
	}

	if name, unitPath, user, found := findInstalledUnit(absDir, connectID); found {
		run := func(ctx context.Context, args ...string) error {
			cmd := exec.CommandContext(ctx, "systemctl", args...)
			cmd.Stdout, cmd.Stderr = errOut, errOut
			return cmd.Run()
		}
		if err := uninstall(ctx, unitPath, name, user, run); err != nil {
			return outcome, err
		}
		fmt.Fprintf(out, "已卸载服务  %s\n", unitPath)
	}

	if _, err := stopNonSystemd(ctx, absDir); err != nil {
		return outcome, err
	}

	if err := zeroAndRemove(filepath.Join(absDir, "key.pem")); err != nil {
		return outcome, err
	}
	for _, name := range []string{"state.json", "connector.lock", "control.sock", "daemon.log", "daemon.log.1"} {
		if err := os.Remove(filepath.Join(absDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return outcome, err
		}
	}
	_ = os.Remove(controlSocketPath(absDir))
	// Remove directory only if now empty (safe for custom/legacy directories).
	_ = os.Remove(absDir)
	outcome.Removed = true
	fmt.Fprintf(out, "已移除本地实例  %s%s\n", label, remoteNote)
	return outcome, nil
}

func systemdArg(arg string) string {
	return strconv.Quote(strings.NewReplacer("%", "%%", "$", "$$").Replace(arg))
}
