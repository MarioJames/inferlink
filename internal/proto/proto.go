// Package proto holds the wire contract shared by the relay and the connector:
// header and path names, error codes, the call ticket, the connect signature,
// the pairing messages and the tunnel certificate rules. CONTRACT.md is the
// prose version; the TypeScript callers (platform runtime, Admin) implement the same
// rules and are checked against testdata/vectors.json.
package proto

import (
	"encoding/json"
	"net/http"
	"regexp"
)

// ConnectID is the tunnel id: 12 lowercase letters or digits. It is the first
// DNS label of the tunnel hostname, so it must stay DNS-safe.
var ConnectIDPattern = regexp.MustCompile(`^[a-z0-9]{12}$`)

// Relay public listener (reached by connectors, possibly through an L7 ingress).
const (
	PathConnect = "/v1/connect"
	PathPair    = "/v1/pair"
	PathRenew   = "/v1/renew"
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

// Relay internal HTTP API (cluster only; Authorization: Bearer <service token>).
const (
	PathInternalStatus = "/internal/v1/status" // GET ?id=<cid>&id=<cid>
	PathInternalRevoke = "/internal/v1/revoke" // POST RevokeRequest
)

// Admin internal endpoints the relay forwards PathPair and PathRenew to
// (Authorization: Bearer <service token>). Same request and response bodies.
const (
	AdminPathPair  = "/api/internal/model-tunnel/pair"
	AdminPathRenew = "/api/internal/model-tunnel/renew"
)

// Headers on requests from the platform runtime (or Admin) to the connector, inside the
// end-to-end TLS session.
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
	ErrUnauthorized = "UNAUTHORIZED"        // 401: bad service token
	ErrBadRequest   = "BAD_REQUEST"         // 400
	ErrUnavailable  = "SERVICE_UNAVAILABLE" // 502/503: Admin or Redis unreachable

	// Admin, pairing (returned through the relay).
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

// RevokeRequest is the body of PathInternalRevoke.
type RevokeRequest struct {
	ConnectID  string `json:"connectId"`
	TTLSeconds int    `json:"ttlSeconds"` // how long the relay refuses the id; use the remaining cert lifetime
}

// StatusResponse is the body of PathInternalStatus.
type StatusResponse struct {
	Tunnels map[string]TunnelStatus `json:"tunnels"`
}

type TunnelStatus struct {
	Online      bool   `json:"online"`
	Sessions    int    `json:"sessions"`
	ConnectedAt string `json:"connectedAt,omitempty"` // RFC 3339, earliest live session
}
