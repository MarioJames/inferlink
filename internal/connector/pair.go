package connector

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/MarioJames/inferlink/internal/i18n"
	"github.com/MarioJames/inferlink/internal/proto"
)

type failure struct {
	error
	code int
}

func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var classified failure
	if errors.As(err, &classified) {
		return classified.code
	}
	return 1
}

func retryable(err error) error {
	return failure{err, 75}
}

type relayError struct {
	status int
	code   string
}

func (e *relayError) Error() string {
	return i18n.T("pair.relay_http", e.status, e.code)
}

func readRelayError(resp *http.Response) *relayError {
	var envelope proto.ErrorBody
	_ = json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&envelope)
	// Only include known codes in logs. The response may come from a proxy.
	var code string
	switch envelope.Error.Code {
	case proto.ErrCertInvalid, proto.ErrSignatureInvalid, proto.ErrClockSkew, proto.ErrRevoked,
		proto.ErrConflict, proto.ErrUnauthorized, proto.ErrBadRequest, proto.ErrUnavailable,
		proto.ErrPairingInvalid, proto.ErrPairingExpired, proto.ErrTunnelNotFound:
		code = envelope.Error.Code
	default:
		code = "UNKNOWN"
	}
	return &relayError{status: resp.StatusCode, code: code}
}

func clientTLS(caFile string, extraRoots bool) (*tls.Config, error) {
	cfg := &tls.Config{}
	if caFile == "" {
		return cfg, nil
	}
	roots := x509.NewCertPool()
	if extraRoots {
		if system, err := x509.SystemCertPool(); err == nil {
			roots = system
		}
	}
	data, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	if !roots.AppendCertsFromPEM(data) {
		return nil, i18n.Errorf("pair.no_ca_in_file", caFile)
	}
	cfg.RootCAs = roots
	return cfg, nil
}

func relayClient(cfg *tls.Config, proxy bool) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if proxy {
		transport.Proxy = http.ProxyFromEnvironment
	}
	transport.TLSClientConfig = cfg
	return &http.Client{
		Transport:     transport,
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func issue(ctx context.Context, client *http.Client, server *url.URL, endpoint string, payload any) (proto.IssueResponse, error) {
	var result proto.IssueResponse
	body, err := json.Marshal(payload)
	if err != nil {
		return result, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, appendPath(server, endpoint, endpoint).String(), bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		var transportErr *url.Error
		if errors.As(err, &transportErr) {
			err = transportErr.Err
		}
		return result, i18n.Errorf("pair.relay_unreachable", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return result, readRelayError(resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&result); err != nil {
		return result, errors.New(i18n.T("pair.bad_cert_response"))
	}
	return result, nil
}

func makeCSR(key *ecdsa.PrivateKey, connectID string) ([]byte, error) {
	return x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: connectID}}, key)
}

