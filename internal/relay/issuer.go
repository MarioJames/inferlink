package relay

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"net/url"
	"strings"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
)

type certificateIssuer struct {
	ca                  *x509.Certificate
	caKey               *ecdsa.PrivateKey
	ticketKey           ed25519.PrivateKey
	caPEM, ticketPubPEM string
}

func loadIssuer(cfg Config) (*certificateIssuer, error) {
	caPEM := strings.ReplaceAll(cfg.CACert, `\n`, "\n")
	caKeyPEM := strings.ReplaceAll(cfg.CAKey, `\n`, "\n")
	pair, err := tls.X509KeyPair([]byte(caPEM), []byte(caKeyPEM))
	if err != nil {
		return nil, errors.New("invalid relay CA certificate or key")
	}
	ca, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || !ca.IsCA || ca.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, errors.New("invalid relay CA certificate or key")
	}
	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("relay CA key must be ECDSA P-256")
	}
	block, _ := pem.Decode([]byte(strings.ReplaceAll(cfg.TicketPrivateKey, `\n`, "\n")))
	if block == nil {
		return nil, errors.New("invalid relay ticket key PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	ticket, ok := parsed.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, errors.New("relay ticket key must be PKCS#8 Ed25519")
	}
	pub, err := x509.MarshalPKIXPublicKey(ticket.Public())
	if err != nil {
		return nil, err
	}
	return &certificateIssuer{
		ca: ca, caKey: key, ticketKey: ticket, caPEM: caPEM,
		ticketPubPEM: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub})),
	}, nil
}

func strictBase64(value string) ([]byte, bool) {
	der, err := base64.StdEncoding.DecodeString(value)
	return der, err == nil && len(der) != 0 && base64.StdEncoding.EncodeToString(der) == value
}

func parseCSR(der []byte) *x509.CertificateRequest {
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil || csr.CheckSignature() != nil {
		return nil
	}
	pub, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil
	}
	return csr
}

func (i *certificateIssuer) issue(id, owner, domain string, csr *x509.CertificateRequest) (proto.IssueResponse, error) {
	now := time.Now()
	var entropy [16]byte
	_, _ = rand.Read(entropy[:])
	serial := new(big.Int).SetBytes(entropy[:])
	if serial.Sign() == 0 {
		serial.SetInt64(1)
	}
	host := id + "." + domain
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: id},
		NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(proto.CertLifetime),
		DNSNames:    []string{host},
		URIs:        []*url.URL{{Scheme: "urn", Opaque: "inferlink:tenant:" + url.PathEscape(owner)}},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, i.ca, csr.PublicKey, i.caKey)
	if err != nil {
		return proto.IssueResponse{}, err
	}
	return proto.IssueResponse{
		Certificate:   string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		CACertificate: i.caPEM, TicketPublicKey: i.ticketPubPEM, Domain: host,
		Fingerprint: proto.Fingerprint(csr.RawSubjectPublicKeyInfo),
	}, nil
}
