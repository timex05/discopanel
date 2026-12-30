#!/usr/bin/env bash
set -euo pipefail

# Checks protobuf breaking changes against a base git ref.
# Because proto/protogorm is generated and gitignored, buf breaking cannot read
# the base ref directly from .git; we materialize protogorm into a temporary
# detached worktree and compare against its built Buf image.

BASE_REF="${1:-origin/main}"
ROOT_DIR="$(git rev-parse --show-toplevel)"
cd "$ROOT_DIR"

if ! git rev-parse --verify --quiet "${BASE_REF}^{commit}" >/dev/null; then
  echo "Base ref '$BASE_REF' not found. Fetch it first (e.g. git fetch origin main)." >&2
  exit 1
fi

run_buf() {
  if [ "${BUF_USE_DOCKER:-0}" = "1" ]; then
    docker run --rm \
      --volume "$ROOT_DIR:/workspace" \
      --workdir /workspace \
      --user "$(id -u):$(id -g)" \
      --env HOME=/tmp \
      "${BUF_IMAGE:-bufbuild/buf:1.71.0}" "$@"
  else
    buf "$@"
  fi
}

mkdir -p tmp
TMP_REL="tmp/proto-breaking-$$"
BASE_DIR="$TMP_REL/base"
BASE_IMG="$TMP_REL/base.binpb"

cleanup() {
  git worktree remove --force "$BASE_DIR" >/dev/null 2>&1 || true
  rm -rf "$TMP_REL"
}
trap cleanup EXIT

# Ensure current workspace has generated protogorm options.
if [ ! -d proto/protogorm ]; then
  go tool protogorm -options proto
fi

git worktree add --detach --quiet "$BASE_DIR" "$BASE_REF"
(cd "$BASE_DIR" && go tool protogorm -options proto)

run_buf build "$BASE_DIR" -o "$BASE_IMG"
run_buf breaking --against "$BASE_IMG"
