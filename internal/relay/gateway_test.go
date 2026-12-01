package relay

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MarioJames/inferlink/internal/connector"
	"github.com/MarioJames/inferlink/internal/proto"
	"github.com/alicebob/miniredis/v2"
)

type createdTunnel struct {
	ConnectID string `json:"connectId"`
	BaseURL   string `json:"baseURL"`
	pairingResponse
}

var testHTTP = &http.Client{Timeout: 8 * time.Second}

func dataRequest(t *testing.T, s *Server, host, path string, headers http.Header) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+s.Addresses().Data+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host, req.Header = host, headers
	resp, err := testHTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func decodeResponse[T any](t *testing.T, resp *http.Response, status int) T {
	t.Helper()
	defer resp.Body.Close()
	var result T
	if resp.StatusCode != status {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("HTTP %d, want %d: %s", resp.StatusCode, status, body)
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func createTestTunnel(t *testing.T, s *Server, owner string) createdTunnel {
	t.Helper()
	return decodeResponse[createdTunnel](t, internalRequest(t, s, http.MethodPost, proto.PathTunnels, testToken,
		fmt.Sprintf(`{"owner":%q}`, owner)), 201)
}

func publicPost(t *testing.T, s *Server, path string, value any) *http.Response {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := testHTTP.Post("http://"+s.Addresses().Public+path, "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func testCSR(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	return key, csr
}

func pairInput(t *testing.T, token string, csr []byte) proto.PairRequest {
	t.Helper()
	parsed, err := proto.ParseToken(token)
	if err != nil {
		t.Fatal(err)
	}
	return proto.PairRequest{TenantID: parsed.TenantID, ConnectID: parsed.ConnectID,
		CSR: base64.StdEncoding.EncodeToString(csr), Proof: proto.PairingProof(parsed.Secret, csr)}
}

func TestPairingAndRenewal(t *testing.T) {
	redis := miniredis.RunT(t)
	identity := makeIdentity(t)
	s := startRelay(t, redis, identity)
	_, csr := testCSR(t)
	const owner = "opaque/归属?#%"
	tunnel := createTestTunnel(t, s, owner)
	id := tunnel.ConnectID
	path := proto.PathTunnels + "/" + id
	if tunnel.BaseURL != "https://"+id+"."+testDomain || tunnel.ServerURL != "https://connect.test" {
		t.Fatalf("unexpected URLs: %s and %s", tunnel.BaseURL, tunnel.ServerURL)
	}
	if _, err := time.Parse(time.RFC3339, tunnel.TokenExpiresAt); err != nil {
		t.Fatal(err)
	}
	status := func() proto.TunnelStatus {
		return decodeResponse[proto.StatusResponse](t, internalRequest(t, s, http.MethodGet,
			proto.PathTunnels+"?id="+id, testToken, ""), 200).Tunnels[id]
	}
	if state := status(); state.Paired || state.Online {
		t.Fatalf("new tunnel already paired or online: %+v", state)
	}
	for _, endpoint := range []struct{ method, path string }{
		{http.MethodPost, proto.PathTunnels}, {http.MethodGet, proto.PathTunnels},
		{http.MethodPost, path + "/pairing"}, {http.MethodDelete, path},
	} {
		expectError(t, internalRequest(t, s, endpoint.method, endpoint.path, "bad", ""), 401, proto.ErrUnauthorized)
	}
	expired := pairInput(t, tunnel.Token, csr)
	redis.FastForward(pairingLifetime + time.Second)
	expectError(t, publicPost(t, s, proto.PathPair, expired), 401, proto.ErrPairingExpired)

	rotate := func() string {
		return decodeResponse[pairingResponse](t, internalRequest(t, s, http.MethodPost, path+"/pairing", testToken, ""), 200).Token
	}
	old := pairInput(t, rotate(), csr)
	key, csr := testCSR(t)
	current := pairInput(t, rotate(), csr)
	expectError(t, publicPost(t, s, proto.PathPair, old), 401, proto.ErrPairingInvalid)
	wrongOwner := current
	wrongOwner.TenantID += "different"
	expectError(t, publicPost(t, s, proto.PathPair, wrongOwner), 401, proto.ErrPairingInvalid)
	issued := decodeResponse[proto.IssueResponse](t, publicPost(t, s, proto.PathPair, current), 200)
	expectError(t, publicPost(t, s, proto.PathPair, current), 401, proto.ErrPairingExpired)
	if state := status(); !state.Paired || state.Online {
		t.Fatalf("paired offline state lost: %+v", state)
	}

	block, _ := pem.Decode([]byte(issued.Certificate))
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	got, err := proto.VerifyTunnelCert(leaf, identity.roots, testDomain, time.Now())
	if err != nil || got.TenantID != owner || got.ConnectID != id {
		t.Fatalf("wrong signed identity: %+v, %v", got, err)
	}
	timestamp := time.Now().Unix()
	signature, err := proto.SignECDSA(key, proto.RenewMessage(id, timestamp, csr))
	if err != nil {
		t.Fatal(err)
	}
	renewal := proto.RenewRequest{
		Certificate: base64.StdEncoding.EncodeToString(block.Bytes), CSR: current.CSR,
		Timestamp: timestamp, Signature: base64.StdEncoding.EncodeToString(signature),
	}
	_, otherCSR := testCSR(t)
	wrongKey := renewal
	wrongKey.CSR = base64.StdEncoding.EncodeToString(otherCSR)
	proof, err := proto.SignECDSA(key, proto.RenewMessage(id, timestamp, otherCSR))
	if err != nil {
		t.Fatal(err)
	}
	wrongKey.Signature = base64.StdEncoding.EncodeToString(proof)
	expectError(t, publicPost(t, s, proto.PathRenew, wrongKey), 401, proto.ErrCertInvalid)

	// Renewal tolerates an expired leaf while the issuer and key are still valid.
	expiredLeaf := *leaf
	expiredLeaf.NotBefore = time.Now().Add(-30 * time.Minute)
	expiredLeaf.NotAfter = time.Now().Add(-time.Minute)
	oldDER, err := x509.CreateCertificate(rand.Reader, &expiredLeaf, s.issuer.ca, leaf.PublicKey, s.issuer.caKey)
	if err != nil {
		t.Fatal(err)
	}
	renewal.Certificate = base64.StdEncoding.EncodeToString(oldDER)
	renewed := decodeResponse[proto.IssueResponse](t, publicPost(t, s, proto.PathRenew, renewal), 200)
	if renewed.Fingerprint != issued.Fingerprint || renewed.Certificate == issued.Certificate {
		t.Fatal("renewal must issue a fresh certificate for the same key")
	}

	latest := pairInput(t, rotate(), csr)
	if state := status(); !state.Paired {
		t.Fatal("regenerating a token cleared paired status")
	}
	resp := internalRequest(t, s, http.MethodDelete, path, testToken, "")
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("DELETE: %d", resp.StatusCode)
	}
	expectError(t, internalRequest(t, s, http.MethodPost, path+"/pairing", testToken, ""), 404, proto.ErrTunnelNotFound)
	expectError(t, publicPost(t, s, proto.PathPair, latest), 401, proto.ErrRevoked)
	expectError(t, publicPost(t, s, proto.PathRenew, renewal), 401, proto.ErrRevoked)
	expectError(t, dataRequest(t, s, id+"."+testDomain, "/", nil), 404, proto.ErrTunnelNotFound)
}

func waitSignal(t *testing.T, signal <-chan struct{}, description string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal(description)
	}
}

func TestStandardEndpoint(t *testing.T) {
	redis := miniredis.RunT(t)
	s := startRelay(t, redis, makeIdentity(t), func(cfg *Config) {
		cfg.AllowedCallerCIDRs = "127.0.0.0/8, ::1/128"
	})
	tunnel := createTestTunnel(t, s, "owner")
	host := tunnel.ConnectID + "." + testDomain
	expectError(t, dataRequest(t, s, host, "/", nil), 503, proto.ErrUnavailable)
	firstEvent := "data: first\n\n"
	rest := "data: second\n\ndata: third\n\n"
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	defer close(release)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ordinary":
			if r.Method != http.MethodPost || r.URL.RawQuery != "filter=a%2Fb" || r.Header.Get("Authorization") != "Bearer upstream-key" ||
				r.Header.Get(proto.HeaderTicket) != "" {
				t.Errorf("upstream request mismatch: %s %s %v", r.Method, r.URL, r.Header)
			}
			n, err := io.Copy(io.Discard, r.Body)
			if err != nil || n != 2<<20 {
				t.Errorf("large request: received %d bytes, %v", n, err)
			}
			w.Header().Set("X-Upstream", "preserved")
			w.WriteHeader(201)
			fmt.Fprint(w, "created")
		case "/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, firstEvent)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-release:
				fmt.Fprint(w, rest)
			}
		case "/cancel":
			close(started)
			<-r.Context().Done()
			close(canceled)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	ctx, stop := context.WithCancel(context.Background())
	options := connector.Defaults()
	options.StateDir, options.Server, options.Token, options.Upstream = t.TempDir(), "http://"+s.Addresses().Public, tunnel.Token, upstream.URL
	options.Sessions, options.MaxConcurrency, options.QueueTimeout = 1, 1, 50*time.Millisecond
	connectorDone := make(chan error, 1)
	go func() { connectorDone <- connector.Run(ctx, options, true, io.Discard, slog.New(slog.DiscardHandler)) }()
	defer func() {
		stop()
		if err := <-connectorDone; err != nil {
			t.Errorf("connector stopped: %v", err)
		}
	}()
	waitFor(t, func() bool { return redis.Exists(connKey(tunnel.ConnectID)) })
	request, err := http.NewRequest(http.MethodPost, "http://"+s.Addresses().Data+"/ordinary?filter=a%2Fb", strings.NewReader(strings.Repeat("x", 2<<20)))
	if err != nil {
		t.Fatal(err)
	}
	request.Host = host
	request.Header.Set("Authorization", "Bearer upstream-key")
	request.Header.Set(proto.HeaderTicket, "must be replaced")
	response, err := testHTTP.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 201 || string(body) != "created" || err != nil || response.Header.Get("X-Upstream") != "preserved" {
		t.Fatalf("ordinary response: %d %q %v", response.StatusCode, body, err)
	}

	// Receive the first event before the fake upstream can write the rest.
	response = dataRequest(t, s, host, "/stream", nil)
	defer response.Body.Close()
	if response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("wrong stream response: %s", response.Status)
	}
	stream := bufio.NewReader(response.Body)
	event := make([]byte, len(firstEvent))
	if _, err := io.ReadFull(stream, event); err != nil || string(event) != firstEvent {
		t.Fatalf("first event: %q, %v", event, err)
	}
	busy := dataRequest(t, s, host, "/ordinary", nil)
	if busy.Header.Get("Retry-After") != "5" {
		t.Fatalf("Retry-After missing: %v", busy.Header)
	}
	expectError(t, busy, 429, proto.ErrBusy)

	// Break the only session, wait for a replacement, and let resume attach.
	s.mu.Lock()
	old := s.tunnels[tunnel.ConnectID].sessions[0]
	s.mu.Unlock()
	old.close()
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		group := s.tunnels[tunnel.ConnectID]
		return group != nil && len(group.sessions) == 1 && group.sessions[0] != old
	})
	release <- struct{}{}
	if remaining, err := io.ReadAll(stream); err != nil || string(remaining) != rest {
		t.Fatalf("resumed response: %q, %v", remaining, err)
	}

	callCtx, abort := context.WithCancel(context.Background())
	defer abort()
	request, err = http.NewRequestWithContext(callCtx, http.MethodGet, "http://"+s.Addresses().Data+"/cancel", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = host
	result := make(chan error, 1)
	go func() {
		resp, err := testHTTP.Do(request)
		if resp != nil {
			resp.Body.Close()
		}
		result <- err
	}()
	waitSignal(t, started, "cancel upstream did not start")
	abort()
	if err := <-result; err == nil {
		t.Fatal("canceled request returned a response")
	}
	waitSignal(t, canceled, "caller disconnect did not cancel the upstream")
}

