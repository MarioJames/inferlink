package connector

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const unitName = "inferlink.service"

type systemctlRunner func(context.Context, ...string) error

func Install(ctx context.Context, stateDir string, out, errOut io.Writer) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	user := os.Geteuid() != 0
	unitDir := "/etc/systemd/system"
	if user {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		unitDir = filepath.Join(home, ".config", "systemd", "user")
	}
	run := func(ctx context.Context, args ...string) error {
		cmd := exec.CommandContext(ctx, "systemctl", args...)
		cmd.Stdout, cmd.Stderr = errOut, errOut
		return cmd.Run()
	}
	if err := install(ctx, binary, stateDir, unitDir, user, run); err != nil {
		return err
	}
	fmt.Fprintf(out, "已安装并启用  %s\n", filepath.Join(unitDir, unitName))
	return nil
}

func install(ctx context.Context, binary, stateDir, unitDir string, user bool, run systemctlRunner) error {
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
	unit := fmt.Sprintf(`[Unit]
Description=inferlink private inference connector
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=%s run --state-dir %s
Restart=on-failure
RestartSec=5
RestartPreventExitStatus=1

[Install]
WantedBy=%s
`, systemdArg(binary), systemdArg(stateDir), target)

	if err := atomicWrite(unitDir, unitName, []byte(unit), 0644); err != nil {
		return err
	}
	if err := run(ctx, append(scope, "daemon-reload")...); err != nil {
		return fmt.Errorf("systemctl daemon-reload 失败：%w", err)
	}
	if err := run(ctx, append(scope, "enable", "--now", unitName)...); err != nil {
		return fmt.Errorf("systemctl enable --now 失败：%w", err)
	}
	return nil
}

func systemdArg(arg string) string {
	return strconv.Quote(strings.NewReplacer("%", "%%", "$", "$$").Replace(arg))
}
