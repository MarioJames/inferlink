package connector

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

type relaySession struct {
	instance string
	session  *yamux.Session
}

func acceptRelaySession(w http.ResponseWriter, r *http.Request, roots *x509.CertPool) (relaySession, error) {
	_, err := validateConnect(r, roots)
	if err != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "")
		return relaySession{}, err
	}
	instance := r.Header.Get(proto.HeaderConnectInstance)
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{proto.WebSocketSubprotocol}})
	if err != nil {
		return relaySession{}, err
	}
	if ws.Subprotocol() != proto.WebSocketSubprotocol {
		ws.CloseNow()
		return relaySession{}, errors.New("missing WebSocket subprotocol")
	}
	conn := websocket.NetConn(r.Context(), ws, websocket.MessageBinary)
	mux, err := yamux.Client(conn, yamuxConfig())
	if err != nil {
		ws.CloseNow()
		return relaySession{}, err
	}
	return relaySession{instance: instance, session: mux}, nil
}

func validateConnect(r *http.Request, roots *x509.CertPool) (*x509.Certificate, error) {
	der, err := base64.StdEncoding.DecodeString(r.Header.Get(proto.HeaderConnectCert))
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	id, err := proto.VerifyTunnelCert(leaf, roots, testDomain, time.Now())
	if err != nil {
		return nil, err
	}
	instance := r.Header.Get(proto.HeaderConnectInstance)
	timestamp, err := strconv.ParseInt(r.Header.Get(proto.HeaderConnectTimestamp), 10, 64)
	if err != nil || id.ConnectID != testCID || id.TenantID != testTenant || !proto.ValidInstance(instance) ||
		time.Since(time.Unix(timestamp, 0)).Abs() > proto.MaxClockSkew {
		return nil, errors.New("invalid tunnel identity, timestamp or instance")
	}
	sig, err := base64.StdEncoding.DecodeString(r.Header.Get(proto.HeaderConnectSignature))
	if err != nil {
		return nil, err
	}
	if err := proto.VerifyECDSA(leaf, proto.ConnectMessage(id.ConnectID, instance, timestamp), sig); err != nil {
		return nil, err
	}
	return leaf, nil
}

func nextSession(t *testing.T, sessions <-chan relaySession) relaySession {
	t.Helper()
	select {
	case s := <-sessions:
		return s
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for connector session")
		return relaySession{}
	}
}

