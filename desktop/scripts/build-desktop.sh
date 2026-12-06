#!/usr/bin/env bash
#
# Build the inferlink CLI and the inferlink-desktop GUI side by side.
# inferlink-desktop looks for a sibling `inferlink` executable, so both
# binaries must be placed in the same directory.
set -euo pipefail

usage() {
  cat <<'EOF'
usage: desktop/scripts/build-desktop.sh [--out <dir>]

Builds inferlink from the repository root and inferlink-desktop from desktop/
with CGO_ENABLED=0, placing both binaries in the same directory.
Defaults to dist/desktop/ at the repository root.
EOF
}

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd -- "$script_dir/../.." && pwd)
out_dir="$repo_root/dist/desktop"

while [ "$#" -gt 0 ]; do
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    --out)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then
        echo "build-desktop.sh: --out requires a directory" >&2
        exit 2
      fi
      out_dir=$2
      shift 2
      ;;
    --out=*)
      out_dir=${1#--out=}
      if [ -z "$out_dir" ]; then
        echo "build-desktop.sh: --out requires a directory" >&2
        exit 2
      fi
      shift
      ;;
    *)
      echo "build-desktop.sh: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

mkdir -p -- "$out_dir"
out_dir=$(cd -- "$out_dir" && pwd)

go_bin=${GO:-go}
if ! command -v "$go_bin" >/dev/null 2>&1; then
  echo "build-desktop.sh: Go toolchain not found (set GO or add go to PATH)" >&2
  exit 1
fi

echo "Building inferlink and inferlink-desktop into $out_dir"
(
  cd -- "$repo_root"
  CGO_ENABLED=0 "$go_bin" build -trimpath -o "$out_dir/inferlink" ./cmd/inferlink
)
(
  cd -- "$repo_root/desktop"
  CGO_ENABLED=0 "$go_bin" build -trimpath -o "$out_dir/inferlink-desktop" ./cmd/inferlink-desktop
)

echo "Built:"
echo "  $out_dir/inferlink"
echo "  $out_dir/inferlink-desktop"
