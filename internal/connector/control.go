package connector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/MarioJames/inferlink/internal/i18n"
)

// RuntimeInfo is served over the local control Unix socket while a connector
// instance is running.
type RuntimeInfo struct {
	PID            int       `json:"pid"`
	Mode           string    `json:"mode"`
	StartedAt      time.Time `json:"startedAt"`
	SessionsReady  int       `json:"sessionsReady"`
	SessionsTarget int       `json:"sessionsTarget"`
	LastError      string    `json:"lastError,omitempty"`
	ConnectID      string    `json:"connectId"`
	Name           string    `json:"name,omitempty"`
	LogFile        string    `json:"logFile,omitempty"`
}

// controlSocketPath returns a deterministic Unix domain socket path for dir,
// falling back to a short runtime directory if dir/control.sock exceeds the
// 108-byte sockaddr_un limit.
func controlSocketPath(dir string) string {
	abs, err := filepath.Abs(dir)
	if err == nil {
		dir = abs
	}
	direct := filepath.Join(dir, "control.sock")
	if len(direct) <= 96 {
		return direct
	}
	sum := sha256.Sum256([]byte(dir))
	name := hex.EncodeToString(sum[:8]) + ".sock"
	if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(runtimeDir) {
		candidate := filepath.Join(runtimeDir, "inferlink", name)
		if len(candidate) <= 96 {
			return candidate
		}
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("inferlink-%d", os.Geteuid()), name)
}

type controlServer struct {
	path     string
	listener net.Listener
	server   *http.Server
}

func startControlServer(dir string, statusFn func() RuntimeInfo, stopFn func()) (*controlServer, error) {
	sockPath := controlSocketPath(dir)
	if err := os.MkdirAll(filepath.Dir(sockPath), 0700); err != nil {
		return nil, err
	}
	_ = os.Remove(sockPath)
	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sockPath, 0600); err != nil {
		listener.Close()
		_ = os.Remove(sockPath)
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(statusFn())
	})
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		go stopFn()
	})
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 2 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	go func() { _ = srv.Serve(listener) }()
	return &controlServer{path: sockPath, listener: listener, server: srv}, nil
}

func (s *controlServer) Close() {
	if s == nil {
		return
	}
	_ = s.server.Close()
	_ = s.listener.Close()
	_ = os.Remove(s.path)
}

func controlClient(sockPath string) *http.Client {
	return &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func queryControlStatus(dir string) (*RuntimeInfo, error) {
	sockPath := controlSocketPath(dir)
	client := controlClient(sockPath)
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://unix/status")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("control status HTTP %d", resp.StatusCode)
	}
	var info RuntimeInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&info); err != nil {
		return nil, err
	}
	return &info, nil
}

func requestControlStop(dir string) error {
	sockPath := controlSocketPath(dir)
	client := controlClient(sockPath)
	defer client.CloseIdleConnections()
	resp, err := client.Post("http://unix/stop", "", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
		return errors.New(i18n.T("conn.stop_not_accepted"))
	}
	return nil
}
