package relay

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

const (
	testID        = "c7k2m9x4q1ta"
	testDomain    = "tunnel.test"
	testSNI       = testID + "." + testDomain
	testInstance  = "0123456789abcdef0123456789abcdef"
	otherInstance = "00000000000000000000000000000000"
	testToken     = "test-service-token"
)

type testIdentity struct {
	caPEM string
	roots *x509.CertPool
	leaf  tls.Certificate
	key   *ecdsa.PrivateKey
}

func makeIdentity(t *testing.T) testIdentity {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tenant := &url.URL{Scheme: "urn", Opaque: "inferlink:tenant:test-tenant"}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), DNSNames: []string{testSNI}, URIs: []*url.URL{tenant},
		KeyUsage: x509.KeyUsageDigitalSignature, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, issuer, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(issuer)
	return testIdentity{
		caPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})),
		roots: roots, leaf: tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey},
		key: leafKey,
	}
}

func startRelay(t *testing.T, redis *miniredis.Miniredis, identity testIdentity, admin string) *Server {
	t.Helper()
	if admin == "" {
		admin = "http://127.0.0.1:1"
	}
	addr := "127.0.0.1:0"
	s, err := Start(Config{
		ListenPublic: addr, ListenData: addr, ListenPeer: addr, ListenInternal: addr, PeerAddr: addr,
		RedisURL: "redis://" + redis.Addr(), Domain: testDomain,
		CACert: strings.ReplaceAll(identity.caPEM, "\n", "\\n"), ServiceToken: testToken, AdminURL: admin,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func connectHeaders(t *testing.T, identity testIdentity, instance string, timestamp int64) http.Header {
	t.Helper()
	signature, err := proto.SignECDSA(identity.key, proto.ConnectMessage(testID, instance, timestamp))
	if err != nil {
		t.Fatal(err)
	}
	headers := make(http.Header)
	headers.Set(proto.HeaderConnectCert, base64.StdEncoding.EncodeToString(identity.leaf.Certificate[0]))
	headers.Set(proto.HeaderConnectInstance, instance)
	headers.Set(proto.HeaderConnectTimestamp, strconv.FormatInt(timestamp, 10))
	headers.Set(proto.HeaderConnectSignature, base64.StdEncoding.EncodeToString(signature))
	return headers
}

func dialConnector(s *Server, headers http.Header) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return websocket.Dial(ctx, "ws://"+s.Addresses().Public+proto.PathConnect, &websocket.DialOptions{
		HTTPHeader: headers, Subprotocols: []string{proto.WebSocketSubprotocol},
	})
}

type testConnector struct {
	socket *websocket.Conn
	*yamux.Session
}

func (c *testConnector) close() {
	_ = c.socket.CloseNow()
	_ = c.Close()
}

func attach(t *testing.T, s *Server, identity testIdentity) *testConnector {
	t.Helper()
	headers := connectHeaders(t, identity, testInstance, time.Now().Unix())
	socket, response, err := dialConnector(s, headers)
	if err != nil {
		t.Fatalf("connect failed: %v (%v)", err, response)
	}
	if socket.Subprotocol() != proto.WebSocketSubprotocol {
		_ = socket.CloseNow()
		t.Fatalf("unexpected WebSocket subprotocol %q", socket.Subprotocol())
	}
	session, err := yamux.Server(websocket.NetConn(context.Background(), socket, websocket.MessageBinary), yamuxConfig())
	if err != nil {
		_ = socket.CloseNow()
		t.Fatal(err)
	}
	connector := &testConnector{socket: socket, Session: session}
	t.Cleanup(connector.close)
	return connector
}

func expectError(t *testing.T, response *http.Response, status int, code string) {
	t.Helper()
	if response == nil {
		t.Fatal("missing HTTP response")
	}
	defer response.Body.Close()
	var envelope proto.ErrorBody
	if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status || envelope.Error.Code != code || response.Header.Get(proto.HeaderError) != code {
		t.Fatalf("got %d and %+v, want %d %s", response.StatusCode, envelope, status, code)
	}
}

func rejected(t *testing.T, s *Server, headers http.Header, status int, code string) {
	t.Helper()
	socket, response, err := dialConnector(s, headers)
	if err == nil {
		_ = socket.CloseNow()
		t.Fatal("unexpected WebSocket upgrade")
	}
	expectError(t, response, status, code)
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	timeout := time.Now().Add(2 * time.Second)
	for !condition() {
		if time.Now().After(timeout) {
			t.Fatal("condition was not reached within 2s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestConnectAuthentication(t *testing.T) {
	redis := miniredis.RunT(t)
	identity := makeIdentity(t)
	s := startRelay(t, redis, identity, "")
	t.Run("wrong CA", func(t *testing.T) {
		rejected(t, s, connectHeaders(t, makeIdentity(t), testInstance, time.Now().Unix()), 401, proto.ErrCertInvalid)
	})
	t.Run("bad signature", func(t *testing.T) {
		headers := connectHeaders(t, identity, testInstance, time.Now().Unix())
		headers.Set(proto.HeaderConnectSignature, "AA==")
		rejected(t, s, headers, 401, proto.ErrSignatureInvalid)
	})
	t.Run("clock skew", func(t *testing.T) {
		rejected(t, s, connectHeaders(t, identity, testInstance, time.Now().Add(-10*time.Minute).Unix()), 401, proto.ErrClockSkew)
	})
	t.Run("revoked", func(t *testing.T) {
		if err := redis.Set(revokedKey(testID), "1"); err != nil {
			t.Fatal(err)
		}
		rejected(t, s, connectHeaders(t, identity, testInstance, time.Now().Unix()), 401, proto.ErrRevoked)
		redis.Del(revokedKey(testID))
	})
	t.Run("live conflict and stale fields", func(t *testing.T) {
		peer := "127.0.0.1:9999"
		now := time.Now().Unix()
		redis.HSet(connKey(testID), peer, fmt.Sprintf("%s|%d|%d", otherInstance, now, now))
		rejected(t, s, connectHeaders(t, identity, testInstance, now), 409, proto.ErrConflict)
		old := now - 31
		redis.HSet(connKey(testID), peer, fmt.Sprintf("%s|%d|%d", otherInstance, old, old))
		attach(t, s, identity)
		attach(t, s, identity)
		waitFor(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			group := s.tunnels[testID]
			return group != nil && len(group.sessions) == 2
		})
		if ttl := redis.TTL(connKey(testID)); ttl != time.Minute {
			t.Fatalf("registry TTL: %s", ttl)
		}
		peer = s.Addresses().Peer
		field := strings.Split(redis.HGet(connKey(testID), peer), "|")
		if len(field) != 3 || field[0] != testInstance {
			t.Fatalf("unexpected registry field %q", field)
		}
		redis.HSet(connKey(testID), peer, testInstance+"|"+field[1]+"|"+strconv.FormatInt(now-10, 10))
		redis.FastForward(10 * time.Second)
		s.refreshRegistry()
		refreshed := strings.Split(redis.HGet(connKey(testID), peer), "|")
		if len(refreshed) != 3 || refreshed[0] != field[0] || refreshed[1] != field[1] || redis.TTL(connKey(testID)) != time.Minute {
			t.Fatalf("refresh produced %q and TTL %s", refreshed, redis.TTL(connKey(testID)))
		}
		seen, err := strconv.ParseInt(refreshed[2], 10, 64)
		if err != nil || seen < now {
			t.Fatalf("refresh did not advance lastSeen: %q", refreshed)
		}
	})
}

func TestDifferentInstancesRaceAcrossReplicas(t *testing.T) {
	redis := miniredis.RunT(t)
	identity := makeIdentity(t)
	a := startRelay(t, redis, identity, "")
	b := startRelay(t, redis, identity, "")
	type result struct {
		socket   *websocket.Conn
		response *http.Response
		err      error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for relay, instance := range map[*Server]string{a: testInstance, b: otherInstance} {
		headers := connectHeaders(t, identity, instance, time.Now().Unix())
		go func() {
			<-start
			socket, response, err := dialConnector(relay, headers)
			results <- result{socket, response, err}
		}()
	}
	close(start)
	successes := 0
	for range 2 {
		got := <-results
		if got.err == nil {
			t.Cleanup(func() { _ = got.socket.CloseNow() })
			successes++
		} else {
			expectError(t, got.response, 409, proto.ErrConflict)
		}
	}
	if successes != 1 {
		t.Fatalf("accepted %d different instances, want 1", successes)
	}
}

func serveOne(c *testConnector, identity testIdentity, handler http.HandlerFunc) <-chan error {
	result := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		stream, err := c.AcceptStreamWithContext(ctx)
		if err != nil {
			result <- err
			return
		}
		defer stream.Close()
		_ = stream.SetDeadline(time.Now().Add(5 * time.Second))
		conn := tls.Server(stream, &tls.Config{
			Certificates: []tls.Certificate{identity.leaf}, MinVersion: tls.VersionTLS13,
			NextProtos: []string{"http/1.1"},
		})
		defer conn.Close()
		request, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			result <- err
			return
		}
		defer request.Body.Close()
		recorder := httptest.NewRecorder()
		handler(recorder, request)
		response := recorder.Result()
		defer response.Body.Close()
		result <- response.Write(conn)
	}()
	return result
}

func tlsDial(addr, name string, identity testIdentity) (*tls.Conn, error) {
	return tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", addr, &tls.Config{
		ServerName: name, RootCAs: identity.roots, MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"},
	})
}

func requestTunnel(addr string, identity testIdentity) (string, error) {
	conn, err := tlsDial(addr, testSNI, identity)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	req, err := http.NewRequest(http.MethodGet, "https://"+testSNI+"/inference", nil)
	if err != nil {
		return "", err
	}
	if err := req.Write(conn); err != nil {
		return "", err
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected inference status %d", response.StatusCode)
	}
	return string(body), err
}

func expectTunnel(t *testing.T, addr string, identity testIdentity, connector *testConnector, reply string) {
	t.Helper()
	served := serveOne(connector, identity, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inference" {
			http.Error(w, "bad path", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, reply)
	})
	if got, err := requestTunnel(addr, identity); err != nil || got != reply {
		t.Fatalf("inference result %q, error %v", got, err)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}
}