func TestCallerNetwork(t *testing.T) {
	redis := miniredis.RunT(t)
	identity := makeIdentity(t)
	headers := http.Header{"X-Forwarded-For": {"203.0.113.8"}}
	direct := startRelay(t, redis, identity, func(cfg *Config) {
		cfg.AllowedCallerCIDRs = "203.0.113.0/24"
	})
	expectError(t, dataRequest(t, direct, testSNI, "/", headers), 403, "CALLER_FORBIDDEN")
	proxied := startRelay(t, redis, identity, func(cfg *Config) {
		cfg.AllowedCallerCIDRs = "203.0.113.0/24"
		cfg.TrustedProxyHeader = "X-Forwarded-For"
	})
	expectError(t, dataRequest(t, proxied, testSNI, "/", nil), 403, "CALLER_FORBIDDEN")
	headers.Set("X-Forwarded-For", "203.0.113.8, 192.0.2.10")
	expectError(t, dataRequest(t, proxied, testSNI, "/", headers), 403, "CALLER_FORBIDDEN")
	headers.Set("X-Forwarded-For", "192.0.2.10, 203.0.113.8")
	expectError(t, dataRequest(t, proxied, testSNI, "/", headers), 503, proto.ErrUnavailable)
}

func TestBaseURLSuffixIncludesOnlyNonDefaultPort(t *testing.T) {
	for port, want := range map[string]string{"": ".tunnel.test", "443": ".tunnel.test", "29443": ".tunnel.test:29443"} {
		if got := baseURLSuffix("tunnel.test", port); got != want {
			t.Fatalf("port %q: got %q, want %q", port, got, want)
		}
	}
}

