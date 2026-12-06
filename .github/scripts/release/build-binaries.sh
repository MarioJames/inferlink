#!/usr/bin/env bash
set -euo pipefail

output_dir="${1:?usage: build-binaries.sh OUTPUT_DIR}"
mkdir -p "$output_dir"
ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildDate=${BUILD_DATE}"

shift
if [[ $# -eq 0 ]]; then
  set -- linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
fi

for target in "$@"; do
  os="${target%/*}"
  arch="${target#*/}"
  suffix="${os}-${arch}"
  export GOOS="$os" GOARCH="$arch"
  go build -trimpath -ldflags="$ldflags" -o "$output_dir/inferlink-${suffix}" ./cmd/inferlink
  if [ "$os" = "linux" ]; then
    go build -trimpath -ldflags="-s -w" -o "$output_dir/inferlink-relay-${suffix}" ./cmd/inferlink-relay
    go build -trimpath -ldflags="-s -w" -o "$output_dir/inferlink-keygen-${suffix}" ./cmd/inferlink-keygen
  fi
done

ls -lh "$output_dir"
