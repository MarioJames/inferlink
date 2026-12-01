// Package relay authenticates connector sessions and serves HTTP data and management endpoints.
package relay

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/redis/go-redis/v9"
)

type Config struct {
	ListenPublic, ListenData, ListenPeer, ListenInternal        string
	PeerAddr, RedisURL, Domain, CACert, CAKey, TicketPrivateKey string
	APIToken, ServerURL, AllowedCallerCIDRs, TrustedProxyHeader string
	TLSCert, TLSKey, BaseURLPort                                string
	Logger                                                      *slog.Logger
}

type Addresses struct {
	Public, Data, Peer, Internal string
}

type connectorSession struct {
	*yamux.Session
	socket      *websocket.Conn
	connectedAt int64
}

func (session *connectorSession) close() {
	_ = session.socket.CloseNow()
	_ = session.Close()
}

type tunnelSessions struct {
	instance, fingerprint string
	sessions              []*connectorSession
	next                  int
}

type Server struct {
	addresses                                  Addresses
	peerAddr, domain, token, serverURL         string
	baseURLSuffix                              string
	issuer                                     *certificateIssuer
	callerNetworks                             []netip.Prefix
	trustedProxyHeader                         string
	roots                                      *x509.CertPool
	redis                                      *redis.Client
	tunnelTransport                            *http.Transport
	log                                        *slog.Logger
	ctx                                        context.Context
	cancel                                     context.CancelFunc
	public, data, internal                     *http.Server
	publicListener, dataListener, peerListener net.Listener
	// Workers added after Start hold mu and check that Close has not started.
	workers    sync.WaitGroup
	closeOnce  sync.Once
	drainOnce  sync.Once
	goAwayDone chan struct{}

	mu                        sync.Mutex
	tunnels                   map[string]*tunnelSessions
	connections               map[net.Conn]struct{}
	draining, stopped, closed bool
	active                    int
	idle                      chan struct{}
}

const redisTimeout = 3 * time.Second

// Start binds the four listeners and subscribes to revocations before serving.
func Start(config Config) (*Server, error) {
	issuer, err := loadIssuer(config)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(issuer.ca)
	serverURL, err := url.Parse(config.ServerURL)
	if err != nil || (serverURL.Scheme != "http" && serverURL.Scheme != "https") ||
		serverURL.Hostname() == "" || serverURL.User != nil || serverURL.RawQuery != "" || serverURL.Fragment != "" {
		return nil, errors.New("invalid connector server URL")
	}
	networks, err := parseCallerNetworks(config.AllowedCallerCIDRs)
	if err != nil {
		return nil, err
	}
	switch config.TrustedProxyHeader {
	case "", "X-Forwarded-For", "X-Real-IP":
	default:
		return nil, errors.New("trusted proxy header must be X-Forwarded-For or X-Real-IP")
	}
	config.Domain = strings.ToLower(config.Domain)
	peerHost, peerPort, err := net.SplitHostPort(config.PeerAddr)
	_, portErr := strconv.ParseUint(peerPort, 10, 16)
	if err != nil || peerHost == "" || portErr != nil || config.Domain == "" || config.APIToken == "" {
		return nil, errors.New("peer address, tunnel domain and API token are required")
	}
	options, err := redis.ParseURL(config.RedisURL)
	if err != nil {
		return nil, errors.New("invalid Redis URL")
	}
	var tlsConfig *tls.Config
	if config.TLSCert != "" || config.TLSKey != "" {
		cert, err := tls.LoadX509KeyPair(config.TLSCert, config.TLSKey)
		if err != nil {
			return nil, errors.New("could not load public TLS key pair")
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	listeners := make([]net.Listener, 0, 4)
	for _, endpoint := range []struct{ name, addr string }{
		{"public", config.ListenPublic}, {"data", config.ListenData},
		{"peer", config.ListenPeer}, {"internal", config.ListenInternal},
	} {
		listener, err := net.Listen("tcp", endpoint.addr)
		if err != nil {
			for _, listener := range listeners {
				_ = listener.Close()
			}
			return nil, fmt.Errorf("could not bind %s listener: %w", endpoint.name, err)
		}
		listeners = append(listeners, listener)
	}
	if peerPort == "0" {
		_, port, _ := net.SplitHostPort(listeners[2].Addr().String())
		config.PeerAddr = net.JoinHostPort(peerHost, port)
	}
	options.ContextTimeoutEnabled = true
	client := redis.NewClient(options)
	ctx, cancel := context.WithCancel(context.Background())
	sub := client.Subscribe(ctx, revokeChannel)
	startup, done := context.WithTimeout(ctx, redisTimeout)
	_, err = sub.ReceiveTimeout(startup, redisTimeout)
	done()
	if err != nil {
		cancel()
		_ = sub.Close()
		_ = client.Close()
		for _, listener := range listeners {
			_ = listener.Close()
		}
		return nil, errors.New("could not subscribe to Redis revocations")
	}
	logger := config.Logger
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		addresses: Addresses{listeners[0].Addr().String(), listeners[1].Addr().String(), listeners[2].Addr().String(), listeners[3].Addr().String()},
		peerAddr:  config.PeerAddr, domain: config.Domain, token: config.APIToken,
		serverURL: strings.TrimRight(config.ServerURL, "/"), issuer: issuer,
		baseURLSuffix:  baseURLSuffix(config.Domain, config.BaseURLPort),
		callerNetworks: networks, trustedProxyHeader: config.TrustedProxyHeader,
		roots: roots, redis: client, log: logger, ctx: ctx, cancel: cancel,
		publicListener: listeners[0], dataListener: listeners[1], peerListener: listeners[2],
		goAwayDone: make(chan struct{}), idle: make(chan struct{}),
		tunnels: make(map[string]*tunnelSessions), connections: make(map[net.Conn]struct{}),
	}
	close(s.idle)
	s.public = &http.Server{Handler: s.publicHandler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, ErrorLog: sanitizedHTTPLogger(logger, "public")}
	s.internal = &http.Server{Handler: s.internalHandler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, ErrorLog: sanitizedHTTPLogger(logger, "internal")}
	s.tunnelTransport = &http.Transport{
		DisableCompression: true, DisableKeepAlives: true, DialTLSContext: s.dialTunnel,
	}
	s.data = &http.Server{Handler: http.HandlerFunc(s.handleData), ReadHeaderTimeout: 5 * time.Second, ErrorLog: sanitizedHTTPLogger(logger, "data")}
	public, data := s.publicListener, s.dataListener
	if tlsConfig != nil {
		public = tls.NewListener(public, tlsConfig)
		data = tls.NewListener(data, tlsConfig)
	}
	s.workers.Go(func() { s.serveHTTP(s.public, public, "public") })
	s.workers.Go(func() { s.serveHTTP(s.internal, listeners[3], "internal") })
	s.workers.Go(func() { s.serveHTTP(s.data, data, "data") })
	s.workers.Go(func() { s.servePeer() })
	s.workers.Go(func() { s.maintainRegistry(sub) })
	return s, nil
}

func (s *Server) Addresses() Addresses { return s.addresses }

func (s *Server) serveHTTP(server *http.Server, listener net.Listener, name string) {
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
		s.log.Error("HTTP listener stopped", "listener", name)
	}
}

