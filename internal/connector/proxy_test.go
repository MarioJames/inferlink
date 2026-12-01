package connector

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
)

func proxyFixture(t *testing.T, options Options, fn http.HandlerFunc) (*proxy, ed25519.PrivateKey) {
	t.Helper()
	upstream := httptest.NewServer(fn)
	t.Cleanup(upstream.Close)
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/base"
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{DisableCompression: true}
	t.Cleanup(transport.CloseIdleConnections)
	c := &connector{options: options, upstream: u, transport: transport}
	c.current.Store(&identity{state: State{TenantID: testTenant, ConnectID: testCID}, ticketKey: pub})
	p := newProxy(c)
	t.Cleanup(p.responses.close)
	return p, key
}

func ticketFor(t *testing.T, key ed25519.PrivateKey, tenant, rid string) string {
	t.Helper()
	now := time.Now().Unix()
	ticket, err := proto.SignTicket(proto.Ticket{TenantID: tenant, ConnectID: testCID, RequestID: rid, IssuedAt: now, ExpiresAt: now + 300}, key)
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func TestProxyHeadersAndTicket(t *testing.T) {
	p, key := proxyFixture(t, Defaults(), func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "payload" || r.Method != "POST" ||
			r.URL.RequestURI() != "/base/v1/a%2Fb?query=%2F" ||
			r.Host != r.Context().Value(http.LocalAddrContextKey).(fmt.Stringer).String() ||
			r.Header.Get("Authorization") != "Bearer upstream-secret" {
			t.Error("upstream method, URI, Host, Authorization or body changed")
		}
		for header := range r.Header {
			if strings.HasPrefix(strings.ToLower(header), "x-tunnel-") || header == "X-Hop" {
				t.Errorf("unexpected upstream header %q", header)
			}
		}
		w.Header().Set("Connection", "X-Upstream-Hop")
		w.Header().Set("X-Upstream-Hop", "strip")
		w.Header().Set("X-Upstream-Header", "keep")
		w.Header().Set("Location", "/redirect-target")
		w.WriteHeader(http.StatusTemporaryRedirect)
		fmt.Fprint(w, "upstream body")
	})
	request := func(ticket string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/a%2Fb?query=%2F", strings.NewReader("payload"))
		req.Header.Set(proto.HeaderTicket, ticket)
		req.Header.Set("X-Tunnel-Extra", "strip")
		req.Header.Set("Connection", "X-Hop")
		req.Header.Set("X-Hop", "strip")
		req.Header.Set("Authorization", "Bearer upstream-secret")
		result := httptest.NewRecorder()
		p.ServeHTTP(result, req)
		return result
	}
	res := request(ticketFor(t, key, testTenant, "valid"))
	if res.Code != 307 || res.Body.String() != "upstream body" ||
		res.Header().Get("X-Upstream-Header") != "keep" || res.Header().Get("X-Upstream-Hop") != "" ||
		res.Header().Get(proto.HeaderResumable) != "1" {
		t.Fatalf("unexpected proxy response %d %v %q", res.Code, res.Header(), res.Body)
	}
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, ticket := range []string{ticketFor(t, other, testTenant, "invalid-signature"), ticketFor(t, key, "other-tenant", "wrong-tenant")} {
		res := request(ticket)
		if res.Code != 401 || res.Header().Get(proto.HeaderError) != proto.ErrTicketInvalid {
			t.Errorf("rejected ticket response = %d %s", res.Code, res.Body)
		}
	}
}

