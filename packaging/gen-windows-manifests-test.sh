#!/usr/bin/env bash
#
# gen-windows-manifests-test.sh: packaging/gen-windows-manifests.sh turns one
# release's checksums.txt into a winget manifest set and a scoop manifest for
# ry_windows_amd64.zip (T3-3). Offline: fixtures in a scratch dir, no network,
# no credential. Also checks that the committed manifests under
# packaging/winget and packaging/scoop are exactly what the generator makes
# from the committed checksums file.
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
TMP="$(cd "$(mktemp -d)" && pwd -P)"
G="$HERE/gen-windows-manifests.sh"
pass=0 failn=0
ok()  { echo "ok   $1"; pass=$((pass+1)); }
bad() { echo "FAIL $1"; [[ -n "${2:-}" ]] && sed 's/^/     | /' <<<"$2"; failn=$((failn+1)); }
has() { grep -q -x -F -- "$2" "$1"; }   # has FILE LINE: the exact line is in the file

H=ede699a534b5930b992e8cd0f444f0ea9d9670c48d256d8f1d9cf0fe04ec36fc
HU=$(tr 'a-f' 'A-F' <<<"$H")
good="$TMP/good.txt"
printf '%s  %s\n' \
  d0bcd30d1ffe5a8f501d2e283778541efce93c53496c7db2de2fb1f4279efb57 ry_linux_amd64.tar.gz \
  "$H" ry_windows_amd64.zip \
  14092c2ef1d6d3e13f7e8c3b13bea936707c856e42cd2b1179e50c845a16768f ry_linux_arm64.tar.gz > "$good"

# 1. a good checksums file makes the three winget files and the scoop file
out="$TMP/out1"
if o=$(bash "$G" --version 0.2.22 --checksums "$good" --out "$out" 2>&1); then ok "good input exits 0"; else bad "good input exits 0" "$o"; fi
W="$out/winget/manifests/r/RyshAI/Rysh/0.2.22"
for f in RyshAI.Rysh.yaml RyshAI.Rysh.installer.yaml RyshAI.Rysh.locale.en-US.yaml; do
  [[ -s "$W/$f" ]] && ok "winget $f written" || bad "winget $f written" "$(ls -R "$out" 2>&1)"
done
I="$W/RyshAI.Rysh.installer.yaml"
for l in "PackageIdentifier: RyshAI.Rysh" "PackageVersion: 0.2.22" "InstallerType: zip" "NestedInstallerType: portable" \
         "  - RelativeFilePath: ry.exe" "    PortableCommandAlias: ry" "MinimumOSVersion: 10.0.17763.0" \
         "  - Architecture: x64" "    InstallerUrl: https://packages.rysh.ai/releases/v0.2.22/ry_windows_amd64.zip" \
         "    InstallerSha256: $HU" "ManifestType: installer" "ManifestVersion: 1.9.0"; do
  has "$I" "$l" && ok "installer: $l" || bad "installer: $l" "$(cat "$I" 2>&1)"
done
has "$W/RyshAI.Rysh.yaml" "ManifestType: version" && has "$W/RyshAI.Rysh.yaml" "DefaultLocale: en-US" \
  && ok "version manifest" || bad "version manifest" "$(cat "$W/RyshAI.Rysh.yaml" 2>&1)"
L="$W/RyshAI.Rysh.locale.en-US.yaml"
for l in "PackageLocale: en-US" "ManifestType: defaultLocale" "PackageName: rysh" "Moniker: ry"; do
  has "$L" "$l" && ok "locale: $l" || bad "locale: $l" "$(cat "$L" 2>&1)"
