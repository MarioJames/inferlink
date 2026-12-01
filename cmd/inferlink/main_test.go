package main

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/MarioJames/inferlink/internal/connector"
	"github.com/MarioJames/inferlink/internal/proto"
	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

type mockRelay struct {
	server    *httptest.Server
	caKey     *ecdsa.PrivateKey
	caCert    *x509.Certificate
	roots     *x509.CertPool
	ticketKey ed25519.PrivateKey
	domain    string
	tenant    string
	secret    string

	mu        sync.Mutex
	sessions  map[string][]*yamux.Session
	unpaired  map[string]int
	unpairErr int // optional HTTP status override for testing failure paths
}

func newMockRelay(t *testing.T) *mockRelay {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "CLI Test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(90 * 24 * time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	_, ticketKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(caCert)

	m := &mockRelay{
		caKey: caKey, caCert: caCert, roots: roots, ticketKey: ticketKey,
		domain: "tunnel.test", tenant: "tenant_cli",
		secret:   "0123456789012345678901234567890123456789012",
		sessions: make(map[string][]*yamux.Session),
		unpaired: make(map[string]int),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET "+proto.PathHealth, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST "+proto.PathPair, m.handlePair)
	mux.HandleFunc("POST "+proto.PathUnpair, m.handleUnpair)
	mux.HandleFunc("GET "+proto.PathConnect, m.handleConnect)
	m.server = httptest.NewServer(mux)
	t.Cleanup(func() {
		m.mu.Lock()
		for _, list := range m.sessions {
			for _, s := range list {
				_ = s.Close()
			}
		}
		m.mu.Unlock()
		m.server.Close()
	})
	return m
}

func (m *mockRelay) tokenFor(cid string) string {
	return "tw1." + base64.RawURLEncoding.EncodeToString([]byte(m.tenant)) + "." + cid + "." + m.secret
}

func (m *mockRelay) handlePair(w http.ResponseWriter, r *http.Request) {
	var req proto.PairRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	der, err := base64.StdEncoding.DecodeString(req.CSR)
	if err != nil || req.TenantID != m.tenant || req.Proof != proto.PairingProof(m.secret, der) {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrPairingInvalid, "bad proof")
		return
	}
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil || csr.CheckSignature() != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	now := time.Now()
	host := req.ConnectID + "." + m.domain
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()), Subject: csr.Subject,
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(proto.CertLifetime),
		DNSNames: []string{host}, URIs: []*url.URL{{Scheme: "urn", Opaque: "inferlink:tenant:" + m.tenant}},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, m.caCert, csr.PublicKey, m.caKey)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	spki, _ := x509.MarshalPKIXPublicKey(m.ticketKey.Public())
	_ = json.NewEncoder(w).Encode(proto.IssueResponse{
		Certificate:     string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})),
		CACertificate:   string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: m.caCert.Raw})),
		TicketPublicKey: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: spki})),
		Domain:          host,
		Fingerprint:     proto.Fingerprint(csr.RawSubjectPublicKeyInfo),
	})
}

func (m *mockRelay) handleUnpair(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	override := m.unpairErr
	m.mu.Unlock()
	if override == http.StatusServiceUnavailable {
		proto.WriteError(w, http.StatusServiceUnavailable, proto.ErrUnavailable, "relay unavailable")
		return
	}
	if override == http.StatusUnauthorized {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrRevoked, "revoked")
		return
	}
	var req proto.UnpairRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	der, err := base64.StdEncoding.DecodeString(req.Certificate)
	if err != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "bad cert")
		return
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "bad cert")
		return
	}
	id, err := proto.VerifyTunnelCert(leaf, m.roots, m.domain, time.Now())
	if err != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "verify failed")
		return
	}
	sig, err := base64.StdEncoding.DecodeString(req.Signature)
	if err != nil || proto.VerifyECDSA(leaf, proto.UnpairMessage(id.ConnectID, req.Timestamp), sig) != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrSignatureInvalid, "bad sig")
		return
	}
	m.mu.Lock()
	m.unpaired[id.ConnectID]++
	for _, s := range m.sessions[id.ConnectID] {
		_ = s.Close()
	}
	m.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (m *mockRelay) handleConnect(w http.ResponseWriter, r *http.Request) {
	certDER, err := base64.StdEncoding.DecodeString(r.Header.Get(proto.HeaderConnectCert))
	if err != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "bad cert")
		return
	}
	leaf, err := x509.ParseCertificate(certDER)
	if err != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "bad cert")
		return
	}
	id, err := proto.VerifyTunnelCert(leaf, m.roots, m.domain, time.Now())
	if err != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "verify failed")
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{proto.WebSocketSubprotocol}})
	if err != nil {
		return
	}
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	sess, err := yamux.Client(websocket.NetConn(r.Context(), ws, websocket.MessageBinary), cfg)
	if err != nil {
		_ = ws.CloseNow()
		return
	}
	m.mu.Lock()
	m.sessions[id.ConnectID] = append(m.sessions[id.ConnectID], sess)
	m.mu.Unlock()
	<-sess.CloseChan()
	m.mu.Lock()
	list := m.sessions[id.ConnectID]
	for i, s := range list {
		if s == sess {
			m.sessions[id.ConnectID] = append(list[:i], list[i+1:]...)
			break
		}
	}
	m.mu.Unlock()
}

