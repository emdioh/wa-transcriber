#!/bin/sh
#
# Build all (or selected) board OS images, stage their 160 MB rootfs.ext4 slot
# images, and publish a signed GitHub release (binaries + images + manifest).
#
# Called by `make release-images`:
#   make release-images KEY=$HOME/wat-update.key
#   make release-images VERSION=v0.3.3 KEY=$HOME/wat-update.key
#   make release-images KEY=$HOME/wat-update.key BOARDS="cubie rpi1"
#   make release-images VERSION=v0.4.0 KEY=$HOME/wat-update.key MIN_FROM=v0.3.0
#
# Requirements:
#   - Clean git working tree, HEAD pushed to origin.
#   - Private key matching release/update-pubkey.txt (verified BEFORE building).
#   - Authenticated gh CLI (`gh auth status`).

set -eu

KEY="${1:-}"
REQ_VERSION="${2:-}"
MIN_FROM="${3:-}"
BOARDS="${4:-bbb cubie rpi1 rpi2}"

usage() {
	cat >&2 <<'EOF'
usage:
  make release-images KEY=$HOME/wat-update.key
  make release-images VERSION=v0.3.3 KEY=$HOME/wat-update.key [MIN_FROM=v0.2.0] [BOARDS="bbb cubie rpi1 rpi2"]
EOF
	exit 1
}

[ -n "$KEY" ] || { echo "error: KEY is required" >&2; usage; }
[ -f "$KEY" ] || { echo "error: key file '$KEY' not found" >&2; exit 1; }
command -v gh >/dev/null 2>&1 || { echo "error: gh CLI not found; install it and run 'gh auth login'" >&2; exit 1; }
command -v go >/dev/null 2>&1 || { echo "error: go not found" >&2; exit 1; }
command -v make >/dev/null 2>&1 || { echo "error: make not found" >&2; exit 1; }
[ -f release/update-pubkey.txt ] || { echo "error: release/update-pubkey.txt not found (run from repo root)" >&2; exit 1; }

if [ -n "$(git status --porcelain)" ]; then
	echo "error: working tree is dirty; commit or stash changes before releasing" >&2
	exit 1
fi

# Validate board names upfront before spending time on builds.
for b in $BOARDS; do
	case "$b" in
	bbb | cubie | rpi1 | rpi2) ;;
	*) echo "error: unknown board '$b' (expected: bbb cubie rpi1 rpi2)" >&2; exit 1 ;;
	esac
done

echo "==> Verifying signing key matches release/update-pubkey.txt"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT
printf 'keycheck\n' > "$STAGE/.probe"
go run ./tools/wat-sign \
	-key "$KEY" \
	-pubkey release/update-pubkey.txt \
	-in "$STAGE/.probe" \
	-out "$STAGE/.probe.sig"
rm -f "$STAGE/.probe" "$STAGE/.probe.sig"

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
	*) echo "error: VERSION '$VERSION' must look like vX.Y.Z (e.g. v0.3.3)" >&2; exit 1 ;;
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

echo "==> Building ARM Go binaries with VERSION=$VERSION"
rm -rf dist/wa-transcriber-linux-*
make build-arm6 build-arm7 VERSION="$VERSION"

# Maximum slot size (160 MiB): catch accidentally staging sdcard.img (~369 MB).
MAX_ROOT_BYTES=$((160 * 1024 * 1024))

for b in $BOARDS; do
	echo "==> Building board image: $b (VERSION=$VERSION)"
	make -C os "$b" VERSION="$VERSION"

	rootfs=""
	for f in "os/_output/$b/images/rootfs.ext4" "os/_output/$b/images/rootfs.ext2"; do
		if [ -f "$f" ]; then
			rootfs="$f"
			break
		fi
	done
	if [ -z "$rootfs" ]; then
		echo "error: no rootfs.ext4/rootfs.ext2 produced for board '$b'" >&2
		exit 1
	fi

	size="$(wc -c < "$rootfs" | tr -d '[:space:]')"
	if [ "$size" -gt "$MAX_ROOT_BYTES" ]; then
		echo "error: $rootfs is $size bytes (> 160 MiB slot limit)" >&2
		exit 1
	fi

	case "$b" in
	bbb)   asset="beagle.img" ;;
	cubie) asset="cubie.img" ;;
	rpi1)  asset="rpi1.img" ;;
	rpi2)  asset="rpi2.img" ;;
	esac

	echo "==> Staging $rootfs -> $asset ($size bytes)"
	cp "$rootfs" "$STAGE/$asset"
done

echo "==> Publishing full signed release $VERSION (binaries + images)"
sh tools/release-binary.sh "$KEY" "$VERSION" "$MIN_FROM" "$STAGE"
