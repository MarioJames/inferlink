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
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/MarioJames/inferlink/internal/i18n"
	"github.com/MarioJames/inferlink/internal/proto"
)

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// SavedOptions persists non-secret runtime options inside state.json so run,
// start, restart and systemd units reuse the parameters passed to connect.
type SavedOptions struct {
	Sessions             *int    `json:"sessions,omitempty"`
	MaxConcurrency       *int    `json:"maxConcurrency,omitempty"`
	QueueTimeout         *string `json:"queueTimeout,omitempty"`
	ResumeWindow         *string `json:"resumeWindow,omitempty"`
	ResumeBuffer         *int64  `json:"resumeBuffer,omitempty"`
	ResumeBufferTotal    *int64  `json:"resumeBufferTotal,omitempty"`
	CAFile               *string `json:"caFile,omitempty"`
	UpstreamCAFile       *string `json:"upstreamCaFile,omitempty"`
	AllowManagementPaths *bool   `json:"allowAdminPaths,omitempty"`
}

type State struct {
	Version   int           `json:"version"`
	Name      string        `json:"name,omitempty"`
	ConnectID string        `json:"connectId"`
	TenantID  string        `json:"tenantId"`
	Server    string        `json:"server"`
	Upstream  string        `json:"upstream"`
	Options   *SavedOptions `json:"options,omitempty"`
	proto.IssueResponse
}

type identity struct {
	state     State
	key       *ecdsa.PrivateKey
	cert      tls.Certificate
	ticketKey ed25519.PublicKey
}

func ValidName(name string) bool {
	return namePattern.MatchString(name)
}

func DefaultStateDir() (string, error) {
	return DefaultStateRoot()
}

func DefaultStateRoot() (string, error) {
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
			return nil, i18n.Errorf("state.dir_locked", dir)
		}
		return nil, err
	}
	if err := lock.Chmod(0600); err != nil {
		lock.Close()
		return nil, err
	}
	_ = lock.Truncate(0)
	_, _ = lock.Seek(0, 0)
	_, _ = fmt.Fprintf(lock, "%d\n", os.Getpid())
	_ = lock.Sync()
	return lock, nil
}

func readLockPID(dir string) int {
	data, err := os.ReadFile(filepath.Join(dir, "connector.lock"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func atomicWrite(dir, name string, contents []byte, mode os.FileMode) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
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

// zeroAndRemove overwrites a sensitive file with zeros before unlinking it.
func zeroAndRemove(path string) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		zeros := make([]byte, min(info.Size(), 64<<10))
		remaining := info.Size()
		for remaining > 0 {
			chunk := zeros
			if remaining < int64(len(chunk)) {
				chunk = chunk[:remaining]
			}
			n, writeErr := f.Write(chunk)
			if writeErr != nil || n == 0 {
				break
			}
			remaining -= int64(n)
		}
		_ = f.Sync()
		_ = f.Close()
	}
	return os.Remove(path)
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
		return state, errors.New(i18n.T("state.bad_version"))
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
	defer clear(data)
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New(i18n.T("state.key_not_pkcs8"))
	}
	defer clear(block.Bytes)
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New(i18n.T("state.key_not_p256"))
	}
	return key, nil
}

func makeIdentity(state State, key *ecdsa.PrivateKey) (*identity, error) {
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	defer clear(pkcs8)
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	defer clear(pemKey)
	cert, err := tls.X509KeyPair([]byte(state.Certificate), pemKey)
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
		return nil, errors.New(i18n.T("state.cert_id_mismatch"))
	}
	if proto.Fingerprint(cert.Leaf.RawSubjectPublicKeyInfo) != state.Fingerprint {
		return nil, errors.New(i18n.T("state.cert_fp_mismatch"))
	}
	block, _ := pem.Decode([]byte(state.TicketPublicKey))
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, errors.New(i18n.T("state.bad_ticket_pem"))
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	pub, ok := parsed.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New(i18n.T("state.ticket_not_ed"))
	}
	return &identity{state: state, key: key, cert: cert, ticketKey: pub}, nil
}

func buildSavedOptions(opts Options) (*SavedOptions, error) {
	saved := &SavedOptions{}
	caFile := opts.CAFile
	if caFile != "" {
		abs, err := filepath.Abs(caFile)
		if err != nil {
			return nil, err
		}
		caFile = abs
	}
	upstreamCAFile := opts.UpstreamCAFile
	if upstreamCAFile != "" {
		abs, err := filepath.Abs(upstreamCAFile)
		if err != nil {
			return nil, err
		}
		upstreamCAFile = abs
	}
	sessions := opts.Sessions
	maxConc := opts.MaxConcurrency
	qt := opts.QueueTimeout.String()
	rw := opts.ResumeWindow.String()
	rb := opts.ResumeBuffer
	rbt := opts.ResumeBufferTotal
	allow := opts.AllowManagementPaths
	saved.Sessions = &sessions
	saved.MaxConcurrency = &maxConc
	saved.QueueTimeout = &qt
	saved.ResumeWindow = &rw
	saved.ResumeBuffer = &rb
	saved.ResumeBufferTotal = &rbt
	saved.CAFile = &caFile
	saved.UpstreamCAFile = &upstreamCAFile
	saved.AllowManagementPaths = &allow
	return saved, nil
}

// applySavedOptions merges persisted options into opts without overwriting flags
// explicitly supplied by the user on the current command line.
func applySavedOptions(opts *Options, saved *SavedOptions) error {
	if saved == nil {
		return nil
	}
	set := opts.ExplicitFlags
	isExplicit := func(name string) bool {
		return set != nil && set[name]
	}
	if !isExplicit("sessions") && saved.Sessions != nil {
		opts.Sessions = *saved.Sessions
	}
	if !isExplicit("max-concurrency") && saved.MaxConcurrency != nil {
		opts.MaxConcurrency = *saved.MaxConcurrency
	}
	if !isExplicit("queue-timeout") && saved.QueueTimeout != nil {
		d, err := time.ParseDuration(*saved.QueueTimeout)
		if err != nil {
			return i18n.Errorf("state.bad_queue", err)
		}
		opts.QueueTimeout = d
	}
	if !isExplicit("resume-window") && saved.ResumeWindow != nil {
		d, err := time.ParseDuration(*saved.ResumeWindow)
		if err != nil {
			return i18n.Errorf("state.bad_resume", err)
		}
		opts.ResumeWindow = d
	}
	if !isExplicit("resume-buffer") && saved.ResumeBuffer != nil {
		opts.ResumeBuffer = *saved.ResumeBuffer
	}
	if !isExplicit("resume-buffer-total") && saved.ResumeBufferTotal != nil {
		opts.ResumeBufferTotal = *saved.ResumeBufferTotal
	}
	if !isExplicit("ca-file") && saved.CAFile != nil {
		opts.CAFile = *saved.CAFile
	}
	if !isExplicit("upstream-ca-file") && saved.UpstreamCAFile != nil {
		opts.UpstreamCAFile = *saved.UpstreamCAFile
	}
	if !isExplicit("allow-admin-paths") && saved.AllowManagementPaths != nil {
		opts.AllowManagementPaths = *saved.AllowManagementPaths
	}
	return nil
}

func parseURL(raw, option string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return nil, i18n.Errorf("state.bad_url", option)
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