func (m *mockRelay) sendHTTP(t *testing.T, cid, method, pathWithQuery, authHeader, body string) *http.Response {
	t.Helper()
	var sess *yamux.Session
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		if len(m.sessions[cid]) > 0 {
			sess = m.sessions[cid][0]
		}
		m.mu.Unlock()
		if sess != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if sess == nil {
		t.Fatalf("no active session for %s", cid)
	}
	stream, err := sess.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	host := cid + "." + m.domain
	conn := tls.Client(stream, &tls.Config{
		RootCAs: m.roots, ServerName: host,
		MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"},
	})
	t.Cleanup(func() { conn.Close() })
	if err := conn.Handshake(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ticket, err := proto.SignTicket(proto.Ticket{
		TenantID: m.tenant, ConnectID: cid, RequestID: fmt.Sprintf("rid-%d", now.UnixNano()),
		IssuedAt: now.Unix(), ExpiresAt: now.Unix() + 300,
	}, m.ticketKey)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, "https://"+host+pathWithQuery, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(proto.HeaderTicket, ticket)
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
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

func buildCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "inferlink")
	cmd := exec.Command("go", "build", "-ldflags", "-X main.version=1.2.3 -X main.commit=abc1234", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	return bin
}

func runCLI(t *testing.T, bin string, stdin string, extraEnv []string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if ok := err != nil && func() bool {
			exitErr, _ = err.(*exec.ExitError)
			return exitErr != nil
		}(); ok {
			code = exitErr.ExitCode()
		} else {
			t.Fatalf("exec %v failed: %v", args, err)
		}
	}
	return outBuf.String(), errBuf.String(), code
}

