package connector

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
)

type Options struct {
	StateDir             string
	Name                 string
	Server               string
	Token                string
	Upstream             string
	Sessions             int
	MaxConcurrency       int
	QueueTimeout         time.Duration
	ResumeWindow         time.Duration
	ResumeBuffer         int64
	ResumeBufferTotal    int64
	CAFile               string
	UpstreamCAFile       string
	AllowManagementPaths bool

	// Extended CLI/runtime options (optional; zero values preserve existing behavior).
	PairOnly      bool
	Mode          string
	LogFile       string
	ExplicitFlags map[string]bool
	OnReady       func(RuntimeInfo)
}

func Defaults() Options {
	return Options{
		Sessions: 2, MaxConcurrency: 32, QueueTimeout: 30 * time.Second,
		ResumeWindow: time.Minute, ResumeBuffer: 16 << 20, ResumeBufferTotal: 512 << 20,
	}
}

type connector struct {
	options       Options
	out           io.Writer
	log           *slog.Logger
	current       atomic.Pointer[identity]
	server        *url.URL
	upstream      *url.URL
	controlClient *http.Client
	sessionClient *http.Client
	transport     *http.Transport
	renewMu       sync.Mutex

	statusMu      sync.Mutex
	startedAt     time.Time
	sessionsReady int
	lastError     string
	readyOnce     sync.Once
}

func Run(ctx context.Context, options Options, pairing bool, out io.Writer, log *slog.Logger) error {
	err := run(ctx, options, pairing, out, log)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func run(ctx context.Context, options Options, pairing bool, out io.Writer, log *slog.Logger) error {
	if options.Name != "" && !ValidName(options.Name) {
		return fmt.Errorf("--name %q 无效：仅允许字母、数字、点、下划线和连字符，且以字母或数字开头（最多 64 字符）", options.Name)
	}
	if err := validateRuntimeOptions(options); err != nil {
		return err
	}
	// Validate pairing token before creating any files or directories.
	if pairing {
		if _, err := proto.ParseToken(options.Token); err != nil {
			return fmt.Errorf("--token 无效：%w", err)
		}
	}

	_, statErr := os.Stat(filepath.Join(options.StateDir, "state.json"))
	hadState := statErr == nil
	_, dirErr := os.Stat(options.StateDir)
	hadDir := dirErr == nil

	lock, err := lockState(options.StateDir)
	if err != nil {
		return err
	}
	cleanupEmpty := func() {
		lock.Close()
		if !hadState {
			if _, err := os.Stat(filepath.Join(options.StateDir, "state.json")); errors.Is(err, os.ErrNotExist) {
				_ = os.Remove(filepath.Join(options.StateDir, "connector.lock"))
				if !hadDir {
					_ = os.Remove(options.StateDir)
				}
			}
		}
	}
	defer cleanupEmpty()

	c, err := prepare(ctx, options, pairing, out, log)
	if err != nil {
		return err
	}
	defer c.transport.CloseIdleConnections()
	defer c.controlClient.CloseIdleConnections()
	defer c.sessionClient.CloseIdleConnections()
	if err := c.renewIdentity(ctx, nil); err != nil {
		return fmt.Errorf("启动时续期失败：%w", err)
	}
	c.checkUpstream(ctx)
	if options.PairOnly {
		return nil
	}
	return c.serve(ctx)
}

func validateRuntimeOptions(options Options) error {
	if options.Sessions <= 0 || options.MaxConcurrency <= 0 ||
		options.QueueTimeout < 0 || options.ResumeWindow < 0 ||
		options.ResumeBuffer < 0 || options.ResumeBufferTotal < 0 {
		return errors.New("会话数和并发数必须大于零，超时和缓冲区大小必须为非负值")
	}
	return nil
}

func hasRuntimeOptionFlag(flags map[string]bool) bool {
	for _, name := range []string{
		"sessions", "max-concurrency", "queue-timeout", "resume-window",
		"resume-buffer", "resume-buffer-total", "ca-file", "upstream-ca-file", "allow-admin-paths",
	} {
		if flags[name] {
			return true
		}
	}
	return false
}

func detectMode(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if os.Getenv("INFERLINK_DAEMON_CHILD") == "1" {
		return "daemon"
	}
	if os.Getenv("INVOCATION_ID") != "" {
		return "systemd"
	}
	return "foreground"
}

func prepare(ctx context.Context, options Options, pairing bool, out io.Writer, log *slog.Logger) (*connector, error) {
	state, err := readState(options.StateDir)
	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && (!fresh || !pairing) {
		return nil, fmt.Errorf("读取 --state-dir %q 失败：%w", options.StateDir, err)
	}

	if !fresh {
		if err := applySavedOptions(&options, state.Options); err != nil {
			return nil, err
		}
		if err := validateRuntimeOptions(options); err != nil {
			return nil, err
		}
	}

	var token proto.PairingToken
	if pairing {
		token, err = proto.ParseToken(options.Token)
		if err != nil {
			return nil, fmt.Errorf("--token 无效：%w", err)
		}
		if !fresh && token.ConnectID != state.ConnectID {
			return nil, fmt.Errorf("--state-dir %q 已配对到 %s，请为 %s 使用另一个 --state-dir", options.StateDir, state.ConnectID, token.ConnectID)
		}
		state.Server, state.Upstream = options.Server, options.Upstream
		if options.Name != "" {
			state.Name = options.Name
		}
	} else {
		if options.Server != "" {
			state.Server = options.Server
		}
		if options.Upstream != "" {
			state.Upstream = options.Upstream
		}
		if options.Name != "" {
			state.Name = options.Name
		}
	}
	server, err := parseURL(state.Server, "--server")
	if err != nil {
		return nil, err
	}
	upstream, err := parseURL(state.Upstream, "--upstream")
	if err != nil {
		return nil, err
	}
	serverTLS, err := clientTLS(options.CAFile, true)
	if err != nil {
		return nil, err
	}
	upstreamTLS, err := clientTLS(options.UpstreamCAFile, false)
	if err != nil {
		return nil, err
	}
	savedOpts, err := buildSavedOptions(options)
	if err != nil {
		return nil, err
	}

	options.Mode = detectMode(options.Mode)
	c := &connector{
		options: options, out: out, log: log, server: server, upstream: upstream,
		startedAt:     time.Now().UTC(),
		controlClient: relayClient(serverTLS, false),
		sessionClient: relayClient(serverTLS, true),
		transport: &http.Transport{
			Proxy: nil, DisableCompression: true, ForceAttemptHTTP2: false,
			TLSClientConfig: upstreamTLS, IdleConnTimeout: 90 * time.Second,
		},
	}

	var id *identity
	if fresh {
		id, err = pair(ctx, c.controlClient, server, state.Upstream, options.StateDir, state.Name, savedOpts, token)
		if err == nil {
			namePart := ""
			if id.state.Name != "" {
				namePart = fmt.Sprintf("name=%s  ", id.state.Name)
			}
			fmt.Fprintf(out, "配对成功  %sconnectId=%s  指纹 %s\n", namePart, id.state.ConnectID, id.state.Fingerprint)
		}
	} else {
		key, keyErr := readKey(options.StateDir)
		if keyErr != nil {
			return nil, keyErr
		}
		stateChanged := pairing || options.Server != "" || options.Upstream != "" || options.Name != "" || hasRuntimeOptionFlag(options.ExplicitFlags)
		if stateChanged {
			state.Options = savedOpts
		}
		id, err = makeIdentity(state, key)
		if err == nil && stateChanged {
			err = writeState(options.StateDir, state)
		}
	}
	if err != nil {
		c.controlClient.CloseIdleConnections()
		return nil, err
	}
	c.current.Store(id)
	return c, nil
}

func (c *connector) runtimeInfo() RuntimeInfo {
	id := c.current.Load()
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	info := RuntimeInfo{
		PID:            os.Getpid(),
		Mode:           c.options.Mode,
		StartedAt:      c.startedAt,
		SessionsReady:  c.sessionsReady,
		SessionsTarget: c.options.Sessions,
		LastError:      c.lastError,
		LogFile:        c.options.LogFile,
	}
	if id != nil {
		info.ConnectID = id.state.ConnectID
		info.Name = id.state.Name
	}
	return info
}

func (c *connector) setSessionsReady(n int) {
	c.statusMu.Lock()
	c.sessionsReady = n
	if n > 0 {
		c.lastError = ""
	}
	c.statusMu.Unlock()
	if n > 0 {
		c.notifyReady()
	}
}

func (c *connector) setLastError(code string) {
	c.statusMu.Lock()
	c.lastError = code
	c.statusMu.Unlock()
}

func (c *connector) notifyReady() {
	if c.options.OnReady == nil {
		return
	}
	c.readyOnce.Do(func() {
		c.options.OnReady(c.runtimeInfo())
	})
}

// Concurrent rejections of one leaf share one renewal.
func (c *connector) renewIdentity(ctx context.Context, rejected *identity) error {
	c.renewMu.Lock()
	defer c.renewMu.Unlock()
	current := c.current.Load()
	if rejected != nil {
		if current != rejected {
			return nil
		}
	} else if time.Until(current.cert.Leaf.NotAfter) >= proto.RenewBefore {
		return nil
	}
	next, err := renew(ctx, c.controlClient, c.server, c.options.StateDir, current)
	if err != nil {
		return err
	}
	c.current.Store(next)
	return nil
}

func (c *connector) tlsConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return &c.current.Load().cert, nil
		},
	}
}

