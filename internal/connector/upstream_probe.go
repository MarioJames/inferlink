package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const (
	upstreamProbeTimeout   = 5 * time.Second
	upstreamProbeMaxBody   = 4 << 20
	upstreamProbeMaxModels = 50
)

// UpstreamProbe captures structured health details for a tunnel's local
// inference upstream (e.g. vLLM, SGLang, Ollama, LM Studio).
type UpstreamProbe struct {
	State     string   `json:"state"`
	Reason    string   `json:"reason,omitempty"`
	Engine    string   `json:"engine,omitempty"`
	Models    []string `json:"models,omitempty"`
	LatencyMs int64    `json:"latencyMs,omitempty"`
	Endpoint  string   `json:"endpoint,omitempty"`
	Status    int      `json:"status,omitempty"`
	Detail    string   `json:"detail"`
	CheckedAt string   `json:"checkedAt"`
}

type upstreamModelEntry struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Model   string `json:"model"`
	OwnedBy string `json:"owned_by"`
}

type upstreamProbePayload struct {
	Data   []upstreamModelEntry `json:"data"`
	Models []upstreamModelEntry `json:"models"`
}

// ProbeUpstreamDetailed probes an upstream inference endpoint and classifies
// its state, engine, loaded models, and latency. Request and response bodies
// and credentials are never logged or persisted.
func ProbeUpstreamDetailed(ctx context.Context, transport *http.Transport, upstream *url.URL) (p UpstreamProbe) {
	start := time.Now()
	p.CheckedAt = time.Now().Format(time.RFC3339)
	defer func() {
		p.LatencyMs = time.Since(start).Milliseconds()
		p.CheckedAt = time.Now().Format(time.RFC3339)
	}()

	if upstream == nil || upstream.Hostname() == "" ||
		(upstream.Scheme != "http" && upstream.Scheme != "https") {
		p.State, p.Reason = "error", "invalid_url"
		p.Detail = "上游 URL 无效（无法发起探测）"
		return p
	}
	if transport == nil {
		transport = &http.Transport{Proxy: nil, DisableCompression: true}
	}

	display := *upstream
	display.RawQuery, display.ForceQuery, display.Fragment = "", false, ""

	probeCtx, cancel := context.WithTimeout(ctx, upstreamProbeTimeout)
	defer cancel()

	path := "/v1/models"
	for {
		p.Endpoint = path
		target := appendPath(upstream, path, path)
		req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, target.String(), nil)
		if err != nil {
			p.State, p.Reason = "error", "invalid_url"
			p.Detail = fmt.Sprintf("%s：无法创建探测请求", display.String())
			return p
		}
		resp, err := transport.RoundTrip(req)
		if err != nil {
			classifyProbeError(&p, display, err)
			return p
		}
		p.Status = resp.StatusCode

		if resp.StatusCode == http.StatusNotFound && path == "/v1/models" {
			resp.Body.Close()
			path = "/api/tags"
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			applyReadyPayload(&p, display.String(), path, resp.Body)
			resp.Body.Close()
			p.State, p.Reason = "ready", "ok"
			return p
		}
		resp.Body.Close()

		host := probeHost(display)
		switch resp.StatusCode {
		case http.StatusBadGateway, http.StatusServiceUnavailable:
			p.State = "starting"
			p.Reason = fmt.Sprintf("http_%d", resp.StatusCode)
			p.Detail = fmt.Sprintf("%s 返回 HTTP %d（推理服务可能正在启动或加载模型）", host, resp.StatusCode)
		case http.StatusUnauthorized, http.StatusForbidden:
			p.State = "auth_required"
			p.Reason = fmt.Sprintf("http_%d", resp.StatusCode)
			p.Detail = fmt.Sprintf("%s 服务在线，但探活需要上游 API Key（HTTP %d）", host, resp.StatusCode)
		default:
			p.State, p.Reason = "error", "http_status"
			p.Detail = fmt.Sprintf("%s：GET %s %d", display.String(), path, resp.StatusCode)
		}
		return p
	}
}

func probeHost(display url.URL) string {
	if display.Host != "" {
		return display.Host
	}
	return display.String()
}

func classifyProbeError(p *UpstreamProbe, display url.URL, err error) {
	host := probeHost(display)
	message := strings.ToLower(err.Error())
	refused := errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(message, "connection refused")
	timedOut := isProbeTimeout(err)
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	switch {
	case refused:
		p.State, p.Reason = "unreachable", "connection_refused"
		p.Detail = fmt.Sprintf("%s 端口无监听（推理服务未启动或已退出）", host)
	case timedOut:
		p.State, p.Reason = "starting", "timeout"
		p.Detail = fmt.Sprintf("%s 请求超时（推理服务可能正在加载模型或过载）", host)
	default:
		p.State, p.Reason = "unreachable", "network_error"
		p.Detail = fmt.Sprintf("%s：%s", display.String(), err)
	}
}

func isProbeTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func applyReadyPayload(p *UpstreamProbe, display, path string, body io.Reader) {
	var payload upstreamProbePayload
	err := json.NewDecoder(io.LimitReader(body, upstreamProbeMaxBody)).Decode(&payload)
	haveList := err == nil && (path == "/api/tags" || payload.Models != nil || payload.Data != nil)

	switch {
	case path == "/api/tags" || (err == nil && payload.Models != nil):
		p.Engine = "ollama"
		if err == nil {
			p.Models = collectUpstreamModels(payload.Models, func(entry upstreamModelEntry) string {
				if entry.Name != "" {
					return entry.Name
				}
				return entry.Model
			})
		}
	case err == nil && payload.Data != nil:
		p.Models = collectUpstreamModels(payload.Data, func(entry upstreamModelEntry) string {
			return entry.ID
		})
		p.Engine = inferOpenAIEngine(payload.Data)
	default:
		p.Engine = "unknown"
	}

	p.Detail = fmt.Sprintf("%s  GET %s %d", display, path, p.Status)
	if haveList {
		p.Detail += fmt.Sprintf("（%d 个模型）", len(p.Models))
	}
}

func collectUpstreamModels(entries []upstreamModelEntry, pick func(upstreamModelEntry) string) []string {
	seen := make(map[string]struct{}, len(entries))
	models := make([]string, 0, min(len(entries), upstreamProbeMaxModels))
	for _, entry := range entries {
		name := strings.TrimSpace(pick(entry))
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		models = append(models, name)
		if len(models) >= upstreamProbeMaxModels {
			break
		}
	}
	return models
}

func inferOpenAIEngine(entries []upstreamModelEntry) string {
	for _, entry := range entries {
		switch strings.ToLower(strings.TrimSpace(entry.OwnedBy)) {
		case "vllm":
			return "vllm"
		case "sglang":
			return "sglang"
		case "lmstudio", "lm-studio":
			return "lmstudio"
		}
	}
	return "openai_compatible"
}
