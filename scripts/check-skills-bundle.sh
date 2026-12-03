#!/usr/bin/env bash
#
# check-skills-bundle.sh — is internal/skillsbundle/rysh-skills.tar exactly the
# rysh-ai/rysh-skills tree at the commit in internal/skillsbundle/PIN?
# (row SK, rr-order-206; security-lead ledger 388 SKL-2)
#
# The client embeds the five rysh skills as one tar (go:embed), because the OSS
# export deletes every *.md outside its keep-list and a raw tree would lose
# SKILL.md. This check is what makes the pin real: every file in the tar must be
# the blob `git ls-tree -r <PIN> skills` names, with the same exec bit, and
# nothing may be missing or extra.
#
# The bundle leaves out the skills' own test and harness scripts (SKL SK-2):
# test_*.py, harness_*.py and *_testing.py. The filter is DROP_RE below, and
# both the tar and the comparison are built from the same kept-path list.
#
# Offline: it reads a local rysh-skills clone and never fetches. If the clone
# does not have the pinned commit, it fails and says so (fetch it yourself).
#
#   scripts/check-skills-bundle.sh [--skills-repo <dir>]          check
#   scripts/check-skills-bundle.sh [--skills-repo <dir>] --write  re-cut the tar
#                                                                 from the PIN
#
# --skills-repo defaults to ../rysh-skills next to this checkout (the monorepo
# layout), else $RYSH_SKILLS_REPO.
#
# Exit 0 = the tar matches the pin. 1 = it does not (each difference named).
# 2 = an input is missing.
set -euo pipefail

here="$(cd "$(dirname "$0")/.." && pwd)"
bundle="$here/internal/skillsbundle"
repo="${RYSH_SKILLS_REPO:-}"
write=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --skills-repo) repo="$2"; shift 2 ;;
    --write) write=1; shift ;;
    -h|--help) sed -n '2,24p' "$0"; exit 0 ;;
    *) echo "check-skills-bundle: unknown argument: $1" >&2; exit 2 ;;
  esac
done
if [[ -z "$repo" ]]; then
  for d in "$here/../rysh-skills" "$here/../../rysh-skills"; do
    [[ -d "$d/.git" || -f "$d/.git" ]] && { repo="$d"; break; }
  done
fi
[[ -n "$repo" && -d "$repo" ]] || { echo "check-skills-bundle: no rysh-skills clone (pass --skills-repo <dir>)" >&2; exit 2; }
[[ -f "$bundle/PIN" ]] || { echo "check-skills-bundle: $bundle/PIN is missing" >&2; exit 2; }

# DROP_RE: the files a user's agent never runs (tests and test harnesses).
DROP_RE='/(test_[^/]*|harness_[^/]*|[^/]*_testing)\.py$'

pin="$(tr -d '[:space:]' < "$bundle/PIN")"
[[ "$pin" =~ ^[0-9a-f]{40}$ ]] || { echo "check-skills-bundle: PIN is not a full 40-hex commit" >&2; exit 1; }
git -C "$repo" cat-file -e "$pin^{commit}" 2>/dev/null || {
  echo "check-skills-bundle: the rysh-skills clone has no commit $pin (fetch it, then re-run)" >&2; exit 2; }

kept() { git -C "$repo" ls-tree -r "$pin" skills | grep -v -E "$DROP_RE"; }

if [[ "$write" -eq 1 ]]; then
  kept | cut -f2 > "$bundle/.kept-paths"
  # shellcheck disable=SC2046
  ( cd "$repo" && git archive --format=tar "$pin" -- $(cat "$bundle/.kept-paths") ) > "$bundle/rysh-skills.tar.new"
  rm -f "$bundle/.kept-paths"
  mv "$bundle/rysh-skills.tar.new" "$bundle/rysh-skills.tar"
  echo "check-skills-bundle: wrote internal/skillsbundle/rysh-skills.tar from $pin"
fi
[[ -f "$bundle/rysh-skills.tar" ]] || { echo "check-skills-bundle: rysh-skills.tar is missing" >&2; exit 2; }

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir "$work/x"
tar -xf "$bundle/rysh-skills.tar" -C "$work/x"

# want: "<exec 0|1> <blob> <path>" from the pin; got: the same from the tar.
kept | while read -r mode type blob path; do
  [[ "$type" == "blob" ]] || { echo "BAD $path is a $type in the pin"; continue; }
  case "$mode" in 100755) x=1 ;; 100644) x=0 ;; *) x="mode-$mode" ;; esac
  echo "$x $blob $path"
done | LC_ALL=C sort > "$work/want"
( cd "$work/x" && find skills -type f | LC_ALL=C sort | while read -r path; do
    if [[ -x "$path" ]]; then x=1; else x=0; fi
    echo "$x $(git hash-object --no-filters "$path") $path"
  done ) | LC_ALL=C sort > "$work/got"
links="$(cd "$work/x" && find . ! -type f ! -type d | wc -l | tr -d ' ')"

if [[ "$links" != "0" ]] || ! diff -u "$work/want" "$work/got" > "$work/diff"; then
  echo "check-skills-bundle: FAIL — rysh-skills.tar is not the rysh-skills tree at $pin"
  [[ "$links" == "0" ]] || echo "  $links entr(y/ies) in the tar are neither files nor directories"
  sed -n '3,$p' "$work/diff" | grep '^[-+]' | sed 's/^-/  missing or different in the tar: /; s/^+/  extra or different in the tar:   /' || true
  exit 1
fi
echo "check-skills-bundle: OK — rysh-skills.tar = rysh-skills $pin ($(wc -l < "$work/want" | tr -d ' ') files, hashes and exec bits)"
