package relay

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strings"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
)

const (
	clientHelloLimit   = 16 << 10
	clientHelloTimeout = 5 * time.Second
	peerDialTimeout    = 3 * time.Second
)

var errPeekOnly = errors.New("relay only inspects the ClientHello")

type helloRecorder struct {
	net.Conn
	bytes.Buffer
}

func (recorder *helloRecorder) Read(p []byte) (int, error) {
	remaining := clientHelloLimit - recorder.Len()
	if remaining == 0 {
		return 0, errPeekOnly
	}
	n, err := recorder.Conn.Read(p[:min(len(p), remaining)])
	_, _ = recorder.Buffer.Write(p[:n])
	return n, err
}

func (*helloRecorder) Write([]byte) (int, error) { return 0, errPeekOnly }

func peekClientHello(conn net.Conn) (string, []byte) {
	if conn.SetReadDeadline(time.Now().Add(clientHelloTimeout)) != nil {
		return "", nil
	}
	recorder := &helloRecorder{Conn: conn}
	var serverName string
	peek := tls.Server(recorder, &tls.Config{
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			serverName = hello.ServerName
			return nil, errPeekOnly
		},
	})
	_ = peek.Handshake()
	_ = conn.SetReadDeadline(time.Time{})
	return serverName, recorder.Bytes()
}

func (s *Server) serveData(listener net.Listener, peerOnly bool) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				s.log.Error("TCP listener stopped", "peer", peerOnly)
			}
			return
		}
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			_ = conn.Close()
			continue
		}
		s.connections[conn] = struct{}{}
		s.workers.Go(func() {
			defer func() {
				_ = conn.Close()
				s.mu.Lock()
				delete(s.connections, conn)
				s.mu.Unlock()
			}()
			s.route(conn, peerOnly)
		})
		s.mu.Unlock()
	}
}

func (s *Server) route(conn net.Conn, peerOnly bool) {
	name, hello := peekClientHello(conn)
	id, found := strings.CutSuffix(name, "."+s.domain)
	if !found || !proto.ConnectIDPattern.MatchString(id) {
		return
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	if s.active == 0 {
		s.idle = make(chan struct{})
	}
	s.active++
	draining := s.draining
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		if s.active == 0 {
			close(s.idle)
		}
		s.mu.Unlock()
	}()

	target := s.target(id, peerOnly, draining)
	if target == nil {
		return
	}
	_ = target.SetWriteDeadline(time.Now().Add(clientHelloTimeout))
	if _, err := target.Write(hello); err == nil {
		_ = target.SetWriteDeadline(time.Time{})
		pipe(conn, target)
	} else {
		_ = target.Close()
	}
}

func (s *Server) target(id string, peerOnly, draining bool) net.Conn {
	if peerOnly {
		return s.openLocal(id)
	}
	if !draining {
		if stream := s.openLocal(id); stream != nil {
			return stream
		}
	}

	ctx, cancel := context.WithTimeout(s.ctx, peerDialTimeout)
	defer cancel()
	replicas, err := s.liveReplicas(ctx, id)
	if err != nil {
		return nil
	}
	delete(replicas, s.peerAddr)
	if draining && len(replicas) == 0 {
		return s.openLocal(id)
	}
	dialer := net.Dialer{Timeout: time.Second}
	for peer := range replicas {
		conn, err := dialer.DialContext(ctx, "tcp", peer)
		if err == nil {
			return conn
		}
	}
	return nil
}

func (s *Server) openLocal(id string) net.Conn {
	s.mu.Lock()
	group := s.tunnels[id]
	if s.stopped || group == nil {
		s.mu.Unlock()
		return nil
	}
	start := group.next % len(group.sessions)
	sessions := append([]*connectorSession(nil), group.sessions[start:]...)
	sessions = append(sessions, group.sessions[:start]...)
	group.next = (start + 1) % len(sessions)
	s.mu.Unlock()

	for _, session := range sessions {
		stream, err := session.OpenStream()
		if err == nil {
			return stream
		}
	}
	return nil
}

func pipe(caller, target net.Conn) {
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(target, caller)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(caller, target)
		done <- struct{}{}
	}()
	<-done
	_ = caller.Close()
	_ = target.SetDeadline(time.Now())
	_ = target.Close()
	<-done
}
