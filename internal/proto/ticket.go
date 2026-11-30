package proto

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Ticket authorizes one call from the platform runtime or Admin to one connector. It is
// sent in HeaderTicket as
//
//	v1.<base64url(payload JSON)>.<base64url(ed25519 signature)>
//
// base64url without padding; the signature covers the ASCII bytes
// "v1.<base64url(payload JSON)>". The payload JSON is produced by the signer
// and verified byte for byte, so field order does not matter to the verifier.
type Ticket struct {
	TenantID  string `json:"tid"`
	ConnectID string `json:"cid"`
	RequestID string `json:"rid"` // also the resume and cancel key
	IssuedAt  int64  `json:"iat"` // unix seconds
	ExpiresAt int64  `json:"exp"` // unix seconds
}

const (
	TicketPrefix = "v1."
	// MaxTicketLifetime bounds exp-iat. Signers use 300 seconds.
	MaxTicketLifetime = 300 * time.Second
	// MaxClockSkew is tolerated on every timestamp check (tickets, connect).
	MaxClockSkew = 120 * time.Second
	// MaxRequestIDLength bounds rid.
	MaxRequestIDLength = 64
)

var b64url = base64.RawURLEncoding

// SignTicket encodes and signs t. Used by tests, devtools and the TypeScript
// vectors; production signers live in the platform runtime and Admin.
func SignTicket(t Ticket, key ed25519.PrivateKey) (string, error) {
	payload, err := json.Marshal(t)
	if err != nil {
		return "", err
	}
	signed := TicketPrefix + b64url.EncodeToString(payload)
	return signed + "." + b64url.EncodeToString(ed25519.Sign(key, []byte(signed))), nil
}

// VerifyTicket checks the signature, the lifetime and the binding to this
// connector. tenantID and connectID are the connector's own (from its
// certificate).
func VerifyTicket(raw string, pub ed25519.PublicKey, tenantID, connectID string, now time.Time) (Ticket, error) {
	var t Ticket
	if !strings.HasPrefix(raw, TicketPrefix) {
		return t, errors.New("ticket: bad prefix")
	}
	parts := strings.Split(raw[len(TicketPrefix):], ".")
	if len(parts) != 2 {
		return t, errors.New("ticket: bad format")
	}
	sig, err := b64url.DecodeString(parts[1])
	if err != nil || len(sig) != ed25519.SignatureSize {
		return t, errors.New("ticket: bad signature encoding")
	}
	if !ed25519.Verify(pub, []byte(TicketPrefix+parts[0]), sig) {
		return t, errors.New("ticket: signature mismatch")
	}
	payload, err := b64url.DecodeString(parts[0])
	if err != nil {
		return t, errors.New("ticket: bad payload encoding")
	}
	if err := json.Unmarshal(payload, &t); err != nil {
		return t, errors.New("ticket: bad payload")
	}
	switch {
	case t.TenantID == "" || t.TenantID != tenantID:
		return t, errors.New("ticket: tenant mismatch")
	case t.ConnectID != connectID:
		return t, errors.New("ticket: tunnel mismatch")
	case t.RequestID == "" || len(t.RequestID) > MaxRequestIDLength:
		return t, errors.New("ticket: bad request id")
	case t.ExpiresAt <= t.IssuedAt || time.Duration(t.ExpiresAt-t.IssuedAt)*time.Second > MaxTicketLifetime:
		return t, errors.New("ticket: bad lifetime")
	case now.Unix() > t.ExpiresAt+int64(MaxClockSkew/time.Second):
		return t, errors.New("ticket: expired")
	case now.Unix() < t.IssuedAt-int64(MaxClockSkew/time.Second):
		return t, errors.New("ticket: issued in the future")
	}
	return t, nil
}
