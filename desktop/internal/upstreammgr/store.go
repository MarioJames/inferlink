// Package upstreammgr manages optional local inference service bindings for the
// inferlink desktop app.
//
// A binding attaches either a shell command (for example
// `vllm serve ...`) or a `systemd --user` unit to a tunnel connectId. Bindings
// are persisted as JSON in the desktop config directory so the desktop UI can
// start, stop and restart the local inference service on demand.
package upstreammgr

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/MarioJames/inferlink/desktop/internal/model"
)

const (
	bindingFileName  = "upstream-bindings.json"
	appConfigDirName = "inferlink-desktop"
)

// DefaultConfigDir returns the desktop config directory used for upstream
// bindings. It honours $XDG_CONFIG_HOME and falls back to ~/.config.
func DefaultConfigDir() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, appConfigDirName), nil
	}
	if home := strings.TrimSpace(os.Getenv("HOME")); home != "" {
		return filepath.Join(home, ".config", appConfigDirName), nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config directory: %w", err)
	}
	return filepath.Join(dir, appConfigDirName), nil
}

// New creates a manager that persists bindings under configDir. An empty
// configDir selects DefaultConfigDir. The manager is usable even when loading
// an existing bindings file fails; the load error is reported by operations
// that would overwrite or act on the file so corrupt data is not clobbered
// silently.
func New(configDir string, opts ...Option) *Manager {
	m := &Manager{
		stopTimeout: defaultStopTimeout,
		runner:      runSystemctl,
		bindings:    make(map[string]model.UpstreamBinding),
		runtimes:    make(map[string]*runtimeState),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	if strings.TrimSpace(configDir) == "" {
		dir, err := DefaultConfigDir()
		if err != nil {
			m.configErr = err
			return m
		}
		configDir = dir
	}
	m.dir = configDir
	bindings, err := loadBindings(configDir)
	if err != nil {
		m.loadErr = err
		return m
	}
	m.bindings = bindings
	return m
}

// loadBindings reads <dir>/upstream-bindings.json. A missing file is treated as
// an empty binding list.
func loadBindings(dir string) (map[string]model.UpstreamBinding, error) {
	path := filepath.Join(dir, bindingFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return make(map[string]model.UpstreamBinding), nil
		}
		return nil, fmt.Errorf("read upstream bindings %s: %w", path, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return make(map[string]model.UpstreamBinding), nil
	}

	var stored map[string]model.UpstreamBinding
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("parse upstream bindings %s: %w", path, err)
	}
	bindings := make(map[string]model.UpstreamBinding, len(stored))
	for connectID, binding := range stored {
		// The map key is authoritative; keep the embedded connectId in sync so
		// callers holding a value from GetBinding see a consistent binding.
		binding.ConnectID = connectID
		bindings[connectID] = binding
	}
	return bindings, nil
}

// validateBinding enforces the fields required to manage a binding.
func validateBinding(binding model.UpstreamBinding) error {
	if strings.TrimSpace(binding.ConnectID) == "" {
		return errors.New("upstream binding connectId is required")
	}
	switch binding.Mode {
	case model.UpstreamModeCommand:
		if strings.TrimSpace(binding.Command) == "" {
			return errors.New("upstream binding command is required for command mode")
		}
	case model.UpstreamModeSystemdUser:
		if strings.TrimSpace(binding.Unit) == "" {
			return errors.New("upstream binding unit is required for systemd_user mode")
		}
	default:
		return fmt.Errorf("unsupported upstream binding mode %q", binding.Mode)
	}
	return nil
}

// GetBinding returns the binding for connectID, if any.
func (m *Manager) GetBinding(connectID string) (model.UpstreamBinding, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	binding, ok := m.bindings[connectID]
	return binding, ok
}

// SaveBinding validates and persists a binding.
func (m *Manager) SaveBinding(binding model.UpstreamBinding) error {
	binding.ConnectID = strings.TrimSpace(binding.ConnectID)
	binding.Unit = strings.TrimSpace(binding.Unit)
	if err := validateBinding(binding); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.storeReadyLocked(); err != nil {
		return err
	}
	previous, existed := m.bindings[binding.ConnectID]
	m.bindings[binding.ConnectID] = binding
	if err := m.persistLocked(); err != nil {
		if existed {
			m.bindings[binding.ConnectID] = previous
		} else {
			delete(m.bindings, binding.ConnectID)
		}
		return err
	}
	return nil
}

// DeleteBinding removes a binding. Deleting a binding that does not exist is a
// no-op. A running command process is not stopped implicitly; call Stop first
// when its lifecycle should end with the binding.
func (m *Manager) DeleteBinding(connectID string) error {
	connectID = strings.TrimSpace(connectID)
	if connectID == "" {
		return errors.New("upstream binding connectId is required")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.storeReadyLocked(); err != nil {
		return err
	}
	previous, existed := m.bindings[connectID]
	if !existed {
		return nil
	}
	delete(m.bindings, connectID)
	if err := m.persistLocked(); err != nil {
		m.bindings[connectID] = previous
		return err
	}
	return nil
}

// persistLocked atomically rewrites the bindings file. The caller must hold
// m.mu so concurrent saves cannot interleave temp files and renames.
func (m *Manager) persistLocked() error {
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return fmt.Errorf("create upstream config directory %s: %w", m.dir, err)
	}
	data, err := json.MarshalIndent(m.bindings, "", "  ")
	if err != nil {
		return fmt.Errorf("encode upstream bindings: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(m.dir, ".upstream-bindings-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary upstream bindings file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set upstream bindings permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write upstream bindings: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync upstream bindings: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close upstream bindings: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(m.dir, bindingFileName)); err != nil {
		return fmt.Errorf("replace upstream bindings: %w", err)
	}
	return nil
}

// storeReadyLocked reports whether persistence is safe to use.
func (m *Manager) storeReadyLocked() error {
	if m.closed {
		return ErrManagerClosed
	}
	if m.configErr != nil {
		return m.configErr
	}
	if m.loadErr != nil {
		return m.loadErr
	}
	return nil
}
