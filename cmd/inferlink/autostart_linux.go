package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/MarioJames/inferlink/internal/connector"
	"github.com/MarioJames/inferlink/internal/i18n"
	"golang.org/x/sys/unix"
)

func offerAutostart(ctx context.Context, stateDir, logFile string, out, errOut io.Writer) error {
	stdout, ok := out.(*os.File)
	if !ok {
		return nil
	}
	if _, err := unix.IoctlGetTermios(int(stdout.Fd()), unix.TCGETS); err != nil {
		return nil
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return nil
	}

	// The pairing code may have been redirected to stdin by the shell.
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer tty.Close()
	foreground, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)
	if err != nil || foreground != unix.Getpgrp() {
		return nil
	}
	stop := context.AfterFunc(ctx, func() { _ = tty.Close() })
	defer stop()
	if !confirmAutostart(tty, os.Geteuid() == 0) || ctx.Err() != nil {
		return nil
	}

	if err := connector.Install(ctx, stateDir, out, errOut); err != nil {
		fmt.Fprint(errOut, i18n.T("autostart.failed", err))
		// Install hands off the running connection to systemd. If the handoff
		// fails, restore detached operation using the saved identity.
		if restartErr := connector.StartDaemon(ctx, stateDir, logFile, out); restartErr != nil &&
			!errors.Is(restartErr, connector.ErrAlreadyRunning) {
			return i18n.Errorf("autostart.restore_fail", restartErr)
		}
		fmt.Fprintln(out, i18n.T("autostart.still_bg"))
	}
	return nil
}

func confirmAutostart(tty io.ReadWriter, systemService bool) bool {
	prompt := i18n.T("autostart.ask_system")
	if !systemService {
		prompt = i18n.T("autostart.ask_user")
	}
	if _, err := fmt.Fprint(tty, prompt); err != nil {
		return false
	}
	reply, err := bufio.NewReader(tty).ReadString('\n')
	if err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(reply)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}
