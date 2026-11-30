package main

import (
	"context"
	"flag"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/MarioJames/inferlink/internal/relay"
	"github.com/redis/go-redis/v9"
)

func env(name, fallback string) string {
	if value, ok := os.LookupEnv(name); ok {
		return value
	}
	return fallback
}

type redisLogger struct{ logger *slog.Logger }

func (l redisLogger) Printf(ctx context.Context, format string, _ ...any) {
	// Redis error arguments can contain details from the remote server.
	l.logger.WarnContext(ctx, "Redis client event", "format", format)
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	slog.SetDefault(logger)
	redis.SetLogger(redisLogger{logger})
	os.Exit(run(logger))
}

func run(logger *slog.Logger) int {
	var config relay.Config
	config.Logger = logger
	var peerDefault string
	if podIP := os.Getenv("INFERLINK_POD_IP"); podIP != "" {
		peerDefault = net.JoinHostPort(podIP, "9444")
	}
	flag.StringVar(&config.ListenPublic, "listen-public", env("INFERLINK_LISTEN_PUBLIC", ":8443"), "public HTTP listen address")
	flag.StringVar(&config.ListenData, "listen-data", env("INFERLINK_LISTEN_DATA", ":9443"), "caller HTTP listen address")
	flag.StringVar(&config.ListenPeer, "listen-peer", env("INFERLINK_LISTEN_PEER", ":9444"), "peer TCP listen address")
	flag.StringVar(&config.ListenInternal, "listen-internal", env("INFERLINK_LISTEN_INTERNAL", ":9080"), "internal HTTP listen address")
	flag.StringVar(&config.PeerAddr, "peer-addr", env("INFERLINK_PEER_ADDR", peerDefault), "advertised peer address")
	flag.StringVar(&config.RedisURL, "redis-url", env("INFERLINK_REDIS_URL", ""), "Redis URL")
	flag.StringVar(&config.Domain, "domain", env("INFERLINK_DOMAIN", ""), "tunnel DNS suffix")
	flag.StringVar(&config.BaseURLPort, "base-url-port", env("INFERLINK_BASE_URL_PORT", ""), "port callers use to reach the data listener, when not 443")
	flag.StringVar(&config.CACert, "ca-cert", env("INFERLINK_CA_CERT", ""), "tunnel CA PEM")
	flag.StringVar(&config.APIToken, "service-token", env("INFERLINK_API_TOKEN", ""), "management API bearer token")
	flag.StringVar(&config.CAKey, "ca-key", env("INFERLINK_CA_KEY", ""), "tunnel CA private key PEM")
	flag.StringVar(&config.TicketPrivateKey, "ticket-private-key", env("INFERLINK_TICKET_PRIVATE_KEY", ""), "ticket signing key PEM")
	flag.StringVar(&config.ServerURL, "server-url", env("INFERLINK_SERVER_URL", ""), "public connector server URL")
	flag.StringVar(&config.AllowedCallerCIDRs, "allowed-caller-cidrs", env("INFERLINK_ALLOWED_CALLER_CIDRS", ""), "comma-separated permitted source networks")
	flag.StringVar(&config.TrustedProxyHeader, "trusted-proxy-header", env("INFERLINK_TRUSTED_PROXY_HEADER", ""), "source address header from the directly connected proxy")
	flag.StringVar(&config.TLSCert, "tls-cert", env("INFERLINK_TLS_CERT", ""), "public and data TLS certificate file")
	flag.StringVar(&config.TLSKey, "tls-key", env("INFERLINK_TLS_KEY", ""), "public and data TLS key file")
	drain := flag.String("drain-timeout", env("INFERLINK_DRAIN_TIMEOUT", "3600s"), "time to wait for routed streams")
	// Flag help must never print environment-derived secrets as defaults.
	for _, name := range []string{"redis-url", "ca-cert", "ca-key", "ticket-private-key", "service-token"} {
		flag.Lookup(name).DefValue = ""
	}
	flag.Parse()
	drainTimeout, err := time.ParseDuration(*drain)
	if err != nil || drainTimeout < 0 {
		logger.Error("invalid drain timeout")
		return 1
	}

	signals, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	server, err := relay.Start(config)
	if err != nil {
		logger.Error("could not start relay", "error", err)
		return 1
	}
	defer server.Close()
	logger.Info("relay started", "listeners", server.Addresses())
	<-signals.Done()
	stop()
	ctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()
	if err := server.Drain(ctx); err != nil {
		logger.Warn("relay drain timed out")
	}
	return 0
}
