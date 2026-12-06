package connector

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
)

func newUpstreamProbeTestTransport(t *testing.T) *http.Transport {
	t.Helper()
	tr := &http.Transport{Proxy: nil, DisableCompression: true}
	t.Cleanup(tr.CloseIdleConnections)
	return tr
}

func mustUpstreamProbeURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func assertUpstreamProbeBasics(t *testing.T, p UpstreamProbe) {
	t.Helper()
	if p.LatencyMs < 0 {
		t.Errorf("latencyMs = %d, want >= 0", p.LatencyMs)
	}
	if _, err := time.Parse(time.RFC3339, p.CheckedAt); err != nil {
		t.Errorf("checkedAt %q is not RFC3339: %v", p.CheckedAt, err)
	}
	if p.Detail == "" {
		t.Error("detail is empty")
	}
}

func TestCLIProbeReadyEngines(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		engine string
		models []string
	}{
		{
			name:   "vllm",
			body:   `{"object":"list","data":[{"id":"Qwen/Qwen2.5-72B-Instruct","owned_by":"vllm"}]}`,
			engine: "vllm",
			models: []string{"Qwen/Qwen2.5-72B-Instruct"},
		},
		{
			name:   "sglang",
			body:   `{"object":"list","data":[{"id":"meta-llama/Llama-3-70B","owned_by":"sglang"}]}`,
			engine: "sglang",
			models: []string{"meta-llama/Llama-3-70B"},
		},
		{
			name:   "lmstudio",
			body:   `{"data":[{"id":"qwen2.5-7b-instruct","owned_by":"lm-studio"}]}`,
			engine: "lmstudio",
			models: []string{"qwen2.5-7b-instruct"},
		},
		{
			name:   "openai_compatible",
			body:   `{"data":[{"id":"custom-model","owned_by":"organization-owner"}]}`,
			engine: "openai_compatible",
			models: []string{"custom-model"},
		},
		{
			name:   "empty_data",
			body:   `{"object":"list","data":[]}`,
			engine: "openai_compatible",
			models: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/models" {
					http.NotFound(w, r)
					return
				}
				io.WriteString(w, tt.body)
			}))
			defer server.Close()

			p := ProbeUpstreamDetailed(t.Context(), newUpstreamProbeTestTransport(t), mustUpstreamProbeURL(t, server.URL))
			assertUpstreamProbeBasics(t, p)
			if p.State != "ready" || p.Reason != "ok" {
				t.Fatalf("state/reason = %q/%q, want ready/ok (detail %q)", p.State, p.Reason, p.Detail)
			}
			if p.Engine != tt.engine {
				t.Errorf("engine = %q, want %q", p.Engine, tt.engine)
			}
			if len(p.Models) != len(tt.models) {
				t.Fatalf("models = %v, want %v", p.Models, tt.models)
			}
			for i := range tt.models {
				if p.Models[i] != tt.models[i] {
					t.Errorf("models = %v, want %v", p.Models, tt.models)
				}
			}
			if p.Endpoint != "/v1/models" {
				t.Errorf("endpoint = %q, want /v1/models", p.Endpoint)
			}
			if p.Status != http.StatusOK {
				t.Errorf("status = %d, want 200", p.Status)
			}
			wantDetail := fmt.Sprintf("%s  GET /v1/models 200（%d 个模型）", server.URL, len(tt.models))
			if p.Detail != wantDetail {
				t.Errorf("detail = %q, want %q", p.Detail, wantDetail)
			}

			// probeUpstream stays backward compatible with the structured probe.
			ok, detail := probeUpstream(t.Context(), newUpstreamProbeTestTransport(t), mustUpstreamProbeURL(t, server.URL))
			if !ok || detail != p.Detail {
				t.Errorf("probeUpstream = %v, %q; want true, %q", ok, detail, p.Detail)
			}
		})
	}
}

