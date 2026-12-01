package connector

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
)

const (
	testCID    = "c7k2m9x4q1ta"
	testTenant = "tenant_demo"
	testDomain = "tunnel.test"
	testSecret = "0123456789012345678901234567890123456789012"
)

type testCA struct {
	key    *ecdsa.PrivateKey
	cert   *x509.Certificate
	ticket ed25519.PrivateKey
}

func createCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(90 * 24 * time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	_, ticket, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{key: key, cert: ca, ticket: ticket}
}

func makeIssue(ca *testCA, csr *x509.CertificateRequest, lifetime time.Duration) (proto.IssueResponse, error) {
	now := time.Now()
	name := testCID + "." + testDomain
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()), Subject: csr.Subject,
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(lifetime),
		DNSNames: []string{name}, URIs: []*url.URL{{Scheme: "urn", Opaque: "inferlink:tenant:" + testTenant}},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, ca.cert, csr.PublicKey, ca.key)
	if err != nil {
		return proto.IssueResponse{}, err
	}
	spki, err := x509.MarshalPKIXPublicKey(ca.ticket.Public())
	if err != nil {
		return proto.IssueResponse{}, err
	}
	return proto.IssueResponse{
		Certificate:     string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		CACertificate:   string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw})),
		TicketPublicKey: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: spki})),
		Domain:          name, Fingerprint: proto.Fingerprint(csr.RawSubjectPublicKeyInfo),
	}, nil
}

func tokenFor(id string) string {
	return "tw1." + base64.RawURLEncoding.EncodeToString([]byte(testTenant)) + "." + id + "." + testSecret
}

func pairingRelay(t *testing.T, ca *testCA, calls *atomic.Int32, lifetime time.Duration) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req proto.PairRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		der, err := base64.StdEncoding.DecodeString(req.CSR)
		if err != nil || req.TenantID != testTenant || req.ConnectID != testCID ||
			req.Proof != proto.PairingProof(testSecret, der) {
			t.Error("unexpected pairing identity or proof")
			w.WriteHeader(401)
			return
		}
		csr, err := x509.ParseCertificateRequest(der)
		if err != nil || csr.CheckSignature() != nil || csr.Subject.CommonName != testCID {
			t.Error("invalid CSR")
			w.WriteHeader(400)
			return
		}
		result, err := makeIssue(ca, csr, lifetime)
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		_ = json.NewEncoder(w).Encode(result)
	}
}

func silentLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestPairingStateAndLock(t *testing.T) {
	ca := createCA(t)
	var calls atomic.Int32
	pairHandler := pairingRelay(t, ca, &calls, proto.CertLifetime)
	mux := http.NewServeMux()
	mux.HandleFunc(proto.PathPair, pairHandler)
	// A permanent handshake error lets each connect complete via the CLI's
	// normal prepare and run path without leaving a session in the test.
	mux.HandleFunc(proto.PathConnect, func(w http.ResponseWriter, r *http.Request) {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrRevoked, "")
	})
	relay := httptest.NewServer(mux)
	defer relay.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[]}`))
	}))
	defer upstream.Close()
	options := Defaults()
	options.StateDir, options.Token, options.Server, options.Upstream = t.TempDir(), tokenFor(testCID), relay.URL, upstream.URL
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	for i := 0; i < 2; i++ {
		err := Run(ctx, options, true, io.Discard, silentLog())
		if err == nil || !strings.Contains(err.Error(), proto.ErrRevoked) || ExitCode(err) != 1 {
			t.Fatalf("connect %d error = %v", i, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("pair calls = %d", calls.Load())
	}
	for _, name := range []string{"state.json", "key.pem", "connector.lock"} {
		info, err := os.Stat(filepath.Join(options.StateDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Errorf("%s permissions = %s", name, info.Mode())
		}
	}
	other := options
	other.Token = tokenFor("aaaaaaaaaaaa")
	if err := Run(ctx, other, true, io.Discard, silentLog()); err == nil || !strings.Contains(err.Error(), "--state-dir") {
		t.Fatalf("different ID error = %v", err)
	}
	lock, err := lockState(options.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if second, err := lockState(options.StateDir); err == nil {
		second.Close()
		t.Fatal("second state lock succeeded")
	}
	var status strings.Builder
	if err := Status(options.StateDir, &status); err != nil || !strings.Contains(status.String(), "进程运行中") {
		t.Fatalf("status %q, %v", status.String(), err)
	}
}

func TestInstallUsesSystemdScope(t *testing.T) {
	dir := t.TempDir()
	unitName := UnitName(testCID)
	for _, user := range []bool{true, false} {
		unitDir := t.TempDir()
		var calls [][]string
		run := func(_ context.Context, args ...string) error {
			calls = append(calls, append([]string(nil), args...))
			return nil
		}
		if err := install(t.Context(), "/path with space/connector", dir, unitDir, unitName, "demo", user, run); err != nil {
			t.Fatal(err)
		}
		expected := [][]string{{"daemon-reload"}, {"enable", "--now", unitName}}
		target := "multi-user.target"
		if user {
			for i := range expected {
				expected[i] = append([]string{"--user"}, expected[i]...)
			}
			target = "default.target"
		}
		if !reflect.DeepEqual(calls, expected) {
			t.Fatalf("systemctl %v, want %v", calls, expected)
		}
		unit, err := os.ReadFile(filepath.Join(unitDir, unitName))
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{`ExecStart="/path with space/connector" run --state-dir "` + dir + `"`,
			"Restart=on-failure", "RestartSec=5", "RestartPreventExitStatus=1", "WantedBy=" + target} {
			if !strings.Contains(string(unit), field+"\n") {
				t.Errorf("unit missing %q", field)
			}
		}
		// Uninstall removes the unit file and reloads systemd.
		calls = nil
		if err := uninstall(t.Context(), filepath.Join(unitDir, unitName), unitName, user, run); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(unitDir, unitName)); !os.IsNotExist(err) {
			t.Fatalf("unit file still exists after uninstall: %v", err)
		}
	}
}

func TestPairingFailureExitCodes(t *testing.T) {
	for _, test := range []struct {
		status   int
		wireCode string
		exit     int
	}{
		{401, proto.ErrPairingExpired, 1},
		{502, proto.ErrUnavailable, 75},
	} {
		relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proto.WriteError(w, test.status, test.wireCode, "")
		}))
		options := Defaults()
		options.StateDir, options.Token, options.Server, options.Upstream = t.TempDir(), tokenFor(testCID), relay.URL, "http://127.0.0.1"
		err := Run(t.Context(), options, true, io.Discard, silentLog())
		relay.Close()
		if ExitCode(err) != test.exit {
			t.Errorf("%s exit = %d, error %v", test.wireCode, ExitCode(err), err)
		}
		if test.status == 401 && !strings.Contains(err.Error(), "管理端") {
			t.Errorf("pairing rejection should direct user to the management client, got %v", err)
		}
		for _, orphan := range []string{"key.pem", "state.json", "connector.lock"} {
			if _, statErr := os.Stat(filepath.Join(options.StateDir, orphan)); !os.IsNotExist(statErr) {
				t.Errorf("failed pairing (%s) left orphan file %s", test.wireCode, orphan)
			}
		}
	}
}

func TestInstallRejectsUnpairedDir(t *testing.T) {
	dir := t.TempDir()
	var out, errOut strings.Builder
	err := Install(t.Context(), dir, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "先完成配对") {
		t.Fatalf("Install on unpaired dir = %v, want pairing error", err)
	}
}

func TestSavedOptionsAndControlSocketFallback(t *testing.T) {
	dir := t.TempDir()
	opts := Defaults()
	opts.Sessions = 4
	opts.MaxConcurrency = 64
	opts.AllowManagementPaths = true
	saved, err := buildSavedOptions(opts)
	if err != nil {
		t.Fatal(err)
	}
	loaded := Defaults()
	if err := applySavedOptions(&loaded, saved); err != nil {
		t.Fatal(err)
	}
	if loaded.Sessions != 4 || loaded.MaxConcurrency != 64 || !loaded.AllowManagementPaths {
		t.Fatalf("loaded options = %+v", loaded)
	}
	// Explicit flag overrides saved option.
	override := Defaults()
	override.Sessions = 1
	override.ExplicitFlags = map[string]bool{"sessions": true}
	if err := applySavedOptions(&override, saved); err != nil {
		t.Fatal(err)
	}
	if override.Sessions != 1 || override.MaxConcurrency != 64 {
		t.Fatalf("override options = %+v", override)
	}

	// Long stateDir path (>100 bytes) falls back to a short runtime socket path.
	longDir := filepath.Join(dir, strings.Repeat("a", 120))
	sock := controlSocketPath(longDir)
	if len(sock) > 96 {
		t.Fatalf("controlSocketPath length = %d (%s), exceeds 96", len(sock), sock)
	}
}

func TestCheckUpstreamDoesNotLeakQueryInError(t *testing.T) {
	u, err := url.Parse("http://127.0.0.1:1/base?api_key=super-secret-query")
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{Proxy: nil}
	defer tr.CloseIdleConnections()
	ok, detail := probeUpstream(t.Context(), tr, u)
	if ok {
		t.Fatal("expected unreachable upstream")
	}
	if strings.Contains(detail, "super-secret-query") {
		t.Fatalf("probeUpstream leaked query string: %q", detail)
	}
}
