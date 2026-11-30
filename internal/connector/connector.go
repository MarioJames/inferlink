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
	"sync"
	"sync/atomic"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
)

type Options struct {
	StateDir             string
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
}

func Run(ctx context.Context, options Options, pairing bool, out io.Writer, log *slog.Logger) error {
	err := run(ctx, options, pairing, out, log)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func run(ctx context.Context, options Options, pairing bool, out io.Writer, log *slog.Logger) error {
	if options.Sessions <= 0 || options.MaxConcurrency <= 0 ||
		options.QueueTimeout < 0 || options.ResumeWindow < 0 ||
		options.ResumeBuffer < 0 || options.ResumeBufferTotal < 0 {
		return errors.New("会话数和并发数必须大于零，超时和缓冲区大小必须为非负值")
	}
	lock, err := lockState(options.StateDir)
	if err != nil {
		return err
	}
	defer lock.Close()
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
	return c.serve(ctx)
}

func prepare(ctx context.Context, options Options, pairing bool, out io.Writer, log *slog.Logger) (*connector, error) {
	state, err := readState(options.StateDir)
	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && (!fresh || !pairing) {
		return nil, fmt.Errorf("读取 --state-dir %q 失败：%w", options.StateDir, err)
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
	c := &connector{
		options: options, out: out, log: log, server: server, upstream: upstream,
		controlClient: relayClient(serverTLS, false),
		sessionClient: relayClient(serverTLS, true),
		transport: &http.Transport{
			Proxy: nil, DisableCompression: true, ForceAttemptHTTP2: false,
			TLSClientConfig: upstreamTLS, IdleConnTimeout: 90 * time.Second,
		},
	}

	var id *identity
	if fresh {
		id, err = pair(ctx, c.controlClient, server, state.Upstream, options.StateDir, token)
		if err == nil {
			fmt.Fprintf(out, "配对成功  connectId=%s  指纹 %s\n", id.state.ConnectID, id.state.Fingerprint)
		}
	} else {
		key, keyErr := readKey(options.StateDir)
		if keyErr != nil {
			return nil, keyErr
		}
		id, err = makeIdentity(state, key)
		if err == nil && pairing {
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
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	display := *c.upstream
	display.RawQuery, display.ForceQuery = "", false
	path := "/v1/models"
	for {
		target := appendPath(c.upstream, path, path)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			fmt.Fprintf(c.out, "上游不可达  %s：无法创建探测请求\n", display.String())
			return
		}
		resp, err := c.transport.RoundTrip(req)
		if err != nil {
			fmt.Fprintf(c.out, "上游不可达  %s：%s\n", display.String(), err)
			return
		}
		if resp.StatusCode == http.StatusNotFound && path == "/v1/models" {
			resp.Body.Close()
			path = "/api/tags"
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			resp.Body.Close()
			fmt.Fprintf(c.out, "上游不可达  %s：GET %s %d\n", display.String(), path, resp.StatusCode)
			return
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
		fmt.Fprintf(c.out, "上游可达  %s  GET %s %d%s\n", display.String(), path, resp.StatusCode, count)
		return
	}
}