func streamRequest(t *testing.T, s relaySession, roots *x509.CertPool, ticket string) *http.Response {
	t.Helper()
	stream, err := s.session.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	conn := tls.Client(stream, &tls.Config{RootCAs: roots, ServerName: testCID + "." + testDomain,
		MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}})
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := conn.HandshakeContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if conn.ConnectionState().NegotiatedProtocol != "http/1.1" {
		t.Fatal("expected HTTP/1.1 ALPN")
	}
	req, err := http.NewRequest("POST", "https://"+testCID+"."+testDomain+"/v1/chat/completions", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(proto.HeaderTicket, ticket)
	req.Close = true
	if err := req.Write(conn); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestSessionsTLSProxyAndGoAwayDrain(t *testing.T) {
	ca := createCA(t)
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	var pairCalls atomic.Int32
	sessions := make(chan relaySession, 8)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	mux := http.NewServeMux()
	mux.HandleFunc(proto.PathPair, pairingRelay(t, ca, &pairCalls, proto.CertLifetime))
	mux.HandleFunc(proto.PathConnect, func(w http.ResponseWriter, r *http.Request) {
		s, err := acceptRelaySession(w, r, roots)
		if err != nil {
			t.Error(err)
			return
		}
		defer s.session.Close()
		sessions <- s
		select {
		case <-s.session.CloseChan():
		case <-ctx.Done():
		}
	})
	relay := httptest.NewServer(mux)
	defer relay.Close()

	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"model"}]}`)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "hello" || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected upstream request %s %q %v", r.URL.Path, body, err)
		}
		fmt.Fprint(w, "head")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			fmt.Fprint(w, "tail")
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()

	options := Defaults()
	options.StateDir, options.Token, options.Server, options.Upstream = t.TempDir(), tokenFor(testCID), relay.URL, upstream.URL
	done := make(chan error, 1)
	var output strings.Builder
	go func() { done <- Run(ctx, options, true, &output, silentLog()) }()
	finished := false
	defer func() {
		stop()
		if !finished {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("connector did not stop")
			}
		}
	}()

	first, second := nextSession(t, sessions), nextSession(t, sessions)
	if first.instance != second.instance {
		t.Fatal("sessions use different connector instances")
	}
	ticket := ticketFor(t, ca.ticket, testTenant, "request-1")
	resp := streamRequest(t, first, roots, ticket)
	defer resp.Body.Close()
	prefix := make([]byte, 4)
	if _, err := io.ReadFull(resp.Body, prefix); err != nil || string(prefix) != "head" || resp.StatusCode != 200 {
		t.Fatalf("first response HTTP %d %q, error %v", resp.StatusCode, prefix, err)
	}
	if err := first.session.GoAway(); err != nil {
		t.Fatal(err)
	}
	replacement := nextSession(t, sessions)
	if replacement.instance != first.instance || second.session.IsClosed() || first.session.IsClosed() {
		t.Fatal("replacement changed instance or an existing stream was cut")
	}
	close(release)
	released = true
	if tail, err := io.ReadAll(resp.Body); err != nil || string(tail) != "tail" {
		t.Fatalf("draining response body = %q, error %v", tail, err)
	}
	stop()
	select {
	case err := <-done:
		finished = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("connector did not stop")
	}
	if !strings.Contains(output.String(), "已连接  2 条会话") || !strings.Contains(output.String(), "GET /v1/models 200（1 个模型）") {
		t.Fatalf("unexpected startup output %q", output.String())
	}
}

func TestStartupAndRejectedCertificateRenewal(t *testing.T) {
	for _, startup := range []bool{true, false} {
		t.Run(fmt.Sprintf("startup=%v", startup), func(t *testing.T) {
			ca := createCA(t)
			roots := x509.NewCertPool()
			roots.AddCert(ca.cert)
			var pairs, renews, connects atomic.Int32
			lifetime := proto.CertLifetime
			if startup {
				lifetime = 24 * time.Hour
			}
			mux := http.NewServeMux()
			mux.HandleFunc(proto.PathPair, pairingRelay(t, ca, &pairs, lifetime))
			mux.HandleFunc(proto.PathRenew, func(w http.ResponseWriter, r *http.Request) {
				renews.Add(1)
				result, err := verifyRenewal(r, ca, roots)
				if err != nil {
					t.Error(err)
					w.WriteHeader(401)
					return
				}
				_ = json.NewEncoder(w).Encode(result)
			})
			mux.HandleFunc(proto.PathConnect, func(w http.ResponseWriter, r *http.Request) {
				number := connects.Add(1)
				leaf, err := validateConnect(r, roots)
				if err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				if !startup && number == 1 {
					proto.WriteError(w, 401, proto.ErrCertInvalid, "")
					return
				}
				if renews.Load() != 1 || time.Until(leaf.NotAfter) < 20*24*time.Hour {
					t.Error("did not connect with renewed certificate")
				}
				proto.WriteError(w, 401, proto.ErrRevoked, "")
			})
			relay := httptest.NewServer(mux)
			defer relay.Close()
			options := Defaults()
			options.Sessions = 1
			options.StateDir, options.Token, options.Server, options.Upstream = t.TempDir(), tokenFor(testCID), relay.URL, relay.URL
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			err := Run(ctx, options, true, io.Discard, silentLog())
			if err == nil || !strings.Contains(err.Error(), proto.ErrRevoked) || ExitCode(err) != 1 {
				t.Fatalf("run error = %v", err)
			}
			if renews.Load() != 1 {
				t.Fatalf("renew calls = %d", renews.Load())
			}
			state, err := readState(options.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			key, err := readKey(options.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			id, err := makeIdentity(state, key)
			if err != nil {
				t.Fatal(err)
			}
			if time.Until(id.cert.Leaf.NotAfter) < 20*24*time.Hour {
				t.Fatal("renewed certificate was not persisted")
			}
		})
	}
}

func verifyRenewal(r *http.Request, ca *testCA, roots *x509.CertPool) (proto.IssueResponse, error) {
	var req proto.RenewRequest
	var empty proto.IssueResponse
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return empty, err
	}
	der, err := base64.StdEncoding.DecodeString(req.Certificate)
	if err != nil {
		return empty, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return empty, err
	}
	if _, err := proto.VerifyTunnelCert(leaf, roots, testDomain, time.Now()); err != nil {
		return empty, err
	}
	csrDer, err := base64.StdEncoding.DecodeString(req.CSR)
	if err != nil {
		return empty, err
	}
	csr, err := x509.ParseCertificateRequest(csrDer)
	if err != nil {
		return empty, err
	}
	pub, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(csr.PublicKey) || csr.CheckSignature() != nil ||
		time.Since(time.Unix(req.Timestamp, 0)).Abs() > proto.MaxClockSkew {
		return empty, errors.New("invalid renewal CSR key, signature or timestamp")
	}
	sig, err := base64.StdEncoding.DecodeString(req.Signature)
	if err != nil {
		return empty, err
	}
	if err := proto.VerifyECDSA(leaf, proto.RenewMessage(testCID, req.Timestamp, csrDer), sig); err != nil {
		return empty, err
	}
	return makeIssue(ca, csr, proto.CertLifetime)
}
