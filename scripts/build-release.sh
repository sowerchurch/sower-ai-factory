#!/bin/sh
set -eu

out=${1:-}
commit=${2:-${GITHUB_SHA:-}}
[ -n "$out" ] || { echo "usage: $0 OUTPUT_DIR [COMMIT_SHA]" >&2; exit 2; }
[ -f "$(dirname -- "$0")/../setup.sh" ] || { echo "setup.sh is required" >&2; exit 1; }
case "$commit" in *[!0-9a-fA-F]*|'') echo "invalid commit SHA" >&2; exit 1;; esac
[ "${#commit}" -eq 40 ] || { echo "commit SHA must be 40 characters" >&2; exit 1; }
commit=$(printf '%s' "$commit" | tr 'A-F' 'a-f')
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
mkdir -p "$out"
out=$(CDPATH= cd -- "$out" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

for target in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64; do
  os=${target%_*}
  arch=${target#*_}
  bin="$tmp/sower-factory"
  (cd "$root" && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
    -ldflags "-X main.version=$commit -X main.commit=$commit" -o "$bin" ./cmd/sower-factory)
  (cd "$tmp" && COPYFILE_DISABLE=1 tar -czf "$out/sower-factory_${target}.tar.gz" sower-factory)
  rm -f "$bin"
done
cp "$root/setup.sh" "$out/setup.sh"
chmod 755 "$out/setup.sh"
cd "$out"
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum sower-factory_linux_amd64.tar.gz sower-factory_linux_arm64.tar.gz sower-factory_darwin_amd64.tar.gz sower-factory_darwin_arm64.tar.gz setup.sh > SHA256SUMS
elif command -v shasum >/dev/null 2>&1; then
  shasum -a 256 sower-factory_linux_amd64.tar.gz sower-factory_linux_arm64.tar.gz sower-factory_darwin_amd64.tar.gz sower-factory_darwin_arm64.tar.gz setup.sh > SHA256SUMS
else
  echo "sha256sum or shasum is required" >&2
  exit 1
fi