func expectTLSClosed(t *testing.T, addr, name string, identity testIdentity) {
	t.Helper()
	conn, err := tlsDial(addr, name, identity)
	if err == nil {
		_ = conn.Close()
		t.Fatal("unexpected TLS handshake")
	}
	var networkErr net.Error
	if errors.As(err, &networkErr) && networkErr.Timeout() {
		t.Fatalf("expected a closed connection, got timeout: %v", err)
	}
	var alert tls.AlertError
	if errors.As(err, &alert) {
		t.Fatalf("expected opaque connection close, got TLS alert: %v", err)
	}
}

func TestLocalAndPeerDataPath(t *testing.T) {
	redis := miniredis.RunT(t)
	identity := makeIdentity(t)
	a := startRelay(t, redis, identity, "")
	b := startRelay(t, redis, identity, "")
	connector := attach(t, a, identity)
	expectTunnel(t, a.Addresses().Data, identity, connector, "local inference")
	expectTLSClosed(t, a.Addresses().Data, "000000000000."+testDomain, identity)
	expectTLSClosed(t, a.Addresses().Data, testID+".example.test", identity)
	expectTunnel(t, b.Addresses().Data, identity, connector, "peer inference")
	expectTLSClosed(t, b.Addresses().Peer, testSNI, identity)
	second := attach(t, a, identity)
	expectTunnel(t, a.Addresses().Data, identity, connector, "first local session")
	expectTunnel(t, a.Addresses().Data, identity, second, "second local session")
	expectTunnel(t, a.Addresses().Data, identity, connector, "first local session again")
}