func TestProxyBlocksManagementPaths(t *testing.T) {
	for _, allow := range []bool{false, true} {
		options := Defaults()
		options.AllowManagementPaths = allow
		p, key := proxyFixture(t, options, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
		for _, path := range []string{"/api/pull", "/api/blobs/model", "/update_weights_from_disk", "/sleep", "/api/v1/../pull"} {
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.Header.Set(proto.HeaderTicket, ticketFor(t, key, testTenant, path))
			res := httptest.NewRecorder()
			p.ServeHTTP(res, req)
			if allow && res.Code != 204 || !allow && (res.Code != 403 || res.Header().Get(proto.HeaderError) != proto.ErrPathBlocked) {
				t.Errorf("allow=%v path=%s response=%d %s", allow, path, res.Code, res.Body)
			}
		}
	}
}

func TestProxyConcurrencyLimit(t *testing.T) {
	options := Defaults()
	options.MaxConcurrency, options.QueueTimeout = 1, 200*time.Millisecond
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	p, key := proxyFixture(t, options, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer func() { close(release); <-done }()
	request := func(rid string) *http.Request {
		req := httptest.NewRequest("GET", "/slow", nil)
		req.Header.Set(proto.HeaderTicket, ticketFor(t, key, testTenant, rid))
		return req
	}
	first := request("first")
	go func() { defer close(done); p.ServeHTTP(httptest.NewRecorder(), first) }()
	waitSignal(t, started)
	result := httptest.NewRecorder()
	p.ServeHTTP(result, request("second"))
	if result.Code != 429 || result.Header().Get("Retry-After") != "5" ||
		result.Header().Get(proto.HeaderError) != proto.ErrBusy {
		t.Fatalf("busy response = %d %v %s", result.Code, result.Header(), result.Body)
	}
}

func waitSignal(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for signal")
	}
}

func httpRequest(t *testing.T, client *http.Client, rawURL, method, ticket, offset string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, rawURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(proto.HeaderTicket, ticket)
	if offset != "" {
		req.Header.Set(proto.HeaderOffset, offset)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestResumeLiveTail(t *testing.T) {
	const chunkSize = 10
	full := bytes.Repeat([]byte("0123456789"), 20)
	p, key := proxyFixture(t, Defaults(), func(w http.ResponseWriter, r *http.Request) {
		for chunk := range 20 {
			w.Write(full[chunk*chunkSize : (chunk+1)*chunkSize])
			w.(http.Flusher).Flush()
			time.Sleep(20 * time.Millisecond)
		}
	})
	server := httptest.NewServer(p)
	defer server.Close()
	resp := httpRequest(t, server.Client(), server.URL+"/stream", "GET", ticketFor(t, key, testTenant, "stream"), "")
	prefix := make([]byte, 5*chunkSize)
	_, err := io.ReadFull(resp.Body, prefix)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	resumed := httpRequest(t, server.Client(), server.URL+proto.PathResume, "GET", ticketFor(t, key, testTenant, "stream"), fmt.Sprint(len(prefix)))
	defer resumed.Body.Close()
	tail, err := io.ReadAll(resumed.Body)
	if err != nil || resumed.StatusCode != 200 || resumed.Header.Get(proto.HeaderResumed) != "1" ||
		!bytes.Equal(append(prefix, tail...), full) {
		t.Fatalf("resume = HTTP %d %q, error %v", resumed.StatusCode, tail, err)
	}
}

func TestResumeExpiryCancelAndDetachedOverflow(t *testing.T) {
	for _, scenario := range []string{"expiry", "cancel", "per request limit", "total limit"} {
		t.Run(scenario, func(t *testing.T) {
			options := Defaults()
			if scenario == "expiry" {
				options.ResumeWindow = 60 * time.Millisecond
			}
			if scenario == "per request limit" {
				options.ResumeBuffer = 8
			}
			if scenario == "total limit" {
				options.ResumeBufferTotal = 8
			}
			overflow, cancelled := make(chan struct{}), make(chan struct{})
			p, key := proxyFixture(t, options, func(w http.ResponseWriter, r *http.Request) {
				defer close(cancelled)
				fmt.Fprint(w, "first")
				w.(http.Flusher).Flush()
				select {
				case <-overflow:
					fmt.Fprint(w, "second")
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				case <-r.Context().Done():
				}
			})
			server := httptest.NewServer(p)
			defer server.Close()
			ticket := ticketFor(t, key, testTenant, "stream")
			resp := httpRequest(t, server.Client(), server.URL+"/stream", "GET", ticket, "")
			if _, err := io.ReadFull(resp.Body, make([]byte, 5)); err != nil {
				resp.Body.Close()
				t.Fatal(err)
			}
			if scenario == "cancel" {
				defer resp.Body.Close()
				for i := 0; i < 2; i++ {
					result := httpRequest(t, server.Client(), server.URL+proto.PathCancel, "POST", ticket, "")
					result.Body.Close()
					if result.StatusCode != 204 {
						t.Fatalf("cancel HTTP %d", result.StatusCode)
					}
				}
			} else {
				resp.Body.Close()
			}
			if strings.HasSuffix(scenario, "limit") {
				waitForResponse(t, p.responses, "stream", func(e *response) bool { return e.attached == nil })
				close(overflow)
			}
			waitSignal(t, cancelled)
			result := httpRequest(t, server.Client(), server.URL+proto.PathResume, "GET", ticket, "5")
			defer result.Body.Close()
			if result.StatusCode != 410 || result.Header.Get(proto.HeaderError) != proto.ErrResumeUnavailable {
				t.Fatalf("resume HTTP %d, headers %v", result.StatusCode, result.Header)
			}
		})
	}
}

func TestAttachedResponseStreamsPastBufferLimit(t *testing.T) {
	options := Defaults()
	options.ResumeBuffer, options.ResumeBufferTotal = 10, 10
	full := bytes.Repeat([]byte("response"), 16<<10)
	p, key := proxyFixture(t, options, func(w http.ResponseWriter, r *http.Request) {
		w.Write(full)
	})
	res := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/large", nil)
	req.Header.Set(proto.HeaderTicket, ticketFor(t, key, testTenant, "large"))
	p.ServeHTTP(res, req)
	if res.Code != 200 || !bytes.Equal(res.Body.Bytes(), full) {
		t.Fatalf("attached HTTP %d, %d bytes", res.Code, res.Body.Len())
	}
}

func TestCompletedDetachedResponseCanResume(t *testing.T) {
	options := Defaults()
	options.ResumeWindow = 3 * time.Second
	release := make(chan struct{})
	p, key := proxyFixture(t, options, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Original-Header", "original")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, "first")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			fmt.Fprint(w, "second")
		case <-r.Context().Done():
		}
	})
	server := httptest.NewServer(p)
	defer server.Close()
	ticket := ticketFor(t, key, testTenant, "stream")
	resp := httpRequest(t, server.Client(), server.URL+"/stream", "GET", ticket, "")
	_, err := io.ReadFull(resp.Body, make([]byte, 5))
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	waitForResponse(t, p.responses, "stream", func(e *response) bool { return e.attached == nil })
	close(release)
	waitForResponse(t, p.responses, "stream", func(e *response) bool { return e.complete })

	rawURL := server.URL + proto.PathResume
	invalid := httpRequest(t, server.Client(), rawURL, "GET", ticket, "12")
	invalid.Body.Close()
	if invalid.StatusCode != http.StatusGone {
		t.Fatalf("out-of-range offset HTTP %d", invalid.StatusCode)
	}
	resumed := httpRequest(t, server.Client(), rawURL, "GET", ticket, "5")
	defer resumed.Body.Close()
	tail, err := io.ReadAll(resumed.Body)
	if err != nil || resumed.StatusCode != 200 || string(tail) != "second" ||
		resumed.Header.Get("X-Original-Header") != "" || resumed.Header.Get(proto.HeaderResumed) != "1" {
		t.Fatalf("resume HTTP %d, body %q, headers %v, error %v", resumed.StatusCode, tail, resumed.Header, err)
	}
}

func waitForResponse(t *testing.T, store *resumeStore, rid string, ready func(*response) bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		store.mu.Lock()
		e := store.entries[rid]
		ok := e != nil && ready(e)
		store.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("response did not reach expected state")
		}
		time.Sleep(time.Millisecond)
	}
}

