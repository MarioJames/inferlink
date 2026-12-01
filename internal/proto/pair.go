package proto

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
)

// Pairing code, passed to the connector as --token:
//
//	tw1.<base64url(tenantId)>.<connectId>.<secret>
//
// secret is 32 random bytes, base64url without padding (43 chars). The
// connector never sends the secret: it proves it with
//
//	proof = base64(std) HMAC-SHA256(key = SHA-256(ASCII secret), msg = CSR DER)
//
// The relay stores only hex(SHA-256(ASCII secret)) with an expiry (30 minutes),
// clears it after one successful pairing, and recomputes the HMAC.
const TokenPrefix = "tw1"

type PairingToken struct {
	TenantID  string
	ConnectID string
	Secret    string
}

func ParseToken(raw string) (PairingToken, error) {
	parts := strings.Split(strings.TrimSpace(raw), ".")
	if len(parts) != 4 || parts[0] != TokenPrefix {
		return PairingToken{}, errors.New("token: want tw1.<tenant>.<connectId>.<secret>")
	}
	tenant, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(tenant) == 0 {
		return PairingToken{}, errors.New("token: bad tenant")
	}
	if !ConnectIDPattern.MatchString(parts[2]) {
		return PairingToken{}, errors.New("token: bad connectId")
	}
	if len(parts[3]) < 32 {
		return PairingToken{}, errors.New("token: bad secret")
	}
	return PairingToken{TenantID: string(tenant), ConnectID: parts[2], Secret: parts[3]}, nil
}

// PairingKey is SHA-256(ASCII secret): the HMAC key, and what The relay stores (hex).
func PairingKey(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// PairingProof = base64(std) HMAC-SHA256(PairingKey(secret), csrDER).
func PairingProof(secret string, csrDER []byte) string {
	mac := hmac.New(sha256.New, PairingKey(secret))
	mac.Write(csrDER)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// PairRequest: connector → relay PathPair.
type PairRequest struct {
	TenantID  string `json:"tenantId"`
	ConnectID string `json:"connectId"`
	CSR       string `json:"csr"`   // base64 (std) PKCS#10 DER, ECDSA P-256
	Proof     string `json:"proof"` // PairingProof
}

// RenewRequest: connector → relay PathRenew.
type RenewRequest struct {
	Certificate string `json:"certificate"` // base64 (std) DER of the current leaf
	CSR         string `json:"csr"`         // base64 (std) PKCS#10 DER, same key as the current leaf
	Timestamp   int64  `json:"timestamp"`
	Signature   string `json:"signature"` // base64 (std) ECDSA over RenewMessage, current key
}

// UnpairRequest: connector → relay PathUnpair.
type UnpairRequest struct {
	Certificate string `json:"certificate"` // base64 (std) DER of the current leaf
	Timestamp   int64  `json:"timestamp"`
	Signature   string `json:"signature"` // base64 (std) ECDSA over UnpairMessage, current key
}

// IssueResponse answers both PairRequest and RenewRequest.
type IssueResponse struct {
	Certificate     string `json:"certificate"`     // PEM leaf
	CACertificate   string `json:"caCertificate"`   // PEM tunnel CA
	TicketPublicKey string `json:"ticketPublicKey"` // PEM SPKI Ed25519, verifies Ticket
	Domain          string `json:"domain"`          // "<connectId>.<INFERLINK_DOMAIN>"
	Fingerprint     string `json:"fingerprint"`     // Fingerprint of the key
}
