#!/bin/sh
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
mkdir -p "$tmp/mock" "$tmp/fixture" "$tmp/home with spaces" "$tmp/bin with spaces"
printf '#!/bin/sh\necho fixture\nprintf ran >>"$MARKER"\n' >"$tmp/fixture/sower-factory"
chmod +x "$tmp/fixture/sower-factory"
for name in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64; do
 tar -czf "$tmp/fixture/sower-factory_$name.tar.gz" -C "$tmp/fixture" sower-factory
done
hash_file() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'; else shasum -a 256 "$1" | awk '{print $1}'; fi; }
make_sums() { (cd "$tmp/fixture" && : >SHA256SUMS && for a in sower-factory_*.tar.gz; do hash_file "$a" | awk -v f="$a" '{print $1 "  " f}' >>SHA256SUMS; done); }
make_sums
cat >"$tmp/mock/curl" <<'MOCK'
#!/bin/sh
set -eu
out= url= proto= redir=
while [ "$#" -gt 0 ]; do
 case "$1" in
  --proto) [ "${2-}" = '=https' ] || exit 90; proto=yes; shift 2;;
  --proto-redir) [ "${2-}" = '=https' ] || exit 91; redir=yes; shift 2;;
  -o) out=$2; shift 2;; https://*) url=$1; shift;; *) shift;;
 esac
done
[ "$proto" = yes ] && [ "$redir" = yes ] || exit 92
case "$url" in
 https://github.com/sowerchurch/sower-ai-factory/releases/latest/download/*) [ "${EXPECT_PIN:-0}" = 0 ] || exit 93;;
 https://github.com/sowerchurch/sower-ai-factory/releases/download/build-0123456789012345678901234567890123456789/*) [ "${EXPECT_PIN:-0}" = 1 ] || exit 94;;
 *) exit 95;;
esac
printf '%s\n' "$url" >>"$CURL_LOG"
case "$url" in */SHA256SUMS) src=$FIXTURE/SHA256SUMS;; *) src=$FIXTURE/$(basename "$url");; esac
[ "${FAIL_DOWNLOAD:-0}" != 1 ] || exit 96
cp "$src" "$out"
MOCK
cat >"$tmp/mock/uname" <<'MOCK'
#!/bin/sh
case "$1" in -s) printf '%s\n' "${MOCK_OS:-Linux}";; -m) printf '%s\n' "${MOCK_ARCH:-x86_64}";; *) exit 1;; esac
MOCK
cat >"$tmp/mock/mv" <<'MOCK'
#!/bin/sh
case "$1" in -fT|-fh) shift;; esac
exec /bin/mv -f "$@"
MOCK
chmod +x "$tmp/mock/curl" "$tmp/mock/uname" "$tmp/mock/mv"
export PATH="$tmp/mock:$PATH" FIXTURE="$tmp/fixture" HOME="$tmp/home with spaces" MARKER="$tmp/marker" CURL_LOG="$tmp/curl.log" TMPDIR="$tmp"
assert_clean() { [ -z "$(find "$tmp" -name 'sower-factory-install.*' -o -name '.sower-factory.*' | grep -v '^$' || :)" ]; }
run_ok() { : >"$CURL_LOG"; env "$@" sh "$root/setup.sh" ${PIN_ARGS:-} >/dev/null; }
# Four OS/architecture mappings, output installs a harmless fixture but is never executed.
for spec in 'Linux x86_64 linux_amd64' 'Linux aarch64 linux_arm64' 'Darwin x86_64 darwin_amd64' 'Darwin arm64 darwin_arm64'; do
 set -- $spec; INSTALL_DIR="$tmp/bin with spaces" MOCK_OS=$1 MOCK_ARCH=$2 sh "$root/setup.sh" >/dev/null
 grep -q "sower-factory_$3.tar.gz" "$CURL_LOG"
 [ -x "$tmp/bin with spaces/sower-factory" ]