func TestCLIProbeInvalidJSONReady(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "not-json")
	}))
	defer server.Close()

	p := ProbeUpstreamDetailed(t.Context(), newUpstreamProbeTestTransport(t), mustUpstreamProbeURL(t, server.URL))
	assertUpstreamProbeBasics(t, p)
	if p.State != "ready" || p.Reason != "ok" {
		t.Fatalf("state/reason = %q/%q, want ready/ok", p.State, p.Reason)
	}
	if p.Engine != "unknown" {
		t.Errorf("engine = %q, want unknown", p.Engine)
	}
	if len(p.Models) != 0 {
		t.Errorf("models = %v, want none", p.Models)
	}
	if strings.Contains(p.Detail, "个模型") {
		t.Errorf("detail should omit model count for invalid JSON: %q", p.Detail)
	}
}

func TestCLIProbeOllamaTagsFallback(t *testing.T) {
	var (
		pathsMu sync.Mutex
		paths   []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pathsMu.Lock()
		paths = append(paths, r.URL.Path)
		pathsMu.Unlock()
		switch r.URL.Path {
		case "/v1/models":
			http.NotFound(w, r)
		case "/api/tags":
			io.WriteString(w, `{"models":[{"name":"llama3:latest"},{"model":"qwen2.5:7b"},{"name":"llama3:latest"},{"name":""}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	p := ProbeUpstreamDetailed(t.Context(), newUpstreamProbeTestTransport(t), mustUpstreamProbeURL(t, server.URL))
	assertUpstreamProbeBasics(t, p)
	if p.State != "ready" || p.Reason != "ok" {
		t.Fatalf("state/reason = %q/%q, want ready/ok (detail %q)", p.State, p.Reason, p.Detail)
	}
	if p.Engine != "ollama" {
		t.Errorf("engine = %q, want ollama", p.Engine)
	}
	wantModels := []string{"llama3:latest", "qwen2.5:7b"}
	if len(p.Models) != len(wantModels) {
		t.Fatalf("models = %v, want %v", p.Models, wantModels)
	}
	for i := range wantModels {
		if p.Models[i] != wantModels[i] {
			t.Errorf("models = %v, want %v", p.Models, wantModels)
		}
	}
	if p.Endpoint != "/api/tags" {
		t.Errorf("endpoint = %q, want /api/tags", p.Endpoint)
	}
	if p.Status != http.StatusOK {
		t.Errorf("status = %d, want 200", p.Status)
	}
	wantDetail := fmt.Sprintf("%s  GET /api/tags 200（2 个模型）", server.URL)
	if p.Detail != wantDetail {
		t.Errorf("detail = %q, want %q", p.Detail, wantDetail)
	}
	pathsMu.Lock()
	gotPaths := append([]string(nil), paths...)
	pathsMu.Unlock()
	if len(gotPaths) < 2 || gotPaths[0] != "/v1/models" || gotPaths[1] != "/api/tags" {
		t.Errorf("probe paths = %v, want /v1/models then /api/tags", gotPaths)
	}
}

func TestCLIProbeModelsArrayOllama(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"models":[{"name":"mistral:latest"}]}`)
	}))
	defer server.Close()

	p := ProbeUpstreamDetailed(t.Context(), newUpstreamProbeTestTransport(t), mustUpstreamProbeURL(t, server.URL))
	if p.State != "ready" || p.Engine != "ollama" {
		t.Fatalf("state/engine = %q/%q, want ready/ollama (detail %q)", p.State, p.Engine, p.Detail)
	}
	if len(p.Models) != 1 || p.Models[0] != "mistral:latest" {
		t.Errorf("models = %v, want [mistral:latest]", p.Models)
	}
	if p.Endpoint != "/v1/models" {
		t.Errorf("endpoint = %q, want /v1/models", p.Endpoint)
	}
}

