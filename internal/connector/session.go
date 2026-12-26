package connector

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/MarioJames/inferlink/internal/i18n"
	"github.com/MarioJames/inferlink/internal/proto"
	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

type sessionPool struct {
	connector *connector
	listener  *tunnelListener
	instance  string
	mu        sync.Mutex
	ready     int
}

func newSessionPool(c *connector, listener *tunnelListener) (*sessionPool, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, retryable(err)
	}
	return &sessionPool{connector: c, listener: listener, instance: hex.EncodeToString(random[:])}, nil
}

func (p *sessionPool) count(delta int) {
	p.mu.Lock()
	p.ready += delta
	ready := p.ready
	if ready == p.connector.options.Sessions {
		fmt.Fprint(p.connector.out, i18n.T("conn.connected_sessions", ready))
	}
	p.mu.Unlock()
	p.connector.setSessionsReady(ready)
}

func yamuxConfig() *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.KeepAliveInterval = 15 * time.Second
	cfg.ConnectionWriteTimeout = 30 * time.Second
	cfg.MaxStreamWindowSize = 1 << 20
	cfg.AcceptBacklog = 256
	cfg.LogOutput = io.Discard
	return cfg
}

func (p *sessionPool) maintain(parent context.Context) error {
	ctx, stop := context.WithCancel(parent)
	var tasks sync.WaitGroup
	defer func() {
		stop()
		tasks.Wait()
	}()
	c := p.connector
	backoff := time.Second
	waitedForRenewal := false
	for ctx.Err() == nil {
		id := c.current.Load()
		session, away, err := p.dial(ctx, id)
		if err == nil {
			waitedForRenewal = false
			backoff = time.Second
			p.count(1)
			tasks.Go(func() { p.listener.acceptStreams(session) })
			select {
			case <-ctx.Done():
				p.count(-1)
				session.Close()
				return nil
			case <-away:
				p.count(-1)
				tasks.Go(func() { drainSession(ctx, session) })
				continue
			case <-session.CloseChan():
				p.count(-1)
			}
		} else {
			if ctx.Err() != nil {
				return nil
			}
			var rejected *relayError
			if errors.As(err, &rejected) {
				c.setLastError(rejected.code)
				if rejected.status == http.StatusUnauthorized {
					switch rejected.code {
					case proto.ErrRevoked:
						return i18n.Errorf("conn.revoked", rejected.code)
					case proto.ErrCertInvalid:
						if waitedForRenewal {
							return i18n.Errorf("conn.cert_still_rejected", rejected.code)
						}
						if err := c.renewIdentity(ctx, id); err != nil {
							return i18n.Errorf("conn.cert_renew_failed", err)
						}
						waitedForRenewal = true
						continue
					}
				}
			} else {
				c.setLastError("CONNECT_FAILED")
			}
			c.log.Warn(i18n.T("conn.session_failed"), "error", err)
		}
		delay := time.Duration(float64(backoff) * (0.8 + mathrand.Float64()*0.4))
		var rejected *relayError
		if errors.As(err, &rejected) && rejected.status == http.StatusConflict {
			delay = max(delay, 10*time.Second)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		backoff = min(2*backoff, 30*time.Second)
	}
	return nil
}

func (p *sessionPool) dial(ctx context.Context, id *identity) (*yamux.Session, <-chan struct{}, error) {
	now := time.Now().Unix()
	signature, err := proto.SignECDSA(id.key, proto.ConnectMessage(id.state.ConnectID, p.instance, now))
	if err != nil {
		return nil, nil, err
	}
	headers := make(http.Header)
	headers.Set(proto.HeaderConnectCert, base64.StdEncoding.EncodeToString(id.cert.Leaf.Raw))
	headers.Set(proto.HeaderConnectInstance, p.instance)
	headers.Set(proto.HeaderConnectTimestamp, strconv.FormatInt(now, 10))
	headers.Set(proto.HeaderConnectSignature, base64.StdEncoding.EncodeToString(signature))

	endpoint := appendPath(p.connector.server, proto.PathConnect, proto.PathConnect)
	ws, resp, err := websocket.Dial(ctx, endpoint.String(), &websocket.DialOptions{
		HTTPClient: p.connector.sessionClient, HTTPHeader: headers,
		Subprotocols: []string{proto.WebSocketSubprotocol},
	})
	if err != nil {
		if resp != nil && resp.Body != nil {
			defer resp.Body.Close()
			return nil, nil, readRelayError(resp)
		}
		return nil, nil, errors.New(i18n.T("conn.ws_failed"))
	}
	if ws.Subprotocol() != proto.WebSocketSubprotocol {
		ws.CloseNow()
		return nil, nil, errors.New(i18n.T("conn.ws_no_subprotocol"))
	}
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	ws.SetReadLimit(2 << 20)
	stream := &goAwayConn{Conn: conn, ws: ws, away: make(chan struct{})}
	session, err := yamux.Server(stream, yamuxConfig())
	if err != nil {
		stream.Close()
		return nil, nil, err
	}
	return session, stream.away, nil
}

// yamux v0.1.2 only exposes a received GoAway when attempting to open
// a stream. The connector never opens streams, so observe normal GoAway
// frames as yamux reads them, tracking frame boundaries across WS messages.
type goAwayConn struct {
	net.Conn
	ws           *websocket.Conn
	away         chan struct{}
	once         sync.Once
	payload      uint32
	header       [12]byte
	headerEnd    int
	headerOffset int
}

func (c *goAwayConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if c.headerOffset < c.headerEnd {
		n := copy(p, c.header[c.headerOffset:c.headerEnd])
		c.headerOffset += n
		return n, nil
	}
	if c.payload > 0 {
		n, err := c.Conn.Read(p[:min(uint64(len(p)), uint64(c.payload))])
		c.payload -= uint32(n)
		return n, err
	}
	header := c.header[:]
	n, err := io.ReadFull(c.Conn, header)
	if err == nil && header[0] == 0 {
		length := binary.BigEndian.Uint32(header[8:12])
		switch header[1] {
		case 0: // data frame
			c.payload = length
		case 3: // GoAway
			if length == 0 && binary.BigEndian.Uint32(header[4:8]) == 0 {
				c.once.Do(func() { close(c.away) })
			}
		}
	}
	if err != nil {
		// An incomplete frame cannot be used by yamux.
		return 0, err
	}
	c.headerEnd = n
	c.headerOffset = copy(p, header)
	return c.headerOffset, nil
}

func (c *goAwayConn) Close() error {
	// Closing the WebSocket first keeps session shutdown independent of a
	// peer that does not answer the WebSocket close handshake.
	c.ws.CloseNow()
	return c.Conn.Close()
}

func drainSession(ctx context.Context, session *yamux.Session) {
	defer session.Close()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for session.NumStreams() != 0 {
		select {
		case <-ctx.Done():
			return
		case <-session.CloseChan():
			return
		case <-ticker.C:
		}
	}
}
