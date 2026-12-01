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

type systemctlRunner func(context.Context, ...string) error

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
	absDir, err := filepath.Abs(stateDir)
	if err != nil {
		return err
	}
	state, err := readState(absDir)
	if err != nil {
		return fmt.Errorf("安装服务前请先完成配对（读取 %q 失败：%w）", absDir, err)
	}
	key, err := readKey(absDir)
	if err != nil {
		return fmt.Errorf("安装服务前需要有效私钥：%w", err)
	}
	if _, err := makeIdentity(state, key); err != nil {
		return fmt.Errorf("实例身份无效：%w", err)
	}

	// If a standalone daemon is already running for this directory, stop it
	// cleanly before handing control over to systemd.
	if _, _, active := activeSystemdUnit(ctx, absDir, state.ConnectID); !active {
		if _, err := stopNonSystemd(ctx, absDir); err != nil {
			return fmt.Errorf("停止现有进程以便 systemd 接管失败：%w", err)
		}
	}

	binary, err := os.Executable()
	if err != nil {
		return err
	}
	user := os.Geteuid() != 0
	unitDir, err := systemdUnitDir(user)
	if err != nil {
		return err
	}
	name := UnitName(state.ConnectID)
	run := func(ctx context.Context, args ...string) error {
		cmd := exec.CommandContext(ctx, "systemctl", args...)
		cmd.Stdout, cmd.Stderr = errOut, errOut
		return cmd.Run()
	}
	if err := install(ctx, binary, absDir, unitDir, name, state.Name, user, run); err != nil {
		return err
	}
	fmt.Fprintf(out, "已安装并启用  %s\n", filepath.Join(unitDir, name))
	return nil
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
// true, it also removes the local instance state directory.
func Uninstall(ctx context.Context, stateDir string, purge bool, out, errOut io.Writer) error {
	absDir, err := filepath.Abs(stateDir)
	if err != nil {
		return err
	}
	var connectID string
	if state, err := readState(absDir); err == nil {
		connectID = state.ConnectID
	}
	name, unitPath, user, found := findInstalledUnit(absDir, connectID)
	if found {
		run := func(ctx context.Context, args ...string) error {
			cmd := exec.CommandContext(ctx, "systemctl", args...)
			cmd.Stdout, cmd.Stderr = errOut, errOut
			return cmd.Run()
		}
		if err := uninstall(ctx, unitPath, name, user, run); err != nil {
			return err
		}
		fmt.Fprintf(out, "已卸载服务  %s\n", unitPath)
	} else if !purge {
		fmt.Fprintf(out, "未找到对应的 systemd 服务单元\n")
	}
	if purge {
		return Remove(ctx, absDir, out, errOut)
	}
	return nil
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

// Remove stops any running process / systemd unit for stateDir, securely wipes
// key.pem, and removes local connector files.
func Remove(ctx context.Context, stateDir string, out, errOut io.Writer) error {
	absDir, err := filepath.Abs(stateDir)
	if err != nil {
		return err
	}
	state, stateErr := readState(absDir)
	label := absDir
	var connectID string
	if stateErr == nil {
		label = displayID(state)
		connectID = state.ConnectID
	}

	if name, unitPath, user, found := findInstalledUnit(absDir, connectID); found {
		run := func(ctx context.Context, args ...string) error {
			cmd := exec.CommandContext(ctx, "systemctl", args...)
			cmd.Stdout, cmd.Stderr = errOut, errOut
			return cmd.Run()
		}
		if err := uninstall(ctx, unitPath, name, user, run); err != nil {
			return err
		}
		fmt.Fprintf(out, "已卸载服务  %s\n", unitPath)
	}

	if _, err := stopNonSystemd(ctx, absDir); err != nil {
		return err
	}

	if err := zeroAndRemove(filepath.Join(absDir, "key.pem")); err != nil {
		return err
	}
	for _, name := range []string{"state.json", "connector.lock", "control.sock", "daemon.log", "daemon.log.1"} {
		if err := os.Remove(filepath.Join(absDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_ = os.Remove(controlSocketPath(absDir))
	// Remove directory only if now empty (safe for custom/legacy directories).
	_ = os.Remove(absDir)
	fmt.Fprintf(out, "已移除本地实例  %s（如需彻底撤销隧道，请在管理端删除）\n", label)
	return nil
}

func systemdArg(arg string) string {
	return strconv.Quote(strings.NewReplacer("%", "%%", "$", "$$").Replace(arg))
}