func verifyIssued(id *identity) error {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(id.state.CACertificate)) {
		return errors.New(i18n.T("pair.bad_ca"))
	}
	if _, err := proto.VerifyTunnelCert(id.cert.Leaf, roots, id.cert.Leaf.DNSNames[0][len(id.state.ConnectID)+1:], time.Now()); err != nil {
		return i18n.Errorf("pair.bad_client_cert", err)
	}
	_, err := id.cert.Leaf.Verify(x509.VerifyOptions{
		Roots:     roots,
		DNSName:   id.cert.Leaf.DNSNames[0],
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	if err != nil {
		return i18n.Errorf("pair.bad_conn_cert", err)
	}
	return nil
}

func pair(ctx context.Context, client *http.Client, server *url.URL, upstream, dir, name string, saved *SavedOptions, token proto.PairingToken) (*identity, error) {
	key, err := readKey(dir)
	generated := false
	if errors.Is(err, os.ErrNotExist) {
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		generated = true
	} else if err != nil {
		return nil, err
	}
	csr, err := makeCSR(key, token.ConnectID)
	if err != nil {
		return nil, err
	}
	result, err := issue(ctx, client, server, proto.PathPair, proto.PairRequest{
		TenantID: token.TenantID, ConnectID: token.ConnectID,
		CSR: base64.StdEncoding.EncodeToString(csr), Proof: proto.PairingProof(token.Secret, csr),
	})
	if err != nil {
		var rejected *relayError
		if errors.As(err, &rejected) && rejected.status == http.StatusUnauthorized &&
			(rejected.code == proto.ErrPairingInvalid || rejected.code == proto.ErrPairingExpired) {
			return nil, i18n.Errorf("pair.rejected", rejected.code)
		}
		return nil, classifyIssue(err)
	}
	state := State{
		Version: 1, Name: name, ConnectID: token.ConnectID, TenantID: token.TenantID,
		Server: server.String(), Upstream: upstream, Options: saved, IssueResponse: result,
	}
	return saveIssuedIdentity(dir, state, key, generated)
}

func renew(ctx context.Context, client *http.Client, server *url.URL, dir string, old *identity) (*identity, error) {
	now := time.Now().Unix()
	csr, err := makeCSR(old.key, old.state.ConnectID)
	if err != nil {
		return nil, err
	}
	signature, err := proto.SignECDSA(old.key, proto.RenewMessage(old.state.ConnectID, now, csr))
	if err != nil {
		return nil, err
	}
	result, err := issue(ctx, client, server, proto.PathRenew, proto.RenewRequest{
		Certificate: base64.StdEncoding.EncodeToString(old.cert.Leaf.Raw),
		CSR:         base64.StdEncoding.EncodeToString(csr), Timestamp: now,
		Signature: base64.StdEncoding.EncodeToString(signature),
	})
	if err != nil {
		return nil, classifyIssue(err)
	}
	state := old.state
	state.IssueResponse = result
	return saveIssuedIdentity(dir, state, old.key, false)
}

// unpair sends a signed POST /v1/unpair request to the relay so the current
// connector key is immediately cleared and disconnected. It returns
// alreadyInvalid=true when the relay reports the tunnel is already revoked or
// no longer paired to this key.
func unpair(ctx context.Context, client *http.Client, server *url.URL, id *identity) (alreadyInvalid bool, err error) {
	now := time.Now().Unix()
	signature, err := proto.SignECDSA(id.key, proto.UnpairMessage(id.state.ConnectID, now))
	if err != nil {
		return false, err
	}
	body, err := json.Marshal(proto.UnpairRequest{
		Certificate: base64.StdEncoding.EncodeToString(id.cert.Leaf.Raw),
		Timestamp:   now,
		Signature:   base64.StdEncoding.EncodeToString(signature),
	})
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, appendPath(server, proto.PathUnpair, proto.PathUnpair).String(), bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		var transportErr *url.Error
		if errors.As(err, &transportErr) {
			err = transportErr.Err
		}
		return false, i18n.Errorf("pair.relay_unreachable", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK {
		return false, nil
	}
	rErr := readRelayError(resp)
	if rErr.status == http.StatusUnauthorized &&
		(rErr.code == proto.ErrRevoked || rErr.code == proto.ErrTunnelNotFound) {
		return true, nil
	}
	return false, classifyIssue(rErr)
}

func saveIssuedIdentity(dir string, state State, key *ecdsa.PrivateKey, writeKey bool) (*identity, error) {
	id, err := makeIdentity(state, key)
	if err != nil {
		return nil, err
	}
	if err := verifyIssued(id); err != nil {
		return nil, err
	}
	if writeKey {
		data, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, err
		}
		pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: data})
		defer clear(data)
		defer clear(pemBytes)
		if err := atomicWrite(dir, "key.pem", pemBytes, 0600); err != nil {
			return nil, err
		}
	}
	if err := writeState(dir, state); err != nil {
		return nil, err
	}
	return id, nil
}

func classifyIssue(err error) error {
	var rejected *relayError
	if errors.As(err, &rejected) && rejected.status < 500 && rejected.status != http.StatusTooManyRequests &&
		rejected.status != http.StatusRequestTimeout {
		return err
	}
	return retryable(err)
}
