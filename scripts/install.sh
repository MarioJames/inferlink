#!/bin/sh
set -eu

DEFAULT_REPO="__INFERLINK_DEFAULT_REPO__"
DEFAULT_BASE_URL="__INFERLINK_DEFAULT_BASE_URL__"
DEFAULT_RELEASE="__INFERLINK_DEFAULT_RELEASE__"
REPO="${INFERLINK_REPO:-}"
VERSION="${INFERLINK_VERSION:-latest}"
INSTALL_DIR="${INFERLINK_INSTALL_DIR:-}"
BASE_URL="${INFERLINK_DOWNLOAD_BASE:-}"
COMPONENT="${INFERLINK_COMPONENT:-inferlink}"
TOKEN="${GITHUB_TOKEN:-${GH_TOKEN:-}}"

usage() {
  cat <<'EOF'
inferlink installer

Usage:
  install.sh [options]

Options:
  --repo <owner/repo>     GitHub repository (env: INFERLINK_REPO)
  --version <tag>         Release tag or "latest" (default: latest, env: INFERLINK_VERSION)
  --dir <path>            Install directory (default: /usr/local/bin if writable, else ~/.local/bin)
  --base-url <url>        Override download base URL for mirrors/proxies (env: INFERLINK_DOWNLOAD_BASE)
  --component <name>      Binary to install: inferlink, inferlink-relay, inferlink-keygen (default: inferlink)
  --token <token>         GitHub token for private releases (env: GITHUB_TOKEN / GH_TOKEN)
  -h, --help              Show this help
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --repo)
      REPO="${2:?--repo requires a value}"
      shift 2
      ;;
    --version)
      VERSION="${2:?--version requires a value}"
      shift 2
      ;;
    --dir)
      INSTALL_DIR="${2:?--dir requires a value}"
      shift 2
      ;;
    --base-url)
      BASE_URL="${2:?--base-url requires a value}"
      shift 2
      ;;
    --component)
      COMPONENT="${2:?--component requires a value}"
      shift 2
      ;;
    --token)
      TOKEN="${2:?--token requires a value}"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      usage >&2
      exit 1
      ;;
  esac
done

case "$COMPONENT" in
  inferlink|inferlink-relay|inferlink-keygen) ;;
  *)
    echo "Unsupported component: $COMPONENT (expected inferlink, inferlink-relay, or inferlink-keygen)" >&2
    exit 1
    ;;
esac

case "$DEFAULT_REPO" in
  ""|__INFERLINK_*) ;;
  *)
    if [ -z "$REPO" ]; then
      REPO="$DEFAULT_REPO"
    fi
    ;;
esac

case "$DEFAULT_BASE_URL" in
  ""|__INFERLINK_*) DEFAULT_BASE_URL="" ;;
esac

detect_os() {
  case "$(uname -s)" in
    Linux) echo "linux" ;;
    Darwin) echo "darwin" ;;
    *)
      echo "Unsupported OS: $(uname -s)" >&2
      exit 1
      ;;
  esac
}

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo "amd64" ;;
    aarch64|arm64) echo "arm64" ;;
    *)
      echo "Unsupported architecture: $(uname -m)" >&2
      exit 1
      ;;
  esac
}

OS="$(detect_os)"
ARCH="$(detect_arch)"

if [ "$COMPONENT" != "inferlink" ] && [ "$OS" != "linux" ]; then
  echo "$COMPONENT binaries are only published for linux (detected $OS)" >&2
  exit 1
fi

ASSET="${COMPONENT}-${OS}-${ARCH}"

if [ -z "$INSTALL_DIR" ]; then
  if [ "$(id -u)" -eq 0 ] || [ -w "/usr/local/bin" ]; then
    INSTALL_DIR="/usr/local/bin"
  else
    INSTALL_DIR="${HOME}/.local/bin"
  fi
fi

if command -v curl >/dev/null 2>&1; then
  HTTP_TOOL="curl"
elif command -v wget >/dev/null 2>&1; then
  HTTP_TOOL="wget"
else
  echo "Neither curl nor wget is installed" >&2
  exit 1
fi

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    echo "Neither sha256sum nor shasum is installed" >&2
    exit 1
  fi
}

fetch_url() {
  url="$1"
  out="$2"
  accept="${3:-}"
  if [ "$HTTP_TOOL" = "curl" ]; then
    set -- -fsSL -o "$out"
    if [ -n "$accept" ] && [ -n "$TOKEN" ]; then
      set -- "$@" -H "Authorization: Bearer $TOKEN"
    fi
    if [ -n "$accept" ]; then
      set -- "$@" -H "Accept: $accept"
    fi
    curl "$@" "$url"
  else
    set -- -q -O "$out"
    if [ -n "$accept" ] && [ -n "$TOKEN" ]; then
      set -- "$@" --header="Authorization: Bearer $TOKEN"
    fi
    if [ -n "$accept" ]; then
      set -- "$@" --header="Accept: $accept"
    fi
    wget "$@" "$url"
  fi
}