done
S="$out/scoop/ry.json"
if python3 -I -c 'import json,sys
d=json.load(open(sys.argv[1]))
a=d["architecture"]["64bit"]
assert d["version"]=="0.2.22", d["version"]
assert a["url"]=="https://packages.rysh.ai/releases/v0.2.22/ry_windows_amd64.zip", a["url"]
assert a["hash"]==sys.argv[2], a["hash"]
assert d["bin"]=="ry.exe", d["bin"]
au=d["autoupdate"]["architecture"]["64bit"]
assert au["url"]=="https://packages.rysh.ai/releases/v$version/ry_windows_amd64.zip", au
assert au["hash"]["url"]=="https://packages.rysh.ai/releases/v$version/checksums.txt", au
' "$S" "$H" 2>"$TMP/scoop.err"; then ok "scoop ry.json fields"; else bad "scoop ry.json fields" "$(cat "$TMP/scoop.err" "$S" 2>&1)"; fi

# 2. refusals: nothing is written
refuse() {  # refuse NAME ARGS...: exit non-zero and no output dir
  local name="$1"; shift
  local d="$TMP/r-$pass-$failn"
  if o=$(bash "$G" "$@" --out "$d" 2>&1); then bad "refuses $name" "$o"; return; fi
  [[ -e "$d" ]] && bad "refuses $name: wrote $d" "$(ls -R "$d")" || ok "refuses $name"
}
refuse "a v-prefixed version"  --version v0.2.22 --checksums "$good"
refuse "a snapshot version"    --version 0.2.22-SNAPSHOT-abc1234 --checksums "$good"
refuse "no version"            --checksums "$good"
refuse "a missing checksums file" --version 0.2.22 --checksums "$TMP/none.txt"
grep -v windows "$good" > "$TMP/nowin.txt"
refuse "no windows zip line"   --version 0.2.22 --checksums "$TMP/nowin.txt"
{ cat "$good"; grep windows "$good"; } > "$TMP/dup.txt"
refuse "two windows zip lines" --version 0.2.22 --checksums "$TMP/dup.txt"
sed 's/^ede699a5/zzz699a5/' "$good" > "$TMP/badhash.txt"
refuse "a malformed sha256"    --version 0.2.22 --checksums "$TMP/badhash.txt"
sed 's/ry_windows_amd64.zip/ry_windows_amd64.zip.sig/' "$good" > "$TMP/sig.txt"
refuse "only a look-alike name" --version 0.2.22 --checksums "$TMP/sig.txt"

# 3. an existing version dir is never overwritten
if o=$(bash "$G" --version 0.2.22 --checksums "$good" --out "$out" 2>&1); then bad "refuses to overwrite" "$o"; else ok "refuses to overwrite an existing version"; fi
has "$I" "    InstallerSha256: $HU" && ok "first output kept" || bad "first output kept"

# 4. the generator has no network path
if [[ ! -f "$G" ]]; then bad "generator has no network call: no generator"
elif grep -n -E '\b(curl|wget|nc|Invoke-WebRequest)\b' "$G" >/dev/null; then bad "generator has no network call" "$(grep -n -E '\b(curl|wget|nc)\b' "$G")"; else ok "generator has no network call"; fi

# 5. the committed manifests are the generator's output for the committed checksums
C="$HERE/windows-checksums"
v=$(ls "$C" 2>/dev/null | sed -n 's/^checksums-v\([0-9.]*\)\.txt$/\1/p' | sort -V | tail -1)
if [[ -z "$v" ]]; then bad "a committed checksums file exists" "$(ls "$C" 2>&1)"
else
  out5="$TMP/out5"
  bash "$G" --version "$v" --checksums "$C/checksums-v$v.txt" --out "$out5" >/dev/null 2>&1
  d1=$(diff -r "$out5/winget/manifests/r/RyshAI/Rysh/$v" "$HERE/winget/manifests/r/RyshAI/Rysh/$v" 2>&1)
  d2=$(diff "$out5/scoop/ry.json" "$HERE/scoop/ry.json" 2>&1)
  [[ -z "$d1$d2" ]] && ok "committed manifests for $v = generator output" || bad "committed manifests for $v = generator output" "$d1$d2"
fi

echo "passed $pass, failed $failn"
[[ "$failn" -eq 0 ]]
