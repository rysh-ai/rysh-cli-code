#!/usr/bin/env bash
#
# install-verify-test.sh: RG-3 (v0.2.20 go; security-lead ledger 427). The
# installer installs only an archive it has verified: when the checksum list
# cannot be fetched, or no sha256 tool is there to check it, it refuses, like a
# mismatch does. Offline: scripts/install.sh run for real against a file://
# site, into a scratch dir.
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
INST="$HERE/install.sh"
TMP="$(cd "$(mktemp -d)" && pwd -P)"
trap 'chmod -R u+w "$TMP" 2>/dev/null; rm -rf "$TMP"' EXIT
pass=0 failn=0
ok()  { echo "ok   $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1"; [[ -n "${2:-}" ]] && sed 's/^/     | /' <<<"$2"; failn=$((failn+1)); }

# A site with v9.9.9 for every OS/arch the installer can pick, a fake `ry` inside.
SITE="$TMP/site"; REL="$SITE/releases/v9.9.9"; mkdir -p "$REL" "$TMP/pkg"
printf '#!/bin/sh\necho "ry 9.9.9 (test)"\n' >"$TMP/pkg/ry"; chmod +x "$TMP/pkg/ry"
for os in darwin linux; do for arch in amd64 arm64; do
  tar czf "$REL/ry_${os}_${arch}.tar.gz" -C "$TMP/pkg" ry
done; done
(cd "$REL" && shasum -a 256 ry_*.tar.gz >checksums.txt)

# install CASE [PATH]: run install.sh for v9.9.9 from the site into CASE's dir.
install() {
  local c="$1" path="${2:-$PATH}"; mkdir -p "$TMP/$c/bin" "$TMP/$c/home"
  env -i PATH="$path" HOME="$TMP/$c/home" RYSH_BASE_URL="file://$SITE" RYSH_VERSION=9.9.9 \
      RYSH_INSTALL_DIR="$TMP/$c/bin" /bin/sh "$INST" >"$TMP/$c.out" 2>&1
}
installed() { [[ -e "$TMP/$1/bin/ry" || -e "$TMP/$1/home/.local/bin/ry" ]]; }
refuses() {
  local c="$1" what="$2"; shift 2; install "$c" "$@"; local rc=$?
  [[ $rc -ne 0 ]] && ! installed "$c" && grep -q 'ERROR' "$TMP/$c.out" \
    && ok "$what: refused, nothing installed" || bad "$what (exit $rc, installed: $(installed "$c" && echo yes || echo no))" "$(cat "$TMP/$c.out")"
}

install good; rc=$?
[[ $rc -eq 0 ]] && installed good && grep -q 'Checksum OK' "$TMP/good.out" \
  && ok "a verified archive installs" || bad "good install (exit $rc)" "$(cat "$TMP/good.out")"

mv "$REL/checksums.txt" "$TMP/ck"
refuses no-sums "checksums.txt cannot be fetched"
mv "$TMP/ck" "$REL/checksums.txt"

# A PATH with every tool the installer uses but no sha256sum, shasum or openssl.
NB="$TMP/nosha"; mkdir -p "$NB"
for d in /usr/bin /bin; do for f in "$d"/*; do
  b="$(basename "$f")"
  case "$b" in sha256sum|shasum|shasum5*|openssl) continue ;; esac
  [[ -e "$NB/$b" ]] || ln -s "$f" "$NB/$b"
done; done
refuses no-tool "no sha256 tool to check with" "$NB"

cp "$REL/checksums.txt" "$TMP/ck"
awk '{ $1 = "0000000000000000000000000000000000000000000000000000000000000000"; print }' "$TMP/ck" >"$REL/checksums.txt"
refuses mismatch "a checksum mismatch"
mv "$TMP/ck" "$REL/checksums.txt"

# No fail-open branch left: no line that skips verification.
grep -n -i 'skipping.*verif\|skipping checksum' "$INST" >/dev/null \
  && bad "install.sh still has a line that skips verification: $(grep -n -i 'skipping.*verif\|skipping checksum' "$INST" | head -2 | tr '\n' ' ')" \
  || ok "install.sh: no line skips verification"
echo "install-verify-test: $pass passed, $failn failed"
[[ $failn -eq 0 ]]
