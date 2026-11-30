package connector

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
)

type tunnelListener struct {
	ctx     context.Context
	stop    context.CancelFunc
	streams chan net.Conn
	tls     *tls.Config
}

func (l *tunnelListener) Accept() (net.Conn, error) {
	select {
	case <-l.ctx.Done():
		return nil, net.ErrClosed
	case stream := <-l.streams:
		return tls.Server(stream, l.tls), nil
	}
}

func (l *tunnelListener) Close() error {
	l.stop()
	return nil
}

func (l *tunnelListener) Addr() net.Addr { return tunnelAddr{} }

type tunnelAddr struct{}

func (tunnelAddr) Network() string { return "yamux" }
func (tunnelAddr) String() string  { return "inferlink" }

func (l *tunnelListener) acceptStreams(session *yamux.Session) {
	for {
		stream, err := session.AcceptStreamWithContext(l.ctx)
		if err != nil {
			return
		}
		select {
		case <-l.ctx.Done():
			stream.Close()
			return
		case <-session.CloseChan():
			stream.Close()
			return
		case l.streams <- stream:
		}
	}
}

func (c *connector) serve(parent context.Context) error {
	ctx, stop := context.WithCancel(parent)
	defer stop()
	listener := &tunnelListener{ctx: ctx, stop: stop, streams: make(chan net.Conn), tls: c.tlsConfig()}
	proxy := newProxy(c)
	server := &http.Server{
		Handler: proxy, ReadHeaderTimeout: 30 * time.Second,
		ErrorLog:     slog.NewLogLogger(c.log.Handler(), slog.LevelWarn),
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){},
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()

	pool, err := newSessionPool(c, listener)
	if err != nil {
		server.Close()
		proxy.responses.close()
		<-serveErr
		return err
	}
	var workers sync.WaitGroup
	fail := make(chan error, 1)
	report := func(err error) {
		if err != nil {
			select {
			case fail <- err:
			default:
			}
		}
	}
	for range c.options.Sessions {
		workers.Go(func() { report(pool.maintain(ctx)) })
	}
	workers.Go(func() { report(c.checkRenewal(ctx)) })

	select {
	case <-parent.Done():
	case err = <-fail:
	case err = <-serveErr:
		if errors.Is(err, http.ErrServerClosed) || (errors.Is(err, net.ErrClosed) && ctx.Err() != nil) {
			err = nil
		}
		serveErr = nil
	}
	stop()
	server.Close()
	proxy.responses.close()
	workers.Wait()
	if serveErr != nil {
		<-serveErr
	}
	return err
}

func (c *connector) checkRenewal(ctx context.Context) error {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := c.renewIdentity(ctx, nil); err != nil {
				if ExitCode(err) == 1 {
					return err
				}
				c.log.Warn("证书续期失败", "error", err)
			}
		}
	}
}