func TestSanitizedHTTPLoggerRedactsRawError(t *testing.T) {
	var buf strings.Builder
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	httpLog := sanitizedHTTPLogger(logger, "data")
	httpLog.Println("http: malformed request Authorization: Bearer secret-key-999 /v1/chat?secret_q=1")
	out := buf.String()
	if !strings.Contains(out, `"listener":"data"`) || !strings.Contains(out, `"HTTP server event"`) {
		t.Fatalf("expected structured event log, got %q", out)
	}
	for _, secret := range []string{"secret-key-999", "secret_q", "Authorization"} {
		if strings.Contains(out, secret) {
			t.Fatalf("sanitizedHTTPLogger leaked %q in %q", secret, out)
		}
	}
}

func TestUnpairClearsFingerprintDisconnectsAndPreservesTunnel(t *testing.T) {
	redis := miniredis.RunT(t)
	identity := makeIdentity(t)
	s := startRelay(t, redis, identity)

	tunnel := createTestTunnel(t, s, "tenant_unpair")
	id := tunnel.ConnectID
	status := func() proto.TunnelStatus {
		return decodeResponse[proto.StatusResponse](t, internalRequest(t, s, http.MethodGet,
			proto.PathTunnels+"?id="+id, testToken, ""), 200).Tunnels[id]
	}

	// Pair and connect a real connector against the real relay.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[]}`)
	}))
	defer upstream.Close()

	stateDir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts := connector.Defaults()
	opts.StateDir = stateDir
	opts.Server = "http://" + s.Addresses().Public
	opts.Token = tunnel.Token
	opts.Upstream = upstream.URL
	opts.Sessions = 1
	done := make(chan error, 1)
	go func() {
		done <- connector.Run(ctx, opts, true, io.Discard, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := status(); st.Paired && st.Online {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := status(); !st.Paired || !st.Online {
		t.Fatalf("connector did not come online: %+v", st)
	}

	// Read the paired leaf cert to test rejected unpair requests and old-key protection later.
	rawState, err := os.ReadFile(stateDir + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var stateMap struct {
		Certificate string `json:"certificate"`
	}
	if err := json.Unmarshal(rawState, &stateMap); err != nil {
		t.Fatal(err)
	}
	certBlock, _ := pem.Decode([]byte(stateMap.Certificate))
	rawKey, err := os.ReadFile(stateDir + "/key.pem")
	if err != nil {
		t.Fatal(err)
	}
	keyBlock, _ := pem.Decode(rawKey)
	parsedKey, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	oldKey := parsedKey.(*ecdsa.PrivateKey)

	// Invalid signature and clock skew must be rejected without touching the active session.
	now := time.Now().Unix()
	expectError(t, publicPost(t, s, proto.PathUnpair, proto.UnpairRequest{
		Certificate: base64.StdEncoding.EncodeToString(certBlock.Bytes),
		Timestamp:   now,
		Signature:   base64.StdEncoding.EncodeToString([]byte("bad-sig")),
	}), 401, proto.ErrSignatureInvalid)

	skewTS := now - int64(proto.MaxClockSkew/time.Second) - 10
	skewSig, _ := proto.SignECDSA(oldKey, proto.UnpairMessage(id, skewTS))
	expectError(t, publicPost(t, s, proto.PathUnpair, proto.UnpairRequest{
		Certificate: base64.StdEncoding.EncodeToString(certBlock.Bytes),
		Timestamp:   skewTS,
		Signature:   base64.StdEncoding.EncodeToString(skewSig),
	}), 401, proto.ErrClockSkew)
	if st := status(); !st.Paired || !st.Online {
		t.Fatalf("rejected unpair altered tunnel state: %+v", st)
	}

	// Now run connector.Remove (default remote unpair) — must unpair on relay,
	// disconnect active session, wipe local state, and keep the tunnel reusable.
	var out, errOut strings.Builder
	// Cancel context after a moment if Remove stops via control socket first.
	if err := connector.Remove(t.Context(), stateDir, false, &out, &errOut); err != nil {
		t.Fatalf("connector.Remove failed: %v (out=%q err=%q)", err, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "已向中继解绑") {
		t.Fatalf("expected remote unpair confirmation, got %q", out.String())
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("connector did not exit after Remove")
	}

	// Relay must immediately report paired=false, online=false.
	if st := status(); st.Paired || st.Online {
		t.Fatalf("tunnel still paired or online after unpair: %+v", st)
	}

	// Second unpair with the old key returns 401 TUNNEL_NOT_FOUND.
	now = time.Now().Unix()
	oldSig, _ := proto.SignECDSA(oldKey, proto.UnpairMessage(id, now))
	expectError(t, publicPost(t, s, proto.PathUnpair, proto.UnpairRequest{
		Certificate: base64.StdEncoding.EncodeToString(certBlock.Bytes),
		Timestamp:   now,
		Signature:   base64.StdEncoding.EncodeToString(oldSig),
	}), 401, proto.ErrTunnelNotFound)

	// Tunnel itself is NOT revoked: management API can rotate pairing and pair a replacement key.
	rotated := decodeResponse[pairingResponse](t, internalRequest(t, s, http.MethodPost, proto.PathTunnels+"/"+id+"/pairing", testToken, ""), 200)
	_, newCSR := testCSR(t)
	_ = decodeResponse[proto.IssueResponse](t, publicPost(t, s, proto.PathPair, pairInput(t, rotated.Token, newCSR)), 200)
	if st := status(); !st.Paired {
		t.Fatalf("replacement pairing failed after unpair: %+v", st)
	}

	// Old unpaired key must NOT be able to unpair the newly paired replacement connector.
	now = time.Now().Unix()
	oldSig, _ = proto.SignECDSA(oldKey, proto.UnpairMessage(id, now))
	expectError(t, publicPost(t, s, proto.PathUnpair, proto.UnpairRequest{
		Certificate: base64.StdEncoding.EncodeToString(certBlock.Bytes),
		Timestamp:   now,
		Signature:   base64.StdEncoding.EncodeToString(oldSig),
	}), 401, proto.ErrTunnelNotFound)
	if st := status(); !st.Paired {
		t.Fatalf("old key unexpectedly unpaired replacement connector: %+v", st)
	}
}
