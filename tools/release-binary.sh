#!/bin/sh
#
# Build, sign, and publish a binary release (and optional board images) to GitHub.
#
# Called by `make release`:
#   make release KEY=$HOME/wat-update.key                     # auto-bumps patch (e.g. v0.3.0 -> v0.3.1)
#   make release VERSION=v0.3.1 KEY=$HOME/wat-update.key      # explicit tag
#   make release VERSION=v0.4.0 KEY=$HOME/wat-update.key MIN_FROM=v0.3.0
#   make release VERSION=v0.3.1 KEY=$HOME/wat-update.key IMAGES=/tmp/rel/images
#
# Requirements:
#   - Clean git working tree, HEAD pushed to origin.
#   - Private key matching release/update-pubkey.txt (verified before upload).
#   - Authenticated gh CLI (`gh auth status`).

set -eu

KEY="${1:-}"
REQ_VERSION="${2:-}"
MIN_FROM="${3:-}"
IMAGES_DIR="${4:-}"

usage() {
	cat >&2 <<'EOF'
usage:
  make release KEY=$HOME/wat-update.key
  make release VERSION=v0.3.1 KEY=$HOME/wat-update.key [MIN_FROM=v0.2.0] [IMAGES=/dir]
EOF
	exit 1
}

[ -n "$KEY" ] || { echo "error: KEY is required" >&2; usage; }
[ -f "$KEY" ] || { echo "error: key file '$KEY' not found" >&2; exit 1; }
command -v gh >/dev/null 2>&1 || { echo "error: gh CLI not found; install it and run 'gh auth login'" >&2; exit 1; }
command -v go >/dev/null 2>&1 || { echo "error: go not found" >&2; exit 1; }
[ -f release/update-pubkey.txt ] || { echo "error: release/update-pubkey.txt not found (run from repo root)" >&2; exit 1; }

if [ -n "$(git status --porcelain)" ]; then
	echo "error: working tree is dirty; commit or stash changes before releasing" >&2
	exit 1
fi

echo "==> Fetching tags from origin"
git fetch --tags origin

HEAD_SHA="$(git rev-parse HEAD)"
if ! git branch -r --contains "$HEAD_SHA" | grep -q 'origin/'; then
	echo "error: HEAD ($HEAD_SHA) is not pushed to origin; run 'git push' first" >&2
	exit 1
fi

if [ -n "$REQ_VERSION" ]; then
	VERSION="$REQ_VERSION"
	case "$VERSION" in
	v[0-9]*.[0-9]*.[0-9]*) ;;
	*) echo "error: VERSION '$VERSION' must look like vX.Y.Z (e.g. v0.3.1)" >&2; exit 1 ;;
	esac
else
	LATEST="$(git tag -l 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname | head -n 1)"
	if [ -z "$LATEST" ]; then
		VERSION="v0.1.0"
	else
		BASE="${LATEST#v}"
		MAJOR="${BASE%%.*}"
		REST="${BASE#*.}"
		MINOR="${REST%%.*}"
		PATCH="${REST#*.}"
		PATCH="${PATCH%%-*}"
		VERSION="v${MAJOR}.${MINOR}.$((PATCH + 1))"
	fi
	echo "==> Auto-bumped version: ${LATEST:-none} -> ${VERSION}"
fi

if git rev-parse -q --verify "refs/tags/$VERSION" >/dev/null 2>&1; then
	echo "error: tag $VERSION already exists; bump VERSION explicitly" >&2
	exit 1
fi

REPO="$(gh repo view --json nameWithOwner -q .nameWithOwner)"
echo "==> Building binaries for $VERSION ($HEAD_SHA) on $REPO"
rm -rf dist/wa-transcriber-linux-* dist/SHA256SUMS dist/manifest.json dist/manifest.json.ed25519
make dist VERSION="$VERSION"

echo "==> Writing SHA256SUMS"
(cd dist && sha256sum wa-transcriber-linux-* > SHA256SUMS)

echo "==> Generating manifest.json"
MANIFEST_ARGS="-dist dist -version $VERSION -out dist/manifest.json"
if [ -n "$MIN_FROM" ]; then
	MANIFEST_ARGS="$MANIFEST_ARGS -min-from $MIN_FROM"
fi
if [ -n "$IMAGES_DIR" ]; then
	[ -d "$IMAGES_DIR" ] || { echo "error: IMAGES directory '$IMAGES_DIR' not found" >&2; exit 1; }
	MANIFEST_ARGS="$MANIFEST_ARGS -images $IMAGES_DIR"
fi
# shellcheck disable=SC2086
go run ./tools/wat-manifest $MANIFEST_ARGS

echo "==> Signing manifest.json and verifying against release/update-pubkey.txt"
go run ./tools/wat-sign \
	-key "$KEY" \
	-pubkey release/update-pubkey.txt \
	-in dist/manifest.json \
	-out dist/manifest.json.ed25519

set -- \
	dist/wa-transcriber-linux-armv6 \
	dist/wa-transcriber-linux-armv7 \
	dist/wa-transcriber-linux-arm64 \
	dist/wa-transcriber-linux-amd64 \
	dist/SHA256SUMS \
	dist/manifest.json \
	dist/manifest.json.ed25519

if [ -n "$IMAGES_DIR" ]; then
	for img in beagle.img cubie.img rpi1.img rpi2.img; do
		if [ -f "$IMAGES_DIR/$img" ]; then
			set -- "$@" "$IMAGES_DIR/$img"
		fi
	done
fi

echo "==> Publishing GitHub release $VERSION with signed manifest"
gh release create "$VERSION" \
	--repo "$REPO" \
	--target "$HEAD_SHA" \
	--title "$VERSION" \
	--generate-notes \
	"$@"

git fetch --tags origin

echo "==> Done: https://github.com/$REPO/releases/tag/$VERSION"
