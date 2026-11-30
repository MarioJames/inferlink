package relay

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
)

const resumeWindow = 60 * time.Second

func parseCallerNetworks(raw string) ([]netip.Prefix, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var networks []netip.Prefix
	for _, item := range strings.Split(raw, ",") {
		network, err := netip.ParsePrefix(strings.TrimSpace(item))
		if err != nil {
			return nil, fmt.Errorf("invalid caller CIDR: %w", err)
		}
		networks = append(networks, network)
	}
	return networks, nil
}

func (s *Server) callerAllowed(r *http.Request) bool {
	if len(s.callerNetworks) == 0 {
		return true
	}
	var address string
	switch s.trustedProxyHeader {
	case "X-Forwarded-For":
		values := r.Header.Values("X-Forwarded-For")
		if len(values) != 0 {
			value := values[len(values)-1]
			address = value[strings.LastIndexByte(value, ',')+1:]
		}
	case "X-Real-IP":
		if values := r.Header.Values("X-Real-IP"); len(values) == 1 {
			address = values[0]
		}
	default:
		address, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(address))
	if err != nil || ip.Zone() != "" {
		return false
	}
	for _, network := range s.callerNetworks {
		if network.Contains(ip) || network.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}

type tunnelCall struct {
	host   string
	ticket proto.Ticket
}

func (s *Server) handleData(w http.ResponseWriter, r *http.Request) {
	if !s.callerAllowed(r) {
		proto.WriteError(w, http.StatusForbidden, "CALLER_FORBIDDEN", "caller address is not allowed")
		return
	}
	host := r.Host
	if name, port, err := net.SplitHostPort(host); err == nil {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			notFound(w)
			return
		}
		host = name
	}
	host = strings.ToLower(host)
	id, found := strings.CutSuffix(host, "."+s.domain)
	if !found || !proto.ConnectIDPattern.MatchString(id) || r.URL.Path == proto.PathResume || r.URL.Path == proto.PathCancel {
		notFound(w)
		return
	}
	if !s.beginTransfer() {
		unavailable(w)
		return
	}
	defer s.endTransfer()

	ctx, cancel := context.WithTimeout(r.Context(), redisTimeout)
	owner, fingerprint, revoked, err := s.tunnelIdentity(ctx, id)
	cancel()
	if err != nil {
		unavailable(w)
		return
	}
	if owner == "" || revoked {
		notFound(w)
		return
	}
	if fingerprint == "" {
		tunnelOffline(w)
		return
	}

	// The downstream may start responding before the upload finishes.
	controller := http.NewResponseController(w)
	_ = controller.EnableFullDuplex()
	var entropy [16]byte
	_, _ = rand.Read(entropy[:])
	call := tunnelCall{host: host, ticket: proto.Ticket{
		TenantID: owner, ConnectID: id, RequestID: fmt.Sprintf("%x", entropy),
	}}
	canceled := false
	defer func() {
		if r.Context().Err() != nil || canceled {
			s.cancelCall(call)
		}
	}()
	path := &url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery, ForceQuery: r.URL.ForceQuery}
	request, err := s.tunnelRequest(r.Context(), call, r.Method, path, r.Body)
	if err != nil {
		proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "invalid request")
		return
	}
	request.ContentLength = r.ContentLength
	request.Header = proto.EndToEndHeaders(r.Header, true)
	if _, exists := request.Header["User-Agent"]; !exists {
		request.Header["User-Agent"] = nil
	}
	resp, err := s.sendTunnel(request, call)
	if err != nil {
		if r.Context().Err() == nil {
			tunnelOffline(w)
		}
		return
	}

	for name, values := range proto.EndToEndHeaders(resp.Header, false) {
		w.Header()[name] = values
	}
	w.Header().Del(proto.HeaderResumable)
	w.Header().Del(proto.HeaderResumed)
	w.WriteHeader(resp.StatusCode)
	if err := controller.Flush(); err != nil {
		resp.Body.Close()
		canceled = true
		return
	}
	if r.Method == http.MethodHead || resp.StatusCode == http.StatusNoContent ||
		resp.StatusCode == http.StatusResetContent || resp.StatusCode == http.StatusNotModified {
		resp.Body.Close()
		return
	}

	resumable := resp.Header.Get(proto.HeaderResumable) == "1"
	expected := resp.ContentLength
	var delivered int64
	var retryDeadline time.Time
	var retryIndex int
	buf := make([]byte, 32<<10)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			written, err := w.Write(buf[:n])
			delivered += int64(written)
			if err != nil || controller.Flush() != nil {
				resp.Body.Close()
				canceled = true
				return
			}
			retryDeadline, retryIndex = time.Time{}, 0
		}
		if readErr == nil {
			continue
		}
		resp.Body.Close()
		if readErr == io.EOF && (expected < 0 || delivered == expected) {
			return
		}
		if resumable {
			if retryDeadline.IsZero() {
				retryDeadline = time.Now().Add(resumeWindow)
			}
			resp = s.resumeCall(r.Context(), call, delivered, retryDeadline, &retryIndex)
			if resp != nil {
				continue
			}
		}
		canceled = true
		panic(http.ErrAbortHandler)
	}
}

