package connector

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

func Status(dir string, out io.Writer) error {
	state, err := readState(dir)
	if errors.Is(err, os.ErrNotExist) {
		_, err := fmt.Fprintln(out, "未配对")
		return err
	}
	if err != nil {
		return fmt.Errorf("读取 --state-dir %q 失败：%w", dir, err)
	}
	running, err := stateInUse(dir)
	if err != nil {
		return err
	}
	status := "已配对，未运行"
	if running {
		status = "已配对，进程运行中"
	}
	_, err = fmt.Fprintf(out, "%s  connectId=%s  指纹 %s\n", status, state.ConnectID, state.Fingerprint)
	return err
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
