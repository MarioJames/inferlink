package connector

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/MarioJames/inferlink/internal/i18n"
)

// Logs prints the connector's own control-plane log (daemon.log or systemd journal).
func Logs(ctx context.Context, stateDir string, lines int, follow bool, out, errOut io.Writer) error {
	if lines <= 0 {
		lines = 50
	}
	absDir, err := filepath.Abs(stateDir)
	if err != nil {
		return err
	}
	state, stateErr := readState(absDir)
	logPath := defaultLogPath(absDir)
	if _, err := os.Stat(logPath); errors.Is(err, os.ErrNotExist) {
		if stateErr == nil {
			if unit, user, active := activeSystemdUnit(ctx, absDir, state.ConnectID); active {
				args := []string{}
				if user {
					args = append(args, "--user")
				}
				args = append(args, "-u", unit, "-n", strconv.Itoa(lines), "--no-pager")
				if follow {
					args = append(args, "-f")
				}
				cmd := exec.CommandContext(ctx, "journalctl", args...)
				cmd.Stdout, cmd.Stderr = out, errOut
				if err := cmd.Run(); err != nil {
					if ctx.Err() != nil {
						return nil
					}
					return i18n.Errorf("logs.journal_failed", err)
				}
				return nil
			}
		}
		return i18n.Errorf("logs.no_file", logPath)
	}

	tailLines, offset, err := readTailLines(logPath, lines)
	if err != nil {
		return err
	}
	for _, line := range tailLines {
		fmt.Fprintln(out, line)
	}
	if !follow {
		return nil
	}
	return followLogFile(ctx, logPath, offset, out)
}

func readTailLines(path string, n int) ([]string, int64, error) {
	var all []string
	if backupLines, err := readAllLines(path + ".1"); err == nil {
		all = append(all, backupLines...)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		all = append(all, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return nil, 0, err
	}
	offset, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, 0, err
	}
	if len(all) > n {
		all = all[len(all)-n:]
	}
	return all, offset, nil
}

func readAllLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var lines []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	return lines, scanner.Err()
}

func followLogFile(ctx context.Context, path string, offset int64, out io.Writer) error {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	buf := make([]byte, 16<<10)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			if info.Size() < offset {
				// File rotated.
				offset = 0
			}
			if info.Size() == offset {
				continue
			}
			f, err := os.Open(path)
			if err != nil {
				continue
			}
			_, _ = f.Seek(offset, io.SeekStart)
			for {
				n, readErr := f.Read(buf)
				if n > 0 {
					_, _ = out.Write(buf[:n])
					offset += int64(n)
				}
				if readErr != nil {
					break
				}
			}
			f.Close()
		}
	}
}
