// Command fixturegen writes testdata/tls-fixture.json: a test CA and a tunnel
// leaf certificate for the TypeScript callers' tests (they cannot mint X.509
// certificates with node:crypto). Test material only; regenerate with
//
//	go run ./internal/proto/fixturegen > internal/proto/testdata/tls-fixture.json
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/url"
	"os"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
)

func main() {
	const domain, cid, tenant = "tunnel.test", "c7k2m9x4q1ta", "tenant_demo"
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test Tunnel CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(20, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, _ := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	ca, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	uri, _ := url.Parse(proto.TenantURIPrefix + tenant)
	leafTpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: cid},
		DNSNames: []string{cid + "." + domain}, URIs: []*url.URL{uri},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(20, 0, 0),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		KeyUsage:    x509.KeyUsageDigitalSignature,
	}
	leafDER, _ := x509.CreateCertificate(rand.Reader, leafTpl, ca, &leafKey.PublicKey, caKey)
	caKeyDER, _ := x509.MarshalPKCS8PrivateKey(caKey)
	leafKeyDER, _ := x509.MarshalPKCS8PrivateKey(leafKey)
	spki, _ := x509.MarshalPKIXPublicKey(&leafKey.PublicKey)
	p := func(kind string, der []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]string{
		"domain": domain, "connectId": cid, "tenantId": tenant,
		"caCertificate": p("CERTIFICATE", caDER), "caPrivateKey": p("PRIVATE KEY", caKeyDER),
		"leafCertificate": p("CERTIFICATE", leafDER), "leafPrivateKey": p("PRIVATE KEY", leafKeyDER),
		"leafFingerprint": proto.Fingerprint(spki),
	})
}
