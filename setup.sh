#!/bin/sh
set -eu
fail() { printf 'sower-factory installer: %s\n' "$*" >&2; exit 1; }
usage() { printf '%s\n' 'Usage: setup.sh [--help] [--version build-<full40hexsha>]' 'Installs sower-factory from latest release by default.' 'INSTALL_DIR is the absolute binary destination (default: $HOME/.local/bin).' 'After installation, run: sower-factory web --project-dir /absolute/path/to/repository'; }
version=latest
while [ "$#" -gt 0 ]; do
 case "$1" in --help|-h) usage; exit 0;; --version) [ "$#" -ge 2 ] || fail '--version requires a tag'; version=$2; shift 2;; *) fail "unknown option: $1";; esac
done
case "$version" in
 latest) base=https://github.com/sowerchurch/sower-ai-factory/releases/latest/download;;
 build-*) sha=${version#build-}; case "$sha" in ''|*[!0123456789abcdefABCDEF]*) fail 'invalid build tag';; esac; [ "${#sha}" -eq 40 ] || fail 'invalid build tag'; base="https://github.com/sowerchurch/sower-ai-factory/releases/download/$version";;
 *) fail 'version must be latest or build-<full40hexsha>';;
esac
os=$(uname -s); machine=$(uname -m)
case "$os" in Linux) platform=linux;; Darwin) platform=darwin;; *) fail "unsupported operating system: $os";; esac
case "$machine" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) fail "unsupported architecture: $machine";; esac
asset="sower-factory_${platform}_${arch}.tar.gz"
command -v curl >/dev/null 2>&1 || fail 'curl is required'; command -v tar >/dev/null 2>&1 || fail 'tar is required'
dest=${INSTALL_DIR:-"${HOME:?HOME must be set}/.local/bin"}
case "$dest" in /*) ;; *) fail 'INSTALL_DIR must be an absolute path';; esac
mkdir -p "$dest" || fail "cannot create install directory: $dest"
target=$dest/sower-factory
[ ! -d "$target" ] || fail "destination is a directory: $target"
[ ! -L "$target" ] || fail "destination is a symlink: $target"
if [ "$platform" = darwin ]; then command -v shasum >/dev/null 2>&1 || fail 'shasum is required'; hash_file() { shasum -a 256 "$1" | awk '{print $1}'; }
else command -v sha256sum >/dev/null 2>&1 || fail 'sha256sum is required'; hash_file() { sha256sum "$1" | awk '{print $1}'; }; fi
tmp=$(mktemp -d "${TMPDIR:-/tmp}/sower-factory-install.XXXXXX") || fail 'cannot create temporary directory'
stage=
cleanup() { [ -z "$stage" ] || rm -f "$stage"; rm -rf "$tmp"; }
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' "$base/$asset" -o "$tmp/$asset" || fail "download failed: $asset"
curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' "$base/SHA256SUMS" -o "$tmp/SHA256SUMS" || fail 'download failed: SHA256SUMS'
expected=$(awk -v f="$asset" '$2==f {n++; h=$1} END {if(n==1) print h; else exit 1}' "$tmp/SHA256SUMS") || fail "checksum entry missing or duplicated: $asset"
case "$expected" in ''|*[!0123456789abcdefABCDEF]*) fail "malformed checksum for $asset";; esac
[ "${#expected}" -eq 64 ] || fail "malformed checksum for $asset"
actual=$(hash_file "$tmp/$asset") || fail 'cannot calculate checksum'
[ "$actual" = "$expected" ] || fail "checksum mismatch for $asset"
tar -tzf "$tmp/$asset" >"$tmp/names" || fail 'invalid archive'
[ "$(wc -l <"$tmp/names" | tr -d ' ')" = 1 ] || fail 'archive must contain exactly one entry'
[ "$(awk 'NR==1 {print; exit}' "$tmp/names")" = sower-factory ] || fail 'archive must contain only root sower-factory'
tar -tvzf "$tmp/$asset" >"$tmp/details" || fail 'invalid archive'
awk 'NR==1 {if(substr($1,1,1)!="-" || $NF!="sower-factory") exit 1; n++} END {if(n!=1) exit 1}' "$tmp/details" || fail 'archive entry must be a regular file'
mkdir "$tmp/extract" || fail 'cannot stage archive'
tar -xzf "$tmp/$asset" -C "$tmp/extract" || fail 'cannot extract archive'
[ -f "$tmp/extract/sower-factory" ] && [ ! -L "$tmp/extract/sower-factory" ] || fail 'archive binary is not a regular file'
stage=$(mktemp "$dest/.sower-factory.XXXXXX") || fail "cannot stage installation in $dest"
cp "$tmp/extract/sower-factory" "$stage" && chmod 755 "$stage" || fail 'cannot prepare installation'
[ ! -d "$target" ] || fail "destination became a directory: $target"
[ ! -L "$target" ] || fail "destination became a symlink: $target"
if [ "$platform" = linux ]; then mv -fT "$stage" "$target" || fail 'cannot install sower-factory'
else mv -fh "$stage" "$target" || fail 'cannot install sower-factory'; fi
stage=
printf 'Installed sower-factory to %s\n' "$target"
case ":${PATH:-}:" in
 *:"$dest":*) ;;
 *) quoted_dest=$(printf '%s' "$dest" | sed "s/'/'\\\\''/g")
    printf "Add this to your shell to run sower-factory:\nexport PATH='%s':\"\$PATH\"\n" "$quoted_dest";;
esac
