#!/usr/bin/env bash
#
# gen-windows-manifests.sh: make the winget and scoop manifests for one
# release's Windows zip from that release's checksums.txt (T3-3).
#
#   packaging/gen-windows-manifests.sh --version X.Y.Z --checksums checksums.txt --out DIR
#
# Writes DIR/winget/manifests/r/RyshAI/Rysh/X.Y.Z/ (version, installer and
# en-US locale manifests, winget-pkgs layout) and DIR/scoop/ry.json. The zip is
# https://packages.rysh.ai/releases/vX.Y.Z/ry_windows_amd64.zip; its sha256 is
# the one line for ry_windows_amd64.zip in checksums.txt. Offline: reads the
# file it is given, fetches nothing. Refuses (and writes nothing) on a version
# that is not X.Y.Z, a missing/duplicate/malformed zip line, or a version dir
# that already exists. Publishing is a release step (docs: the t3-ship report).
set -euo pipefail

BASE="https://packages.rysh.ai/releases"
ZIP="ry_windows_amd64.zip"
die() { echo "gen-windows-manifests: $*" >&2; exit 1; }

VERSION="" SUMS="" OUT=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --version)   VERSION="${2:-}"; shift 2 ;;
    --checksums) SUMS="${2:-}"; shift 2 ;;
    --out)       OUT="${2:-}"; shift 2 ;;
    *) die "unknown argument: $1" ;;
  esac
done
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "--version must be X.Y.Z (got '${VERSION}')"
[[ -n "$OUT" ]] || die "--out is required"
[[ -f "$SUMS" ]] || die "no checksums file: '${SUMS}'"

n=$(awk -v z="$ZIP" '$2 == z || $2 == "*" z' "$SUMS" | wc -l | tr -d ' ')
[[ "$n" == 1 ]] || die "$SUMS names $ZIP $n times; want exactly once"
HASH=$(awk -v z="$ZIP" '$2 == z || $2 == "*" z { print $1 }' "$SUMS")
[[ "$HASH" =~ ^[0-9a-f]{64}$ ]] || die "the sha256 for $ZIP is not 64 lowercase hex"
HASH_UP=$(tr 'a-f' 'A-F' <<<"$HASH")

URL="$BASE/v$VERSION/$ZIP"
W="$OUT/winget/manifests/r/RyshAI/Rysh/$VERSION"
S="$OUT/scoop"
[[ -e "$W" ]] && die "$W exists; not overwriting it"

T="$(mktemp -d)"; trap 'rm -rf "$T"' EXIT
SCHEMA="https://aka.ms/winget-manifest"
MV="1.9.0"

cat > "$T/RyshAI.Rysh.yaml" <<YAML
# yaml-language-server: \$schema=$SCHEMA.version.$MV.schema.json
PackageIdentifier: RyshAI.Rysh
PackageVersion: $VERSION
DefaultLocale: en-US
ManifestType: version
ManifestVersion: $MV
YAML

cat > "$T/RyshAI.Rysh.installer.yaml" <<YAML
# yaml-language-server: \$schema=$SCHEMA.installer.$MV.schema.json
PackageIdentifier: RyshAI.Rysh
PackageVersion: $VERSION
InstallerType: zip
NestedInstallerType: portable
NestedInstallerFiles:
  - RelativeFilePath: ry.exe
    PortableCommandAlias: ry
MinimumOSVersion: 10.0.17763.0
Installers:
  - Architecture: x64
    InstallerUrl: $URL
    InstallerSha256: $HASH_UP
ManifestType: installer
ManifestVersion: $MV
YAML

cat > "$T/RyshAI.Rysh.locale.en-US.yaml" <<YAML
# yaml-language-server: \$schema=$SCHEMA.defaultLocale.$MV.schema.json
PackageIdentifier: RyshAI.Rysh
PackageVersion: $VERSION
PackageLocale: en-US
Publisher: PeraLabs Ltd (Rysh AI)
PublisherUrl: https://rysh.ai
PackageName: rysh
PackageUrl: https://rysh.ai
License: Proprietary (ry End User Licence Agreement, EULA.txt in the zip)
Copyright: Copyright (c) 2026 PeraLabs Ltd (trading as Rysh AI)
ShortDescription: Agentic development environment (rysh.ai private build)
Moniker: ry
Tags:
  - cli
  - terminal
  - agents
ManifestType: defaultLocale
ManifestVersion: $MV
YAML

cat > "$T/ry.json" <<JSON
{
    "version": "$VERSION",
    "description": "Agentic development environment (rysh.ai private build)",
    "homepage": "https://rysh.ai",
    "license": {
        "identifier": "Proprietary",
        "url": "https://rysh.ai"
    },
    "notes": "The licence (EULA.txt) and READ-ME-FIRST-WINDOWS.md are in \$dir.",
    "architecture": {
        "64bit": {
            "url": "$URL",
            "hash": "$HASH"
        }
    },
    "bin": "ry.exe",
    "autoupdate": {
        "architecture": {
            "64bit": {
                "url": "$BASE/v\$version/$ZIP",
                "hash": {
                    "url": "$BASE/v\$version/checksums.txt"
                }
            }
        }
    }
}
JSON

mkdir -p "$W" "$S"
mv "$T"/RyshAI.Rysh*.yaml "$W/"
mv "$T/ry.json" "$S/ry.json"
echo "gen-windows-manifests: $VERSION -> $W (3 files), $S/ry.json (sha256 from $(basename "$SUMS"))"
