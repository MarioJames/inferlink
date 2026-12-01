// Package proto holds the wire contract shared by the relay and the connector:
// header and path names, error codes, the call ticket, the connect signature,
// the pairing messages and the tunnel certificate rules. CONTRACT.md is the
// prose version; testdata/vectors.json pins the wire encodings.
package proto

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

// ConnectID is the tunnel id: 12 lowercase letters or digits. It is the first
// DNS label of the tunnel hostname, so it must stay DNS-safe.
var ConnectIDPattern = regexp.MustCompile(`^[a-z0-9]{12}$`)

// Relay public listener (reached by connectors, possibly through an L7 ingress).
const (
	PathConnect = "/v1/connect"
	PathPair    = "/v1/pair"
	PathRenew   = "/v1/renew"
	PathUnpair  = "/v1/unpair"
	PathHealth  = "/healthz"

	// WebSocket subprotocol of PathConnect. The socket carries one yamux
	// session; the relay is the yamux client (it opens streams) and the
	// connector is the yamux server (it accepts them).
	WebSocketSubprotocol = "inferlink.v1"
)

// Headers of the PathConnect upgrade request.
const (
	HeaderConnectCert      = "X-Tunnel-Cert"      // base64 (std) DER of the connector leaf certificate
	HeaderConnectInstance  = "X-Tunnel-Instance"  // 32 lowercase hex chars, random per connector process
	HeaderConnectTimestamp = "X-Tunnel-Timestamp" // unix seconds
	HeaderConnectSignature = "X-Tunnel-Signature" // base64 (std) ECDSA-SHA256 ASN.1 signature, see ConnectMessage
)

// PathTunnels is the relay management API collection.
const PathTunnels = "/v1/tunnels"

// Headers on the relay-to-connector TLS stream.
const (
	HeaderTicket = "X-Tunnel-Ticket" // see Ticket
	HeaderOffset = "X-Tunnel-Offset" // resume: response body bytes already received

	// Response headers set by the connector.
	HeaderResumable = "X-Tunnel-Resumable" // "1" on every proxied response; resume is possible
	HeaderResumed   = "X-Tunnel-Resumed"   // "1" on a resume response
	HeaderError     = "X-Tunnel-Error"     // error code when the connector itself answered
)

// Connector control paths. They are answered by the connector and never
// forwarded upstream.
const (
	PathResume = "/.tunnel/v1/resume" // GET, ticket of the original request + HeaderOffset
	PathCancel = "/.tunnel/v1/cancel" // POST, ticket of the original request
)

// Error codes. Every JSON error body is {"error":{"code":"…","message":"…"}}.
const (
	// Relay, PathConnect.
	ErrCertInvalid      = "CERT_INVALID"      // 401: chain, validity or SAN rejected
	ErrSignatureInvalid = "SIGNATURE_INVALID" // 401
	ErrClockSkew        = "CLOCK_SKEW"        // 401: timestamp more than MaxClockSkew away
	ErrRevoked          = "REVOKED"           // 401: tunnel deleted; the connector must stop
	ErrConflict         = "CONFLICT"          // 409: another connector instance holds this connectId

	// Relay, PathPair / PathRenew / internal API.
	ErrUnauthorized = "UNAUTHORIZED"        // 401: bad API token
	ErrBadRequest   = "BAD_REQUEST"         // 400
	ErrUnavailable  = "SERVICE_UNAVAILABLE" // 503: Redis or tunnel unavailable

	// Pairing and renewal.
	ErrPairingInvalid = "PAIRING_INVALID" // 401: unknown tunnel, wrong proof
	ErrPairingExpired = "PAIRING_EXPIRED" // 401: code expired or already used
	ErrTunnelNotFound = "TUNNEL_NOT_FOUND"

	// Connector data plane.
	ErrTicketInvalid       = "TICKET_INVALID"       // 401
	ErrPathBlocked         = "PATH_BLOCKED"         // 403
	ErrBusy                = "BUSY"                 // 429 + Retry-After
	ErrUpstreamUnreachable = "UPSTREAM_UNREACHABLE" // 502
	ErrResumeUnavailable   = "RESUME_UNAVAILABLE"   // 410
)

// ErrorBody is the JSON error envelope used by every component.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// WriteError writes the JSON error envelope and sets HeaderError.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(HeaderError, code)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(ErrorBody{Error: ErrorDetail{Code: code, Message: message}})
}

type StatusResponse struct {
	Tunnels map[string]TunnelStatus `json:"tunnels"`
}

type TunnelStatus struct {
	Paired      bool   `json:"paired"`
	Online      bool   `json:"online"`
	Sessions    int    `json:"sessions"`
	ConnectedAt string `json:"connectedAt,omitempty"` // RFC 3339, earliest live session
}

// EndToEndHeaders removes hop-by-hop headers and, for requests, tunnel control headers.
func EndToEndHeaders(src http.Header, request bool) http.Header {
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
	}
	return dst
}
