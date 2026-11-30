package connector

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
)

type proxy struct {
	connector *connector
	gate      chan struct{}
	responses *resumeStore
}

func newProxy(c *connector) *proxy {
	return &proxy{
		connector: c, gate: make(chan struct{}, c.options.MaxConcurrency),
		responses: newResumeStore(c.options.ResumeWindow, c.options.ResumeBuffer, c.options.ResumeBufferTotal),
	}
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := p.connector.current.Load()
	ticket, err := proto.VerifyTicket(r.Header.Get(proto.HeaderTicket), id.ticketKey, id.state.TenantID, id.state.ConnectID, time.Now())
	if err != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrTicketInvalid, "票据无效")
		return
	}
	switch r.URL.Path {
	case proto.PathResume:
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		p.resume(w, r, ticket.RequestID)
		return
	case proto.PathCancel:
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		p.responses.cancel(ticket.RequestID)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if !strings.HasPrefix(r.URL.Path, "/") {
		proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "请求路径无效")
		return
	}
	target := appendPath(p.connector.upstream, r.URL.Path, r.URL.EscapedPath())
	if !p.connector.options.AllowAdminPaths && (blockedPath(r.URL.Path) || blockedPath(target.Path)) {
		proto.WriteError(w, http.StatusForbidden, proto.ErrPathBlocked, "禁止访问上游管理路径")
		return
	}
	if !p.acquire(r.Context()) {
		if r.Context().Err() == nil {
			w.Header().Set("Retry-After", "5")
			proto.WriteError(w, http.StatusTooManyRequests, proto.ErrBusy, "上游并发已满")
		}
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	entry := p.responses.begin(ticket.RequestID, cancel)
	if entry == nil {
		cancel()
		<-p.gate
		proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "请求 ID 已在使用")
		return
	}
	defer p.responses.detach(entry)

	if target.RawQuery != "" && r.URL.RawQuery != "" {
		target.RawQuery += "&" + r.URL.RawQuery
	} else if r.URL.RawQuery != "" {
		target.RawQuery = r.URL.RawQuery
	}
	target.ForceQuery = target.ForceQuery || r.URL.ForceQuery

	out := r.Clone(ctx)
	out.URL, out.Host, out.RequestURI = target, target.Host, ""
	out.Header = endToEndHeaders(r.Header, true)
	out.TransferEncoding, out.Trailer, out.Close = nil, nil, false

	resp, err := p.connector.transport.RoundTrip(out)
	if err != nil {
		p.responses.discard(entry.entry)
		p.responses.active.Done()
		<-p.gate
		proto.WriteError(w, http.StatusBadGateway, proto.ErrUpstreamUnreachable, "无法读取上游响应")
		return
	}
	// The producer owns the concurrency slot for the entire upstream request.
	go p.readBody(entry.entry, resp.Body)
	for key, values := range endToEndHeaders(resp.Header, false) {
		w.Header()[key] = values
	}
	w.Header().Set(proto.HeaderResumable, "1")
	writeResponse(w, r, resp.StatusCode, p.responses, entry)
}

func (p *proxy) acquire(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case p.gate <- struct{}{}:
		return true
	default:
	}
	timer := time.NewTimer(p.connector.options.QueueTimeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return false
	case p.gate <- struct{}{}:
		return true
	}
}

func (p *proxy) readBody(entry *response, body io.ReadCloser) {
	defer p.responses.active.Done()
	defer func() { <-p.gate }()
	defer body.Close()
	buf := make([]byte, 32<<10)
	for {
		n, err := body.Read(buf)
		if n > 0 && !p.responses.append(entry, buf[:n]) {
			return
		}
		if err != nil {
			p.responses.complete(entry, err == io.EOF)
			return
		}
	}
}

func (p *proxy) resume(w http.ResponseWriter, r *http.Request, rid string) {
	offset, err := strconv.ParseInt(r.Header.Get(proto.HeaderOffset), 10, 64)
	var entry *attachment
	if err == nil && offset >= 0 {
		entry = p.responses.attach(rid, offset)
	}
	if entry == nil {
		proto.WriteError(w, http.StatusGone, proto.ErrResumeUnavailable, "响应无法续传")
		return
	}
	defer p.responses.detach(entry)
	w.Header().Set(proto.HeaderResumed, "1")
	writeResponse(w, r, http.StatusOK, p.responses, entry)
}

func writeResponse(w http.ResponseWriter, r *http.Request, status int, store *resumeStore, entry *attachment) {
	w.WriteHeader(status)
	rc := http.NewResponseController(w)
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	for {
		data, done, failed := store.next(entry, r.Context())
		if failed {
			panic(http.ErrAbortHandler)
		}
		if done || len(data) == 0 {
			return
		}
		if _, err := w.Write(data); err != nil {
			return
		}
		if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return
		}
		store.advance(entry, len(data))
	}
}

func methodNotAllowed(w http.ResponseWriter, method string) {
	w.Header().Set("Allow", method)
	proto.WriteError(w, http.StatusMethodNotAllowed, proto.ErrBadRequest, "请求方法无效")
}

func blockedPath(raw string) bool {
	value := path.Clean(raw)
	switch value {
	case "/api/pull", "/api/push", "/api/delete", "/api/create", "/api/copy", "/api/blobs",
		"/flush_cache", "/start_profile", "/stop_profile", "/sleep", "/wake_up", "/reset_prefix_cache", "/collective_rpc":
		return true
	}
	return strings.HasPrefix(raw, "/api/blobs/") || strings.HasPrefix(raw, "/update_weights") ||
		strings.HasPrefix(value, "/api/blobs/") || strings.HasPrefix(value, "/update_weights")
}

func endToEndHeaders(src http.Header, request bool) http.Header {
	dst := src.Clone()
	for _, field := range src.Values("Connection") {
		for _, name := range strings.Split(field, ",") {
			dst.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
		"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		dst.Del(name)
	}
	if request {
		for name := range dst {
			if strings.HasPrefix(strings.ToLower(name), "x-tunnel-") {
				delete(dst, name)
			}
		}
		// A nil value preserves the absence of a caller User-Agent on the wire.
		if _, exists := dst["User-Agent"]; !exists {
			dst["User-Agent"] = nil
		}
	}
	return dst
}
