package connector

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
		return nil, fmt.Errorf("读取 %q 中的 state.json 失败：%w", root, err)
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
			return "", errors.New("不能同时指定 --state-dir 和实例名称")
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
			return "", fmt.Errorf("本机存在 %d 个实例（%s），请指定实例名称或 connectId", len(refs), strings.Join(names, ", "))
		}
	}
	for _, ref := range refs {
		if ref.State.Name == target || ref.State.ConnectID == target || (ref.Legacy && ref.State.Name == "" && target == "default") {
			return ref.Dir, nil
		}
	}
	return "", fmt.Errorf("未找到实例 %q（可运行 inferlink list 查看已有实例）", target)
}

// ResolveConnectDir determines the state directory for `connect`. When
// --state-dir is omitted, it reuses a legacy single-dir state if it has the
// same connectId, checks for --name collisions, and otherwise uses
// <root>/tunnels/<connectId>/.
func ResolveConnectDir(root, explicitStateDir, connectID, name string) (string, error) {
	if name != "" && !ValidName(name) {
		return "", fmt.Errorf("--name %q 无效：仅允许字母、数字、点、下划线和连字符，且以字母或数字开头（最多 64 字符）", name)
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
			return "", fmt.Errorf("实例名称 %q 已被 %s 使用，请更换 --name", name, ref.State.ConnectID)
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
