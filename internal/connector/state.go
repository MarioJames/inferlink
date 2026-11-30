package connector

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/MarioJames/inferlink/internal/proto"
)

type State struct {
	Version   int    `json:"version"`
	ConnectID string `json:"connectId"`
	TenantID  string `json:"tenantId"`
	Server    string `json:"server"`
	Upstream  string `json:"upstream"`
	proto.IssueResponse
}

type identity struct {
	state     State
	key       *ecdsa.PrivateKey
	cert      tls.Certificate
	ticketKey ed25519.PublicKey
}

func DefaultStateDir() (string, error) {
	if os.Geteuid() == 0 {
		return "/var/lib/inferlink", nil
	}
	if dir := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(dir) {
		return filepath.Join(dir, "inferlink"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "inferlink"), nil
}

func lockState(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "connector.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("--state-dir %q 已被另一个连接器进程占用", dir)
		}
		return nil, err
	}
	if err := lock.Chmod(0600); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func atomicWrite(dir, name string, contents []byte, mode os.FileMode) error {
	file, err := os.CreateTemp(dir, "."+name+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := file.Chmod(mode); err != nil {
		return err
	}
	if _, err := file.Write(contents); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

func readState(dir string) (State, error) {
	var state State
	data, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, err
	}
	if state.Version != 1 {
		return state, errors.New("不支持的 state.json 版本")
	}
	return state, nil
}

func writeState(dir string, state State) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(dir, "state.json", append(data, '\n'), 0600)
}

func readKey(dir string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(filepath.Join(dir, "key.pem"))
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("key.pem 需要 PKCS#8 私钥")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("key.pem 需要 ECDSA P-256 私钥")
	}
	return key, nil
}

func makeIdentity(state State, key *ecdsa.PrivateKey) (*identity, error) {
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair([]byte(state.Certificate), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	if err != nil {
		return nil, err
	}
	if cert.Leaf == nil {
		cert.Leaf, err = x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			return nil, err
		}
	}
	// IssueResponse carries the full tunnel hostname.
	domain := strings.TrimPrefix(state.Domain, state.ConnectID+".")
	info, err := proto.ReadTunnelIdentity(cert.Leaf, domain)
	if err != nil || info.ConnectID != state.ConnectID || info.TenantID != state.TenantID || state.Domain != cert.Leaf.DNSNames[0] {
		return nil, errors.New("证书身份与 state.json 不一致")
	}
	if proto.Fingerprint(cert.Leaf.RawSubjectPublicKeyInfo) != state.Fingerprint {
		return nil, errors.New("证书指纹与 state.json 不一致")
	}
	block, _ := pem.Decode([]byte(state.TicketPublicKey))
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, errors.New("无效的票据公钥 PEM")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	pub, ok := parsed.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("票据公钥需要 Ed25519")
	}
	return &identity{state: state, key: key, cert: cert, ticketKey: pub}, nil
}

func parseURL(raw, option string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("%s 需要有效的 HTTP 或 HTTPS URL", option)
	}
	return u, nil
}

// appendPath preserves escaped path segments and the path supplied by the caller.
func appendPath(base *url.URL, decoded, escaped string) *url.URL {
	target := *base
	basePath, baseEscaped := base.Path, base.EscapedPath()
	if strings.HasSuffix(baseEscaped, "/") {
		basePath = strings.TrimSuffix(basePath, "/")
		baseEscaped = strings.TrimSuffix(baseEscaped, "/")
	}
	target.Path = basePath + decoded
	target.RawPath = baseEscaped + escaped
	if target.RawPath == target.Path {
		target.RawPath = ""
	}
	return &target
}