func TestCLIProbeDedupesAndCapsModels(t *testing.T) {
	entries := make([]string, 0, 62)
	for i := 0; i < 60; i++ {
		entries = append(entries, fmt.Sprintf(`{"id":"model-%02d","owned_by":"vllm"}`, i))
	}
	entries = append(entries, `{"id":"model-00","owned_by":"vllm"}`, `{"id":"","owned_by":"vllm"}`)
	body := `{"data":[` + strings.Join(entries, ",") + `]}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, body)
	}))
	defer server.Close()

	p := ProbeUpstreamDetailed(t.Context(), newUpstreamProbeTestTransport(t), mustUpstreamProbeURL(t, server.URL))
	if p.State != "ready" {
		t.Fatalf("state = %q, want ready (detail %q)", p.State, p.Detail)
	}
	if len(p.Models) != upstreamProbeMaxModels {
		t.Fatalf("models len = %d, want %d", len(p.Models), upstreamProbeMaxModels)
	}
	if p.Models[0] != "model-00" || p.Models[len(p.Models)-1] != "model-49" {
		t.Errorf("models = %v, want model-00 .. model-49", p.Models)
	}
	if !strings.Contains(p.Detail, "（50 个模型）") {
		t.Errorf("detail = %q, want capped model count", p.Detail)
	}
}

func TestCLIProbeHTTPFailures(t *testing.T) {
	tests := []struct {
		status         int
		state          string
		reason         string
		detailContains string
	}{
		{http.StatusBadGateway, "starting", "http_502", "返回 HTTP 502"},
		{http.StatusServiceUnavailable, "starting", "http_503", "返回 HTTP 503"},
		{http.StatusUnauthorized, "auth_required", "http_401", "上游 API Key"},
		{http.StatusForbidden, "auth_required", "http_403", "上游 API Key"},
		{http.StatusTeapot, "error", "http_status", "GET /v1/models 418"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("http_%d", tt.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
			}))
			defer server.Close()

			p := ProbeUpstreamDetailed(t.Context(), newUpstreamProbeTestTransport(t), mustUpstreamProbeURL(t, server.URL))
			assertUpstreamProbeBasics(t, p)
			if p.State != tt.state || p.Reason != tt.reason {
				t.Fatalf("state/reason = %q/%q, want %s/%s (detail %q)", p.State, p.Reason, tt.state, tt.reason, p.Detail)
			}
			if p.Status != tt.status {
				t.Errorf("status = %d, want %d", p.Status, tt.status)
			}
			if p.Endpoint != "/v1/models" {
				t.Errorf("endpoint = %q, want /v1/models", p.Endpoint)
			}
			if !strings.Contains(p.Detail, tt.detailContains) {
				t.Errorf("detail = %q, want substring %q", p.Detail, tt.detailContains)
			}
		})
	}
}

func TestCLIProbeTagsFallbackFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	p := ProbeUpstreamDetailed(t.Context(), newUpstreamProbeTestTransport(t), mustUpstreamProbeURL(t, server.URL))
	if p.State != "starting" || p.Reason != "http_503" {
		t.Fatalf("state/reason = %q/%q, want starting/http_503", p.State, p.Reason)
	}
	if p.Endpoint != "/api/tags" {
		t.Errorf("endpoint = %q, want /api/tags", p.Endpoint)
	}
	if p.Status != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", p.Status)
	}
}

func TestCLIProbeUnreachable(t *testing.T) {
	t.Run("syscall_econnrefused", func(t *testing.T) {
		tr := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, syscall.ECONNREFUSED
		}}
		p := ProbeUpstreamDetailed(t.Context(), tr, mustUpstreamProbeURL(t, "http://127.0.0.1:1"))
		assertUpstreamProbeBasics(t, p)
		if p.State != "unreachable" || p.Reason != "connection_refused" {
			t.Fatalf("state/reason = %q/%q, want unreachable/connection_refused (detail %q)", p.State, p.Reason, p.Detail)
		}
		if !strings.Contains(p.Detail, "127.0.0.1:1 端口无监听") {
			t.Errorf("detail = %q, want host with no-listener message", p.Detail)
		}
	})

	t.Run("connection_refused_message", func(t *testing.T) {
		tr := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("dial tcp: connection refused")
		}}
		p := ProbeUpstreamDetailed(t.Context(), tr, mustUpstreamProbeURL(t, "http://127.0.0.1:1"))
		if p.State != "unreachable" || p.Reason != "connection_refused" {
			t.Fatalf("state/reason = %q/%q, want unreachable/connection_refused", p.State, p.Reason)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		p := ProbeUpstreamDetailed(ctx, tr, mustUpstreamProbeURL(t, "http://127.0.0.1:1"))
		assertUpstreamProbeBasics(t, p)
		if p.State != "starting" || p.Reason != "timeout" {
			t.Fatalf("state/reason = %q/%q, want starting/timeout (detail %q)", p.State, p.Reason, p.Detail)
		}
		if !strings.Contains(p.Detail, "请求超时") {
			t.Errorf("detail = %q, want timeout message", p.Detail)
		}
	})

	t.Run("other_network_error", func(t *testing.T) {
		tr := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, fmt.Errorf("no route to host")
		}}
		p := ProbeUpstreamDetailed(t.Context(), tr, mustUpstreamProbeURL(t, "http://127.0.0.1:1"))
		if p.State != "unreachable" || p.Reason != "network_error" {
			t.Fatalf("state/reason = %q/%q, want unreachable/network_error", p.State, p.Reason)
		}
	})
}

func TestCLIProbeInvalidURL(t *testing.T) {
	p := ProbeUpstreamDetailed(t.Context(), newUpstreamProbeTestTransport(t), nil)
	if p.State != "error" || p.Reason != "invalid_url" {
		t.Fatalf("state/reason = %q/%q, want error/invalid_url", p.State, p.Reason)
	}
}

func writeProbeListInstanceState(t *testing.T, root, name, connectID, upstreamURL, serverURL string) string {
	t.Helper()
	dir := filepath.Join(root, "tunnels", connectID)
	state := State{
		Version: 1, Name: name, ConnectID: connectID, TenantID: testTenant,
		Server: serverURL, Upstream: upstreamURL,
	}
	if err := writeState(dir, state); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeProbeDoctorStateDir(t *testing.T, dir, upstreamURL, serverURL string) {
	t.Helper()
	ca := createCA(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csrDER, err := makeCSR(key, testCID)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		t.Fatal(err)
	}
	if err := csr.CheckSignature(); err != nil {
		t.Fatal(err)
	}
	issued, err := makeIssue(ca, csr, proto.CertLifetime)
	if err != nil {
		t.Fatal(err)
	}
	state := State{
		Version: 1, ConnectID: testCID, TenantID: testTenant,
		Server: serverURL, Upstream: upstreamURL, IssueResponse: issued,
	}
	if _, err := saveIssuedIdentity(dir, state, key, true); err != nil {
		t.Fatal(err)
	}
}

func TestCLIProbeListCheckConcurrent(t *testing.T) {
	root := t.TempDir()

	var active, peak atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := active.Add(1)
		defer active.Add(-1)
		for {
			previous := peak.Load()
			if current <= previous || peak.CompareAndSwap(previous, current) {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
		io.WriteString(w, `{"data":[{"id":"concurrent-model","owned_by":"vllm"}]}`)
	}))
	defer upstream.Close()
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer relay.Close()

	names := []string{"alpha", "bravo", "charlie"}
	for i, name := range names {
		writeProbeListInstanceState(t, root, name, fmt.Sprintf("concurrent%04d", i), upstream.URL, relay.URL)
	}

	var buf strings.Builder
	if err := ListWithOptions(t.Context(), root, true, true, &buf); err != nil {
		t.Fatal(err)
	}
	var items []InstanceStatus
	if err := json.Unmarshal([]byte(buf.String()), &items); err != nil {
		t.Fatalf("decode list JSON: %v\n%s", err, buf.String())
	}
	if len(items) != len(names) {
		t.Fatalf("items = %d, want %d", len(items), len(names))
	}
	for i, info := range items {
		if info.Name != names[i] {
			t.Errorf("item %d name = %q, want %q (order not deterministic)", i, info.Name, names[i])
		}
		if info.UpstreamProbe == nil {
			t.Fatalf("item %d missing UpstreamProbe", i)
		}
		if info.UpstreamProbe.State != "ready" || info.UpstreamProbe.Engine != "vllm" {
			t.Errorf("item %d probe = %+v, want ready/vllm", i, info.UpstreamProbe)
		}
		if info.UpstreamOK == nil || !*info.UpstreamOK {
			t.Errorf("item %d UpstreamOK = %v, want true", i, info.UpstreamOK)
		}
		if info.UpstreamDetail != info.UpstreamProbe.Detail {
			t.Errorf("item %d UpstreamDetail = %q, want %q", i, info.UpstreamDetail, info.UpstreamProbe.Detail)
		}
		if info.RelayReachable == nil || !*info.RelayReachable {
			t.Errorf("item %d RelayReachable = %v, want true", i, info.RelayReachable)
		}
	}
	if peak.Load() < 2 {
		t.Errorf("peak concurrent upstream probes = %d, want >= 2", peak.Load())
	}
}

func TestCLIProbeDoctorStatusMapping(t *testing.T) {
	for state, want := range map[string]string{
		"ready":         "ok",
		"auth_required": "warn",
		"starting":      "warn",
		"unreachable":   "fail",
		"error":         "fail",
	} {
		if got := doctorUpstreamStatus(state); got != want {
			t.Errorf("doctorUpstreamStatus(%q) = %q, want %q", state, got, want)
		}
	}
}

func TestCLIProbeDoctorReportProbe(t *testing.T) {
	tests := []struct {
		name           string
		upstreamStatus int
		wantState      string
		wantCheck      string
	}{
		{name: "ready", upstreamStatus: http.StatusOK, wantState: "ready", wantCheck: "ok"},
		{name: "starting", upstreamStatus: http.StatusServiceUnavailable, wantState: "starting", wantCheck: "warn"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.upstreamStatus != http.StatusOK {
					w.WriteHeader(tt.upstreamStatus)
					return
				}
				io.WriteString(w, `{"data":[{"id":"doctor-model","owned_by":"vllm"}]}`)
			}))
			defer upstream.Close()
			relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			defer relay.Close()

			dir := t.TempDir()
			writeProbeDoctorStateDir(t, dir, upstream.URL, relay.URL)

			var buf strings.Builder
			if err := Doctor(t.Context(), dir, true, &buf); err != nil {
				t.Fatalf("Doctor: %v\n%s", err, buf.String())
			}
			var report DoctorReport
			if err := json.Unmarshal([]byte(buf.String()), &report); err != nil {
				t.Fatalf("decode doctor JSON: %v\n%s", err, buf.String())
			}
			if report.UpstreamProbe == nil {
				t.Fatal("Doctor report missing upstreamProbe")
			}
			if report.UpstreamProbe.State != tt.wantState {
				t.Errorf("upstreamProbe.state = %q, want %q", report.UpstreamProbe.State, tt.wantState)
			}
			var upstreamCheck *DoctorCheck
			for i := range report.Checks {
				if report.Checks[i].Name == "upstream" {
					upstreamCheck = &report.Checks[i]
				}
			}
			if upstreamCheck == nil {
				t.Fatal("Doctor report missing upstream check")
			}
			if upstreamCheck.Status != tt.wantCheck {
				t.Errorf("upstream check status = %q, want %q", upstreamCheck.Status, tt.wantCheck)
			}
			if upstreamCheck.Detail != report.UpstreamProbe.Detail {
				t.Errorf("upstream check detail = %q, want %q", upstreamCheck.Detail, report.UpstreamProbe.Detail)
			}
		})
	}
}