func tunnelOffline(w http.ResponseWriter) {
	proto.WriteError(w, http.StatusServiceUnavailable, proto.ErrUnavailable, "connector is offline")
}

func (s *Server) tunnelRequest(ctx context.Context, call tunnelCall, method string, path *url.URL, body io.Reader) (*http.Request, error) {
	path.Scheme, path.Host = "https", call.host
	return http.NewRequestWithContext(ctx, method, path.String(), body)
}

func (s *Server) sendTunnel(request *http.Request, call tunnelCall) (*http.Response, error) {
	ticket := call.ticket
	now := time.Now()
	ticket.IssuedAt, ticket.ExpiresAt = now.Unix(), now.Add(proto.MaxTicketLifetime).Unix()
	signed, err := proto.SignTicket(ticket, s.issuer.ticketKey)
	if err != nil {
		return nil, err
	}
	request.Header.Set(proto.HeaderTicket, signed)
	return s.tunnelTransport.RoundTrip(request)
}

func (s *Server) dialTunnel(ctx context.Context, _, address string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	id, _ := strings.CutSuffix(host, "."+s.domain)
	ctx, cancel := context.WithTimeout(ctx, clientHelloTimeout)
	defer cancel()
	_, fingerprint, revoked, err := s.tunnelIdentity(ctx, id)
	if err != nil || revoked || fingerprint == "" {
		return nil, fmt.Errorf("connector unavailable")
	}
	raw := s.target(ctx, id)
	if raw == nil {
		return nil, fmt.Errorf("no connector session")
	}
	conn := tls.Client(raw, &tls.Config{
		RootCAs: s.roots, ServerName: host, MinVersion: tls.VersionTLS13,
		NextProtos: []string{"http/1.1"},
		VerifyConnection: func(state tls.ConnectionState) error {
			if proto.Fingerprint(state.PeerCertificates[0].RawSubjectPublicKeyInfo) != fingerprint {
				return fmt.Errorf("connector key is not registered")
			}
			return nil
		},
	})
	if err := conn.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	return conn, nil
}

func (s *Server) cancelCall(call tunnelCall) {
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	for {
		request, err := s.tunnelRequest(ctx, call, http.MethodPost, &url.URL{Path: proto.PathCancel}, nil)
		if err != nil {
			return
		}
		if response, err := s.sendTunnel(request, call); err == nil {
			response.Body.Close()
			return
		}
		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (body cancelOnClose) Close() error {
	defer body.cancel()
	return body.ReadCloser.Close()
}

func (s *Server) resumeCall(ctx context.Context, call tunnelCall, offset int64, deadline time.Time, index *int) *http.Response {
	backoff := [...]time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	for {
		delay := backoff[min(*index, len(backoff)-1)]
		(*index)++
		if ctx.Err() != nil || time.Until(deadline) <= delay {
			return nil
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		attempt, cancel := context.WithCancel(ctx)
		timer = time.AfterFunc(time.Until(deadline), cancel)
		request, err := s.tunnelRequest(attempt, call, http.MethodGet, &url.URL{Path: proto.PathResume}, nil)
		if err != nil {
			timer.Stop()
			cancel()
			return nil
		}
		request.Header.Set(proto.HeaderOffset, strconv.FormatInt(offset, 10))
		resp, err := s.sendTunnel(request, call)
		timer.Stop()
		if err == nil && resp.StatusCode == http.StatusOK && resp.Header.Get(proto.HeaderResumed) == "1" {
			resp.Body = cancelOnClose{resp.Body, cancel}
			return resp
		}
		cancel()
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusGone {
				return nil
			}
		}
	}
}