// A disconnect can lose bytes already written on the connector's socket.
func TestCompletedResponseCanResumeFromBeforeLastWrite(t *testing.T) {
	p, key := proxyFixture(t, Defaults(), func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "prefix and tail")
	})
	server := httptest.NewServer(p)
	defer server.Close()
	ticket := ticketFor(t, key, testTenant, "stream")
	resp := httpRequest(t, server.Client(), server.URL+"/stream", "GET", ticket, "")
	_, err := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	resumed := httpRequest(t, server.Client(), server.URL+proto.PathResume, "GET", ticket, "6")
	defer resumed.Body.Close()
	tail, err := io.ReadAll(resumed.Body)
	if err != nil || resumed.StatusCode != 200 || string(tail) != " and tail" {
		t.Fatalf("resume HTTP %d, body %q, error %v", resumed.StatusCode, tail, err)
	}
}

func TestResumeBufferZeroedOnRelease(t *testing.T) {
	store := newResumeStore(50*time.Millisecond, 1024, 2048)
	defer store.close()
	a := store.begin("rid-zero", func() {})
	if a == nil {
		t.Fatal("begin returned nil")
	}
	payload := []byte("sensitive-inference-output-payload-1234567890")
	if !store.append(a.entry, payload) {
		t.Fatal("append failed")
	}
	// Alias the backing buffer before release to inspect memory after clear().
	store.mu.Lock()
	aliased := a.entry.buffer[:len(a.entry.buffer)]
	store.mu.Unlock()
	if !bytes.Equal(aliased, payload) {
		t.Fatalf("buffer = %q, want %q", aliased, payload)
	}
	store.cancel("rid-zero")
	store.active.Done()

	for i, b := range aliased {
		if b != 0 {
			t.Fatalf("backing buffer byte %d = 0x%02x, want 0x00 after release", i, b)
		}
	}
	store.mu.Lock()
	used := store.used
	store.mu.Unlock()
	if used != 0 {
		t.Fatalf("store.used = %d, want 0", used)
	}
}