# For private GitHub releases, resolve the asset API URL via the release JSON
# and download with Accept: application/octet-stream.
fetch_gh_release_asset() {
  meta_file="$1"
  asset_name="$2"
  out="$3"
  asset_url="$(awk -v target="\"name\": \"${asset_name}\"" '
    /"url": "https:\/\/api\.github\.com\/repos\/.*\/releases\/assets\// {
      line = $0
      sub(/^.*"url": "/, "", line)
      sub(/".*$/, "", line)
      last_url = line
    }
    index($0, target) > 0 && last_url != "" {
      print last_url
      exit
    }
  ' "$meta_file")"
  if [ -z "$asset_url" ]; then
    echo "Asset ${asset_name} not found in release ${VERSION} of ${REPO}" >&2
    exit 1
  fi
  fetch_url "$asset_url" "$out" "application/octet-stream"
}

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/inferlink-install.XXXXXX")"
cleanup() {
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT INT TERM

BIN_TMP="${TMP_DIR}/${ASSET}"
SUMS_TMP="${TMP_DIR}/SHA256SUMS.txt"

if [ -n "$BASE_URL" ]; then
  BASE_TRIMMED="${BASE_URL%/}"
  echo "Downloading ${ASSET} from ${BASE_TRIMMED} ..."
  fetch_url "${BASE_TRIMMED}/${ASSET}" "$BIN_TMP"
  fetch_url "${BASE_TRIMMED}/SHA256SUMS.txt" "$SUMS_TMP"
elif [ -n "$DEFAULT_BASE_URL" ]; then
  RELEASE="$VERSION"
  if [ "$RELEASE" = "latest" ]; then
    RELEASE="$DEFAULT_RELEASE"
  fi
  RELEASE="${RELEASE#v}"
  case "$RELEASE" in
    ""|[!0-9A-Za-z]*|*[!0-9A-Za-z._-]*)
      echo "Invalid release version: $RELEASE" >&2
      exit 1
      ;;
  esac
  DL_BASE="${DEFAULT_BASE_URL%/}/releases/v${RELEASE}"
  echo "Downloading ${ASSET} from ${DL_BASE} ..."
  fetch_url "${DL_BASE}/${ASSET}" "$BIN_TMP"
  fetch_url "${DL_BASE}/SHA256SUMS.txt" "$SUMS_TMP"
else
  if [ -z "$REPO" ]; then
    echo "Repository not specified. Pass --repo <owner/repo> or --base-url <url>." >&2
    exit 1
  fi
  if [ -n "$TOKEN" ]; then
    if [ "$VERSION" = "latest" ]; then
      API_URL="https://api.github.com/repos/${REPO}/releases/latest"
    else
      API_URL="https://api.github.com/repos/${REPO}/releases/tags/${VERSION}"
    fi
    META_TMP="${TMP_DIR}/release.json"
    echo "Fetching release metadata from ${REPO} (${VERSION}) ..."
    fetch_url "$API_URL" "$META_TMP" "application/vnd.github+json"
    echo "Downloading ${ASSET} ..."
    fetch_gh_release_asset "$META_TMP" "$ASSET" "$BIN_TMP"
    fetch_gh_release_asset "$META_TMP" "SHA256SUMS.txt" "$SUMS_TMP"
  else
    if [ "$VERSION" = "latest" ]; then
      DL_BASE="https://github.com/${REPO}/releases/latest/download"
    else
      DL_BASE="https://github.com/${REPO}/releases/download/${VERSION}"
    fi
    echo "Downloading ${ASSET} from ${REPO} (${VERSION}) ..."
    fetch_url "${DL_BASE}/${ASSET}" "$BIN_TMP"
    fetch_url "${DL_BASE}/SHA256SUMS.txt" "$SUMS_TMP"
  fi
fi

EXPECTED_SHA="$(awk -v name="$ASSET" '$2 == name || $2 == "*" name { print $1; exit }' "$SUMS_TMP")"
if [ -z "$EXPECTED_SHA" ]; then
  echo "Checksum for ${ASSET} not found in SHA256SUMS.txt" >&2
  exit 1
fi
ACTUAL_SHA="$(sha256_file "$BIN_TMP")"
if [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
  echo "Checksum mismatch for ${ASSET}: expected ${EXPECTED_SHA}, got ${ACTUAL_SHA}" >&2
  exit 1
fi
echo "SHA256 verified: ${ACTUAL_SHA}"

mkdir -p "$INSTALL_DIR"
TARGET="${INSTALL_DIR}/${COMPONENT}"
chmod 0755 "$BIN_TMP"
mv -f "$BIN_TMP" "$TARGET"

echo "Installed ${COMPONENT} to ${TARGET}"
if [ "$COMPONENT" = "inferlink" ]; then
  "$TARGET" version || true
fi

case ":${PATH}:" in
  *":${INSTALL_DIR}:"*) ;;
  *)
    echo "Note: ${INSTALL_DIR} is not in your PATH. Add it with:"
    echo "  export PATH=\"${INSTALL_DIR}:\$PATH\""
    ;;
esac
