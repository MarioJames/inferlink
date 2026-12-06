#!/usr/bin/env bash
set -euo pipefail

TARGET_SHA="$(git rev-parse HEAD)"
SHORT_SHA="$(git rev-parse --short=7 HEAD)"
# Repeat builds of the same release must produce the same embedded timestamp.
BUILD_DATE="$(TZ=UTC git show -s --format=%cd --date=format-local:%Y-%m-%dT%H:%M:%SZ HEAD)"
STAMP="${BUILD_DATE%%T*}"
STAMP="${STAMP//-/}"

EVENT_NAME="${GITHUB_EVENT_NAME:-workflow_dispatch}"
REF_NAME="${GITHUB_REF_NAME:-}"
CHANNEL="${INPUT_CHANNEL:-beta}"
RAW_VERSION="${INPUT_VERSION:-}"
ROLLING="false"

if [[ "$EVENT_NAME" == "push" && "$REF_NAME" == "main" ]]; then
  TAG="latest"
  VERSION="0.0.0-${STAMP}.${SHORT_SHA}"
  CHANNEL="main"
  PRERELEASE="false"
  PUBLISH_LATEST="true"
  ROLLING="true"
elif [[ "$EVENT_NAME" == "push" && "$REF_NAME" == v* ]]; then
  TAG="$REF_NAME"
  VERSION="${TAG#v}"
  if [[ "$VERSION" == *-* ]]; then
    CHANNEL="beta"
    PRERELEASE="true"
    PUBLISH_LATEST="false"
  else
    CHANNEL="production"
    PRERELEASE="false"
    PUBLISH_LATEST="true"
  fi
else
  case "$CHANNEL" in
    production)
      if [[ -z "$RAW_VERSION" ]]; then
        echo "::error::production channel requires a semver version (e.g. 0.1.0 or v0.1.0)"
        exit 1
      fi
      VERSION="${RAW_VERSION#v}"
      if [[ ! "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
        echo "::error::production version must match X.Y.Z (got: $RAW_VERSION)"
        exit 1
      fi
      TAG="v${VERSION}"
      PRERELEASE="false"
      PUBLISH_LATEST="true"
      ;;
    beta)
      if [[ -n "$RAW_VERSION" ]]; then
        VERSION="${RAW_VERSION#v}"
        if [[ ! "$VERSION" =~ ^[0-9A-Za-z._-]+$ ]]; then
          echo "::error::invalid beta version: $RAW_VERSION"
          exit 1
        fi
        TAG="v${VERSION}"
      else
        VERSION="0.0.0-beta.${STAMP}.${SHORT_SHA}"
        TAG="v${VERSION}"
      fi
      PRERELEASE="true"
      PUBLISH_LATEST="false"
      ;;
    *)
      echo "::error::unsupported channel: $CHANNEL (expected production or beta)"
      exit 1
      ;;
  esac
fi

{
  echo "tag=${TAG}"
  echo "version=${VERSION}"
  echo "target_sha=${TARGET_SHA}"
  echo "short_sha=${SHORT_SHA}"
  echo "build_date=${BUILD_DATE}"
  echo "channel=${CHANNEL}"
  echo "prerelease=${PRERELEASE}"
  echo "publish_latest=${PUBLISH_LATEST}"
  echo "rolling=${ROLLING}"
} >> "${GITHUB_OUTPUT}"
