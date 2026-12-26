package connector

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/MarioJames/inferlink/internal/i18n"
)

// InstanceRef describes a paired connector directory discovered on this host.
type InstanceRef struct {
	Dir    string
	State  State
	Legacy bool
}

func (r InstanceRef) DisplayName() string {
	if r.State.Name != "" {
		return r.State.Name
	}
	if r.State.ConnectID != "" {
		return r.State.ConnectID
	}
	if r.Legacy {
		return "default"
	}
	return filepath.Base(r.Dir)
}

func TunnelsDir(root string) string {
	return filepath.Join(root, "tunnels")
}

func TunnelDir(root, connectID string) string {
	return filepath.Join(root, "tunnels", connectID)
}

// DiscoverInstances finds all paired connectors under root, including both the
// multi-instance layout (<root>/tunnels/<connectId>/) and a legacy single-dir
// layout (<root>/state.json).
func DiscoverInstances(root string) ([]InstanceRef, error) {
	var refs []InstanceRef
	if state, err := readState(root); err == nil {
		refs = append(refs, InstanceRef{Dir: root, State: state, Legacy: true})
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, i18n.Errorf("layout.read_state", root, err)
	}

	entries, err := os.ReadDir(TunnelsDir(root))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return refs, nil
		}
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(TunnelsDir(root), entry.Name())
		state, err := readState(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			continue
		}
		refs = append(refs, InstanceRef{Dir: dir, State: state})
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].DisplayName() != refs[j].DisplayName() {
			return refs[i].DisplayName() < refs[j].DisplayName()
		}
		return refs[i].State.ConnectID < refs[j].State.ConnectID
	})
	return refs, nil
}

// ResolveTarget resolves either an explicit --state-dir or a named/id target
// under root. When both are omitted and exactly one instance exists, it selects
// that instance automatically.
func ResolveTarget(root, explicitStateDir, target string) (string, error) {
	if explicitStateDir != "" {
		if target != "" {
			return "", errors.New(i18n.T("layout.dir_and_name"))
		}
		return explicitStateDir, nil
	}
	refs, err := DiscoverInstances(root)
	if err != nil {
		return "", err
	}
	if target == "" {
		switch len(refs) {
		case 0:
			return "", os.ErrNotExist
		case 1:
			return refs[0].Dir, nil
		default:
			names := make([]string, 0, len(refs))
			for _, ref := range refs {
				names = append(names, ref.DisplayName())
			}
			return "", i18n.Errorf("layout.many_instances", len(refs), strings.Join(names, ", "))
		}
	}
	for _, ref := range refs {
		if ref.State.Name == target || ref.State.ConnectID == target || (ref.Legacy && ref.State.Name == "" && target == "default") {
			return ref.Dir, nil
		}
	}
	return "", i18n.Errorf("layout.not_found", target)
}

// ResolveConnectDir determines the state directory for `connect`. When
// --state-dir is omitted, it reuses a legacy single-dir state if it has the
// same connectId, checks for --name collisions, and otherwise uses
// <root>/tunnels/<connectId>/.
func ResolveConnectDir(root, explicitStateDir, connectID, name string) (string, error) {
	if name != "" && !ValidName(name) {
		return "", i18n.Errorf("conn.name_invalid", name)
	}
	if explicitStateDir != "" {
		return explicitStateDir, nil
	}
	refs, err := DiscoverInstances(root)
	if err != nil {
		return "", err
	}
	var legacyMatch string
	for _, ref := range refs {
		if name != "" && ref.State.Name == name && ref.State.ConnectID != connectID {
			return "", i18n.Errorf("layout.name_taken", name, ref.State.ConnectID)
		}
		if ref.Legacy && ref.State.ConnectID == connectID {
			legacyMatch = ref.Dir
		}
	}
	if legacyMatch != "" {
		return legacyMatch, nil
	}
	return TunnelDir(root, connectID), nil
}
