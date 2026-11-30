package proto

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"flag"
	"math/big"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite testdata/vectors.json")

// Vectors pin the byte-level encodings the TypeScript callers must reproduce.
// Ed25519 is deterministic, so the same seed and payload give the same ticket.
type vectors struct {
	Ticket struct {
		SeedHex       string `json:"seedHex"`
		PrivateKeyPEM string `json:"privateKeyPem"` // PKCS#8, what INFERLINK_TICKET_PRIVATE_KEY holds
		PublicKeyPEM  string `json:"publicKeyPem"`  // SPKI
		Payload       Ticket `json:"payload"`
		PayloadJSON   string `json:"payloadJson"` // exact bytes: keys in order tid,cid,rid,iat,exp, no spaces
		Ticket        string `json:"ticket"`
	} `json:"ticket"`
	Pairing struct {
		TenantID  string `json:"tenantId"`
		ConnectID string `json:"connectId"`
		Secret    string `json:"secret"`
		Token     string `json:"token"`
		KeyHex    string `json:"keyHex"` // what the relay stores
		CSRBase64 string `json:"csrBase64"`
		Proof     string `json:"proof"`
	} `json:"pairing"`
	Fingerprint struct {
		SPKIBase64  string `json:"spkiBase64"`
		Fingerprint string `json:"fingerprint"`
	} `json:"fingerprint"`
	Messages struct {
		Connect string `json:"connect"`
		Renew   string `json:"renew"`
	} `json:"messages"`
}

func buildVectors(t *testing.T) vectors {
	var v vectors
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i)
	}
	key := ed25519.NewKeyFromSeed(seed)
	pkcs8, _ := x509.MarshalPKCS8PrivateKey(key)
	spki, _ := x509.MarshalPKIXPublicKey(key.Public())
	v.Ticket.SeedHex = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	v.Ticket.PrivateKeyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	v.Ticket.PublicKeyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: spki}))
	v.Ticket.Payload = Ticket{TenantID: "tenant_demo", ConnectID: "c7k2m9x4q1ta", RequestID: "8b0c6f2e-2f4c-4d6a-9a51-3c2d1e0f9a7b", IssuedAt: 1796000000, ExpiresAt: 1796000300}
	payload, _ := json.Marshal(v.Ticket.Payload)
	v.Ticket.PayloadJSON = string(payload)
	tk, err := SignTicket(v.Ticket.Payload, key)
	if err != nil {
		t.Fatal(err)
	}
	v.Ticket.Ticket = tk

	v.Pairing.TenantID = "tenant_demo"
	v.Pairing.ConnectID = "c7k2m9x4q1ta"
	v.Pairing.Secret = "q3Jk1Zx0Yw9Vt8Us7Rr6Qq5Pp4Oo3Nn2Mm1Ll0Kk9Jj"
	v.Pairing.Token = TokenPrefix + "." + base64.RawURLEncoding.EncodeToString([]byte(v.Pairing.TenantID)) + "." + v.Pairing.ConnectID + "." + v.Pairing.Secret
	v.Pairing.KeyHex = hexString(PairingKey(v.Pairing.Secret))
	csr := []byte("fixed-csr-bytes-for-the-vector")
	v.Pairing.CSRBase64 = base64.StdEncoding.EncodeToString(csr)
	v.Pairing.Proof = PairingProof(v.Pairing.Secret, csr)

	v.Fingerprint.SPKIBase64 = base64.StdEncoding.EncodeToString(spki)
	v.Fingerprint.Fingerprint = Fingerprint(spki)

	v.Messages.Connect = string(ConnectMessage("c7k2m9x4q1ta", "0123456789abcdef0123456789abcdef", 1796000000))
	v.Messages.Renew = string(RenewMessage("c7k2m9x4q1ta", 1796000000, csr))
	return v
}

func hexString(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, c := range b {
		out[i*2], out[i*2+1] = digits[c>>4], digits[c&15]
	}
	return string(out)
}