func internalRequest(t *testing.T, s *Server, method, path, token, body string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, "http://"+s.Addresses().Internal+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 2 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func statusFor(t *testing.T, s *Server) proto.TunnelStatus {
	t.Helper()
	response := internalRequest(t, s, http.MethodGet, proto.PathInternalStatus+"?id="+testID, testToken, "")
	defer response.Body.Close()
	var status proto.StatusResponse
	if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	state, found := status.Tunnels[testID]
	if response.StatusCode != 200 || !found {
		t.Fatalf("unexpected status response: %d, %+v", response.StatusCode, status)
	}
	return state
}

func TestStatusAndRevocation(t *testing.T) {
	redis := miniredis.RunT(t)
	identity := makeIdentity(t)
	a := startRelay(t, redis, identity, "")
	b := startRelay(t, redis, identity, "")
	connector := attach(t, a, identity)
	second := attach(t, a, identity)
	status := statusFor(t, b)
	if !status.Online || status.Sessions != 1 {
		t.Fatalf("expected one online replica, got %+v", status)
	}
	if _, err := time.Parse(time.RFC3339, status.ConnectedAt); err != nil {
		t.Fatal(err)
	}
	expectError(t, internalRequest(t, b, http.MethodGet, proto.PathInternalStatus, "bad", ""), 401, proto.ErrUnauthorized)
	expectError(t, internalRequest(t, b, http.MethodPost, proto.PathInternalRevoke, "bad", ""), 401, proto.ErrUnauthorized)
	connector.close()
	second.close()
	waitFor(t, func() bool { return !statusFor(t, b).Online })
	if redis.Exists(connKey(testID)) {
		t.Fatal("registry field remains after last session disconnected")
	}
	connector = attach(t, a, identity)
	otherReplica := attach(t, b, identity)
	if status := statusFor(t, a); status.Sessions != 2 {
		t.Fatalf("expected two online replicas, got %+v", status)
	}
	response := internalRequest(t, b, http.MethodPost, proto.PathInternalRevoke, testToken,
		fmt.Sprintf(`{"connectId":%q,"ttlSeconds":2592000}`, testID))
	_ = response.Body.Close()
	if response.StatusCode != 204 || redis.TTL(revokedKey(testID)) != 30*24*time.Hour {
		t.Fatalf("revoke response %d, TTL %s", response.StatusCode, redis.TTL(revokedKey(testID)))
	}
	deadline := time.After(2 * time.Second)
	for _, c := range []*testConnector{connector, otherReplica} {
		select {
		case <-c.CloseChan():
		case <-deadline:
			t.Fatal("revocation did not close both sessions within 2s")
		}
	}
	rejected(t, a, connectHeaders(t, identity, testInstance, time.Now().Unix()), 401, proto.ErrRevoked)
	waitFor(t, func() bool { return !statusFor(t, b).Online })
}

func TestDrain(t *testing.T) {
	redis := miniredis.RunT(t)
	identity := makeIdentity(t)
	a := startRelay(t, redis, identity, "")
	b := startRelay(t, redis, identity, "")
	connector := attach(t, a, identity)
	remote := attach(t, b, identity)
	handlerStarted := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	served := serveOne(connector, identity, func(w http.ResponseWriter, _ *http.Request) {
		close(handlerStarted)
		<-release
		_, _ = io.WriteString(w, "finished")
	})
	clientDone := make(chan error, 1)
	go func() {
		body, err := requestTunnel(a.Addresses().Data, identity)
		if err == nil && body != "finished" {
			err = fmt.Errorf("unexpected body %q", body)
		}
		clientDone <- err
	}()
	select {
	case <-handlerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight inference did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	drained := make(chan error, 1)
	go func() { drained <- a.Drain(ctx) }()
	waitFor(t, func() bool {
		return redis.HGet(connKey(testID), a.Addresses().Peer) == ""
	})
	if redis.HGet(connKey(testID), b.Addresses().Peer) == "" {
		t.Fatal("drain removed the other replica's registry field")
	}
	waitFor(t, func() bool {
		stream, err := connector.OpenStream()
		if err == nil {
			_ = stream.Close()
		}
		return errors.Is(err, yamux.ErrRemoteGoAway)
	})
	public, err := net.DialTimeout("tcp", a.Addresses().Public, time.Second)
	if err == nil {
		_ = public.Close()
		t.Fatal("draining relay still accepts public connections")
	}
	expectTunnel(t, a.Addresses().Data, identity, remote, "routed to non-draining replica")
	remote.close()
	waitFor(t, func() bool { return !redis.Exists(connKey(testID)) })
	expectTunnel(t, a.Addresses().Data, identity, connector, "draining local fallback")
	select {
	case err := <-drained:
		t.Fatalf("drain returned before stream completed: %v", err)
	default:
	}
	unblock()
	if err := <-clientDone; err != nil {
		t.Fatal(err)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if err := <-drained; err != nil {
		t.Fatal(err)
	}
}

func TestPairAndRenewForwarding(t *testing.T) {
	redis := miniredis.RunT(t)
	identity := makeIdentity(t)
	sent := " { \"opaque\" : \"request\" }\n"
	reply := []byte{0, '\n', 255, 123}
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != sent || r.Method != http.MethodPost ||
			r.Header.Get("Authorization") != "Bearer "+testToken || r.Header.Get("Content-Type") != "application/json" {
			t.Error("Admin received incorrect method, body or authorization headers")
		}
		switch r.URL.Path {
		case proto.AdminPathPair:
			w.WriteHeader(http.StatusUnprocessableEntity)
		case proto.AdminPathRenew:
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected Admin path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = w.Write(reply)
	}))
	defer admin.Close()
	s := startRelay(t, redis, identity, admin.URL)
	post := func(path, body string) *http.Response {
		t.Helper()
		client := &http.Client{Timeout: 2 * time.Second}
		response, err := client.Post("http://"+s.Addresses().Public+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	for path, status := range map[string]int{proto.PathPair: 422, proto.PathRenew: 201} {
		response := post(path, sent)
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || string(body) != string(reply) || response.StatusCode != status {
			t.Fatalf("forward %s returned %d and %q (%v)", path, response.StatusCode, body, err)
		}
	}
	expectError(t, post(proto.PathPair, strings.Repeat("x", maxBody+1)), 400, proto.ErrBadRequest)
	admin.Close()
	expectError(t, post(proto.PathPair, sent), 502, proto.ErrUnavailable)
}