func yamuxConfig() *yamux.Config {
	config := yamux.DefaultConfig()
	config.KeepAliveInterval = 15 * time.Second
	config.ConnectionWriteTimeout = 30 * time.Second
	config.MaxStreamWindowSize = 1 << 20
	config.AcceptBacklog = 256
	config.LogOutput = io.Discard
	return config
}

// Drain withdraws the replica from the registry and waits for routed streams.
// The caller closes the server after Drain returns, including on timeout.
func (s *Server) Drain(ctx context.Context) error {
	s.drainOnce.Do(func() {
		s.mu.Lock()
		if s.closed {
			close(s.goAwayDone)
			s.mu.Unlock()
			return
		}
		s.draining = true
		s.withdrawRegistry(ctx)
		_ = s.publicListener.Close()
		var sessions []*connectorSession
		for _, group := range s.tunnels {
			sessions = append(sessions, group.sessions...)
		}
		// GoAway must be sent even when no stream is in flight.
		s.workers.Go(func() {
			var sends sync.WaitGroup
			for _, session := range sessions {
				sends.Go(func() { _ = session.GoAway() })
			}
			sends.Wait()
			close(s.goAwayDone)
		})
		s.mu.Unlock()
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.goAwayDone:
	}
	for {
		s.mu.Lock()
		if s.active == 0 {
			s.stopped = true
			s.mu.Unlock()
			return nil
		}
		idle := s.idle
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-idle:
		}
	}
}

// Close shuts down the listeners, sessions and background workers.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.stopped, s.closed = true, true
		ctx, cancel := context.WithTimeout(context.Background(), redisTimeout)
		s.withdrawRegistry(ctx)
		cancel()
		var sessions []*connectorSession
		for _, group := range s.tunnels {
			sessions = append(sessions, group.sessions...)
		}
		for conn := range s.connections {
			_ = conn.Close()
		}
		s.mu.Unlock()

		s.cancel()
		_ = s.public.Close()
		_ = s.internal.Close()
		_ = s.data.Close()
		_ = s.peerListener.Close()
		for _, session := range sessions {
			session.close()
		}
		s.workers.Wait()
		_ = s.redis.Close()
	})
}

// baseURLSuffix is what follows the connectId in a tunnel's base URL. Callers
// reach the data listener on 443 unless the deployment publishes another port.
func baseURLSuffix(domain, port string) string {
	if port == "" || port == "443" {
		return "." + domain
	}
	return "." + net.JoinHostPort(domain, port)
}

type sanitizedLogWriter struct {
	logger   *slog.Logger
	listener string
}

func (w sanitizedLogWriter) Write(p []byte) (int, error) {
	// Never echo raw net/http error text that might include request lines or headers.
	w.logger.Warn("HTTP server event", "listener", w.listener)
	return len(p), nil
}

func sanitizedHTTPLogger(logger *slog.Logger, listener string) *log.Logger {
	return log.New(sanitizedLogWriter{logger: logger, listener: listener}, "", 0)
}