func TestVectors(t *testing.T) {
	got := buildVectors(t)
	data, _ := json.MarshalIndent(got, "", "  ")
	data = append(data, '\n')
	if *update {
		if err := os.WriteFile("testdata/vectors.json", data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(data) {
		t.Fatal("testdata/vectors.json is stale; run go test ./internal/proto -run TestVectors -update")
	}
}

func TestTicketVerify(t *testing.T) {
	v := buildVectors(t)
	block, _ := pem.Decode([]byte(v.Ticket.PublicKeyPEM))
	pubAny, _ := x509.ParsePKIXPublicKey(block.Bytes)
	pub := pubAny.(ed25519.PublicKey)
	now := time.Unix(1796000100, 0)

	if _, err := VerifyTicket(v.Ticket.Ticket, pub, "tenant_demo", "c7k2m9x4q1ta", now); err != nil {
		t.Fatalf("valid ticket rejected: %v", err)
	}
	for name, c := range map[string]struct {
		raw, tenant, cid string
		now              time.Time
	}{
		"other tenant": {v.Ticket.Ticket, "tenant_other", "c7k2m9x4q1ta", now},
		"other tunnel": {v.Ticket.Ticket, "tenant_demo", "aaaaaaaaaaaa", now},
		"expired":      {v.Ticket.Ticket, "tenant_demo", "c7k2m9x4q1ta", time.Unix(1796000300+121, 0)},
		"future":       {v.Ticket.Ticket, "tenant_demo", "c7k2m9x4q1ta", time.Unix(1796000000-121, 0)},
		"tampered":     {strings.Replace(v.Ticket.Ticket, "v1.e", "v1.f", 1), "tenant_demo", "c7k2m9x4q1ta", now},
		"garbage":      {"v2.x.y", "tenant_demo", "c7k2m9x4q1ta", now},
	} {
		if _, err := VerifyTicket(c.raw, pub, c.tenant, c.cid, c.now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestToken(t *testing.T) {
	v := buildVectors(t)
	tok, err := ParseToken(v.Pairing.Token)
	if err != nil || tok.TenantID != "tenant_demo" || tok.ConnectID != "c7k2m9x4q1ta" || tok.Secret != v.Pairing.Secret {
		t.Fatalf("parse: %+v %v", tok, err)
	}
	if _, err := ParseToken("tw1.x.short.y"); err == nil {
		t.Fatal("bad token accepted")
	}
}

// testCA issues tunnel certificates the way the relay does.
func testCA(t *testing.T) (*x509.Certificate, *ecdsa.PrivateKey) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test tunnel CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	cert, _ := x509.ParseCertificate(der)
	return cert, key
}

func TestTunnelCert(t *testing.T) {
	ca, caKey := testCA(t)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tenant, _ := url.Parse(TenantURIPrefix + "tenant_demo")
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "c7k2m9x4q1ta"},
		DNSNames: []string{"c7k2m9x4q1ta.tunnel.example"}, URIs: []*url.URL{tenant},
		NotBefore: time.Now().Add(-5 * time.Minute), NotAfter: time.Now().Add(CertLifetime),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		KeyUsage:    x509.KeyUsageDigitalSignature,
	}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, ca, &leafKey.PublicKey, caKey)
	leaf, _ := x509.ParseCertificate(der)
	roots := x509.NewCertPool()
	roots.AddCert(ca)

	id, err := VerifyTunnelCert(leaf, roots, "tunnel.example", time.Now())
	if err != nil || id.ConnectID != "c7k2m9x4q1ta" || id.TenantID != "tenant_demo" {
		t.Fatalf("verify: %+v %v", id, err)
	}
	if _, err := VerifyTunnelCert(leaf, roots, "other.example", time.Now()); err == nil {
		t.Fatal("wrong domain accepted")
	}
	if _, err := VerifyTunnelCert(leaf, x509.NewCertPool(), "tunnel.example", time.Now()); err == nil {
		t.Fatal("unknown CA accepted")
	}

	msg := ConnectMessage(id.ConnectID, "0123456789abcdef0123456789abcdef", time.Now().Unix())
	sig, _ := SignECDSA(leafKey, msg)
	if err := VerifyECDSA(leaf, msg, sig); err != nil {
		t.Fatal(err)
	}
	if err := VerifyECDSA(leaf, append(msg, 'x'), sig); err == nil {
		t.Fatal("tampered message accepted")
	}
}