done
# fresh default, update, pinned URL and explicit version.
target="$HOME/.local/bin/sower-factory"
sh "$root/setup.sh" >/dev/null
[ -x "$target" ] && [ ! -e "$MARKER" ]
# Installer works when read from stdin and gives actionable, shell-quoted PATH guidance.
custom="$tmp/path with 'quote"
guidance=$(INSTALL_DIR="$custom" sh <"$root/setup.sh")
printf '%s\n' "$guidance" | grep -F "export PATH='$tmp/path with '\\''quote':\"\$PATH\""
guidance=$(INSTALL_DIR="$custom" PATH="$custom:/usr/bin:/bin" sh <"$root/setup.sh")
if printf '%s\n' "$guidance" | grep -q 'export PATH='; then echo 'unexpected PATH guidance for existing destination' >&2; exit 1; fi
printf old-bytes >"$target"
EXPECT_PIN=1 sh "$root/setup.sh" --version build-0123456789012345678901234567890123456789 >/dev/null
[ -x "$target" ] && grep -q '/releases/download/build-0123456789012345678901234567890123456789/' "$CURL_LOG"
fail_preserving() {
 printf 'preserve-me' >"$target"
 if "$@" >/dev/null 2>&1; then echo "unexpected success: $*" >&2; exit 1; fi
 [ "$(cat "$target")" = preserve-me ] || { echo 'failed install changed target' >&2; exit 1; }
 assert_clean
}
fail_preserving env FAIL_DOWNLOAD=1 sh "$root/setup.sh"
# checksum missing, duplicate, malformed, and mismatched digest.
cp "$tmp/fixture/SHA256SUMS" "$tmp/good-sums"
printf 'bad\n' >"$tmp/fixture/SHA256SUMS"; fail_preserving sh "$root/setup.sh"
cp "$tmp/good-sums" "$tmp/fixture/SHA256SUMS"
asset=sower-factory_linux_amd64.tar.gz
awk -v a="$asset" '$2==a {print; next} {print}' "$tmp/good-sums" >"$tmp/fixture/SHA256SUMS"
grep "$asset" "$tmp/good-sums" >>"$tmp/fixture/SHA256SUMS"; fail_preserving sh "$root/setup.sh"
printf 'xyz  %s\n' "$asset" >"$tmp/fixture/SHA256SUMS"; fail_preserving sh "$root/setup.sh"
printf '%064d  %s\n' 1 "$asset" >"$tmp/fixture/SHA256SUMS"; fail_preserving sh "$root/setup.sh"
# Archive entry attacks; re-sign each fixture so validation reaches tar inspection.
archive="$tmp/fixture/$asset"
make_bad_archive() { tar -czf "$archive" -C "$tmp/attack" "$1"; make_sums; }
for kind in symlink hardlink traversal extra directory fifo; do
 rm -rf "$tmp/attack"; mkdir "$tmp/attack"; printf payload >"$tmp/attack/sower-factory"
 case "$kind" in
  symlink) rm "$tmp/attack/sower-factory"; ln -s /etc/passwd "$tmp/attack/sower-factory"; name=sower-factory;;
  hardlink) mv "$tmp/attack/sower-factory" "$tmp/attack/other"; ln "$tmp/attack/other" "$tmp/attack/sower-factory"; name=sower-factory;;
  traversal) name=../attack/sower-factory;;
  extra) printf extra >"$tmp/attack/extra"; tar -czf "$archive" -C "$tmp/attack" sower-factory extra; name=extra;;
  directory) rm "$tmp/attack/sower-factory"; mkdir "$tmp/attack/sower-factory"; name=sower-factory;;
  fifo) rm "$tmp/attack/sower-factory"; mkfifo "$tmp/attack/sower-factory"; name=sower-factory;;
 esac
 if [ "$kind" = hardlink ]; then tar -czf "$archive" -C "$tmp/attack" other sower-factory
 elif [ "$kind" = traversal ]; then tar -P -czf "$archive" -C "$tmp/attack" "$name"
 elif [ "$kind" != extra ]; then tar -czf "$archive" -C "$tmp/attack" "$name"; fi
 make_sums; fail_preserving sh "$root/setup.sh"
done
# Restore valid payload for destination and argument rejection checks.
make_sums
mkdir -p "$tmp/destdir/sower-factory"; fail_preserving env INSTALL_DIR="$tmp/destdir" sh "$root/setup.sh"; rmdir "$tmp/destdir/sower-factory"
mkdir -p "$tmp/symlinkdest" "$tmp/linkparent"; printf linked >"$tmp/linkparent/real"; ln -s "$tmp/linkparent/real" "$tmp/symlinkdest/sower-factory"
fail_preserving env INSTALL_DIR="$tmp/symlinkdest" sh "$root/setup.sh"
[ "$(cat "$tmp/linkparent/real")" = linked ]
fail_preserving env INSTALL_DIR=relative sh "$root/setup.sh"
fail_preserving sh "$root/setup.sh" --version build-bad
fail_preserving env MOCK_OS=FreeBSD sh "$root/setup.sh"
fail_preserving env MOCK_ARCH=mips sh "$root/setup.sh"
[ ! -e "$MARKER" ]
echo 'installer adversarial tests passed'