func (c *connector) checkUpstream(ctx context.Context) {
	ok, msg := probeUpstream(ctx, c.transport, c.upstream)
	if ok {
		fmt.Fprintf(c.out, "上游可达  %s\n", msg)
	} else {
		fmt.Fprintf(c.out, "上游不可达  %s\n", msg)
	}
}

func probeUpstream(ctx context.Context, transport *http.Transport, upstream *url.URL) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	display := *upstream
	display.RawQuery, display.ForceQuery = "", false
	path := "/v1/models"
	for {
		target := appendPath(upstream, path, path)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return false, fmt.Sprintf("%s：无法创建探测请求", display.String())
		}
		resp, err := transport.RoundTrip(req)
		if err != nil {
			var urlErr *url.Error
			if errors.As(err, &urlErr) {
				err = urlErr.Err
			}
			return false, fmt.Sprintf("%s：%s", display.String(), err)
		}
		if resp.StatusCode == http.StatusNotFound && path == "/v1/models" {
			resp.Body.Close()
			path = "/api/tags"
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			resp.Body.Close()
			return false, fmt.Sprintf("%s：GET %s %d", display.String(), path, resp.StatusCode)
		}
		var models struct {
			Data   []json.RawMessage `json:"data"`
			Models []json.RawMessage `json:"models"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&models)
		resp.Body.Close()
		count := ""
		if err == nil && (models.Data != nil || models.Models != nil) {
			count = fmt.Sprintf("（%d 个模型）", len(models.Data)+len(models.Models))
		}
		return true, fmt.Sprintf("%s  GET %s %d%s", display.String(), path, resp.StatusCode, count)
	}
}