func TestCLIDaemonMultiInstanceZeroRetentionLifecycle(t *testing.T) {
	bin := buildCLI(t)
	relay := newMockRelay(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"qwen-72b"}]}`)
		case "/v1/fail-secret":
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":"upstream-secret-response-body"}`)
		default:
			body, _ := io.ReadAll(r.Body)
			fmt.Fprintf(w, "echo:%s", body)
		}
	}))
	defer upstream.Close()

	stateRoot := t.TempDir()
	// Always stop any spawned daemons on cleanup.
	t.Cleanup(func() {
		_, _, _ = runCLI(t, bin, "", nil, "stop", "--all", "--state-root", stateRoot)
	})

	// C3: version
	out, _, code := runCLI(t, bin, "", nil, "version")
	if code != 0 || !strings.Contains(out, "inferlink 1.2.3") || !strings.Contains(out, "abc1234") {
		t.Fatalf("version = code %d, out=%q", code, out)
	}

	// D1: connect -d --name demo
	cidA := "c7k2m9x4q1ta"
	tokA := relay.tokenFor(cidA)
	out, errOut, code := runCLI(t, bin, "", nil,
		"connect", "-d", "--state-root", stateRoot,
		"--name", "demo", "--server", relay.server.URL,
		"--token", tokA, "--upstream", upstream.URL, "--sessions", "2")
	if code != 0 || !strings.Contains(out, "已在后台启动") {
		t.Fatalf("connect -d failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// D2: status demo --json (interspersed flags after positional arg!)
	out, errOut, code = runCLI(t, bin, "", nil, "status", "demo", "--state-root", stateRoot, "--json")
	if code != 0 {
		t.Fatalf("status demo --json failed: code=%d err=%q", code, errOut)
	}
	var st connector.InstanceStatus
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("unmarshal status: %v\n%s", err, out)
	}
	if !st.Running || st.Mode != "daemon" || st.PID <= 0 || st.SessionsTarget != 2 || st.ConnectID != cidA || st.Name != "demo" {
		t.Fatalf("unexpected daemon status: %+v", st)
	}
	// Verify daemon /proc/<pid>/cmdline never carries the pairing token.
	if cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", st.PID)); err == nil {
		if strings.Contains(string(cmdline), tokA) || strings.Contains(string(cmdline), relay.secret) {
			t.Fatalf("daemon cmdline leaked pairing token: %q", string(cmdline))
		}
	}

	// Wait until both sessions are ready and verify end-to-end forwarding + Z2 zero business data in logs.
	resp := relay.sendHTTP(t, cidA, "POST", "/v1/chat/completions", "Bearer secret-key-999", `{"prompt":"top-secret-prompt"}`)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != `echo:{"prompt":"top-secret-prompt"}` {
		t.Fatalf("proxied response = %d %q", resp.StatusCode, body)
	}
	// Trigger upstream 500 with secret header, secret query and secret prompt.
	failResp := relay.sendHTTP(t, cidA, "POST", "/v1/fail-secret?secret_q=abc123", "Bearer secret-key-999", `{"prompt":"top-secret-prompt"}`)
	_, _ = io.ReadAll(failResp.Body)
	failResp.Body.Close()
	if failResp.StatusCode != 500 {
		t.Fatalf("expected 500 from upstream, got %d", failResp.StatusCode)
	}

	// C1: logs + doctor + second instance via --token-stdin
	logsOut, errOut, code := runCLI(t, bin, "", nil, "logs", "demo", "-n", "50", "--state-root", stateRoot)
	if code != 0 {
		t.Fatalf("logs demo failed: code=%d err=%q", code, errOut)
	}
	for _, secret := range []string{"secret-key-999", "secret_q", "abc123", "top-secret-prompt", "upstream-secret-response-body"} {
		if strings.Contains(logsOut, secret) {
			t.Fatalf("daemon.log leaked business secret %q:\n%s", secret, logsOut)
		}
	}

	docOut, errOut, code := runCLI(t, bin, "", nil, "doctor", "demo", "--state-root", stateRoot, "--json")
	if code != 0 {
		t.Fatalf("doctor demo failed: code=%d out=%q err=%q", code, docOut, errOut)
	}
	var doc connector.DoctorReport
	if err := json.Unmarshal([]byte(docOut), &doc); err != nil || !doc.OK || len(doc.Checks) < 5 {
		t.Fatalf("unexpected doctor report: err=%v report=%+v", err, doc)
	}

	// C3: second instance using --token-stdin and --pair-only, then start it
	cidB := "k9m3p1x8z2ab"
	tokB := relay.tokenFor(cidB)
	out, errOut, code = runCLI(t, bin, tokB+"\n", nil,
		"connect", "--token-stdin", "--pair-only", "--state-root", stateRoot,
		"--name", "ollama", "--server", relay.server.URL, "--upstream", upstream.URL, "--sessions", "1")
	if code != 0 || !strings.Contains(out, "配对成功") {
		t.Fatalf("connect --token-stdin --pair-only failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// C1: list shows both instances
	listOut, errOut, code := runCLI(t, bin, "", nil, "list", "--state-root", stateRoot)
	if code != 0 || !strings.Contains(listOut, "demo") || !strings.Contains(listOut, "ollama") {
		t.Fatalf("list failed: code=%d out=%q err=%q", code, listOut, errOut)
	}

	// D4: duplicate start on running instance fails cleanly
	_, _, code = runCLI(t, bin, "", nil, "start", "demo", "--state-root", stateRoot)
	if code == 0 {
		t.Fatal("duplicate start on running instance unexpectedly succeeded")
	}

	// D3: stop demo, verify stopped, then start demo again (verifying persisted --sessions 2)
	out, errOut, code = runCLI(t, bin, "", nil, "stop", "demo", "--state-root", stateRoot)
	if code != 0 || !strings.Contains(out, "已停止") {
		t.Fatalf("stop demo failed: code=%d out=%q err=%q", code, out, errOut)
	}
	out, _, code = runCLI(t, bin, "", nil, "status", "demo", "--state-root", stateRoot, "--json")
	if code != 0 {
		t.Fatalf("status after stop failed: code=%d", code)
	}
	var stoppedSt connector.InstanceStatus
	_ = json.Unmarshal([]byte(out), &stoppedSt)
	if stoppedSt.Running {
		t.Fatalf("expected demo stopped after stop, got %+v", stoppedSt)
	}

	out, errOut, code = runCLI(t, bin, "", nil, "start", "demo", "--state-root", stateRoot)
	if code != 0 || !strings.Contains(out, "已在后台启动") {
		t.Fatalf("start demo failed: code=%d out=%q err=%q", code, out, errOut)
	}
	out, _, _ = runCLI(t, bin, "", nil, "status", "demo", "--state-root", stateRoot, "--json")
	var restartedSt connector.InstanceStatus
	_ = json.Unmarshal([]byte(out), &restartedSt)
	if !restartedSt.Running || restartedSt.SessionsTarget != 2 || restartedSt.PID == st.PID {
		t.Fatalf("unexpected restarted status: %+v (old pid=%d)", restartedSt, st.PID)
	}

	// D4: SIGKILL daemon leaving stale socket -> status must report not running
	if err := syscall.Kill(restartedSt.PID, syscall.SIGKILL); err != nil {
		t.Fatalf("kill -9 daemon: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		out, _, _ = runCLI(t, bin, "", nil, "status", "demo", "--state-root", stateRoot, "--json")
		var afterKill connector.InstanceStatus
		_ = json.Unmarshal([]byte(out), &afterKill)
		if !afterKill.Running {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	out, _, _ = runCLI(t, bin, "", nil, "status", "demo", "--state-root", stateRoot, "--json")
	var afterKill connector.InstanceStatus
	_ = json.Unmarshal([]byte(out), &afterKill)
	if afterKill.Running {
		t.Fatalf("status reported running=true after SIGKILL (fooled by stale socket): %+v", afterKill)
	}

	// C2: remove ollama calls POST /v1/unpair by default, deletes its directory, leaves demo untouched
	relay.mu.Lock()
	relay.unpairErr = http.StatusServiceUnavailable
	relay.mu.Unlock()
	_, errOut, code = runCLI(t, bin, "", nil, "remove", "ollama", "--state-root", stateRoot)
	if code == 0 || !strings.Contains(errOut, "--local-only") {
		t.Fatalf("remove should fail cleanly and hint --local-only when relay unavailable: code=%d err=%q", code, errOut)
	}
	if _, err := os.Stat(connector.TunnelDir(stateRoot, cidB)); err != nil {
		t.Fatalf("failed remote unpair should preserve local dir: %v", err)
	}

	relay.mu.Lock()
	relay.unpairErr = 0
	relay.mu.Unlock()
	out, errOut, code = runCLI(t, bin, "", nil, "remove", "ollama", "--state-root", stateRoot)
	if code != 0 || !strings.Contains(out, "已向中继解绑") {
		t.Fatalf("remove ollama failed: code=%d out=%q err=%q", code, out, errOut)
	}
	relay.mu.Lock()
	unpairCount := relay.unpaired[cidB]
	relay.mu.Unlock()
	if unpairCount != 1 {
		t.Fatalf("expected 1 unpair call for %s, got %d", cidB, unpairCount)
	}
	if _, err := os.Stat(connector.TunnelDir(stateRoot, cidB)); !os.IsNotExist(err) {
		t.Fatalf("removed tunnel dir still exists: %v", err)
	}
	if _, err := os.Stat(connector.TunnelDir(stateRoot, cidA)); err != nil {
		t.Fatalf("other tunnel dir was unexpectedly affected: %v", err)
	}

	// remove --local-only succeeds even when relay is unavailable (without calling /v1/unpair)
	relay.mu.Lock()
	relay.unpairErr = http.StatusServiceUnavailable
	relay.mu.Unlock()
	out, errOut, code = runCLI(t, bin, "", nil, "remove", "demo", "--local-only", "--state-root", stateRoot)
	if code != 0 || !strings.Contains(out, "未通知中继解绑") {
		t.Fatalf("remove --local-only failed: code=%d out=%q err=%q", code, out, errOut)
	}
	relay.mu.Lock()
	relay.unpairErr = 0
	relay.mu.Unlock()

	// K1: legacy flat --state-dir works with INFERLINK_TOKEN, status, and list
	legacyDir := t.TempDir()
	cidLegacy := "a1b2c3d4e5f6"
	out, errOut, code = runCLI(t, bin, "", []string{"INFERLINK_TOKEN=" + relay.tokenFor(cidLegacy)},
		"connect", "--pair-only", "--state-dir", legacyDir,
		"--server", relay.server.URL, "--upstream", upstream.URL)
	if code != 0 || !strings.Contains(out, "配对成功") {
		t.Fatalf("legacy connect with INFERLINK_TOKEN failed: code=%d out=%q err=%q", code, out, errOut)
	}
	// Strip new fields to simulate pre-upgrade v1 state.json.
	rawState, err := os.ReadFile(filepath.Join(legacyDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rawMap map[string]any
	_ = json.Unmarshal(rawState, &rawMap)
	delete(rawMap, "name")
	delete(rawMap, "options")
	trimmed, _ := json.MarshalIndent(rawMap, "", "  ")
	if err := os.WriteFile(filepath.Join(legacyDir, "state.json"), trimmed, 0600); err != nil {
		t.Fatal(err)
	}
	listLegacy, errOut, code := runCLI(t, bin, "", nil, "list", "--state-root", legacyDir)
	if code != 0 || !strings.Contains(listLegacy, "default") || !strings.Contains(listLegacy, cidLegacy) {
		t.Fatalf("legacy list failed: code=%d out=%q err=%q", code, listLegacy, errOut)
	}
}
