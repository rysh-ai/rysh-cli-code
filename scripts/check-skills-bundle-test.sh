#!/usr/bin/env bash
#
# check-skills-bundle-test.sh — RED cases for check-skills-bundle.sh (row SK,
# SKL-2): a throwaway rysh-skills repo and a copy of this checkout's
# internal/skillsbundle; no network, no real clone touched.
set -euo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
t="$(mktemp -d)"
trap 'rm -rf "$t"' EXIT
pass=0 fail=0
ok()  { pass=$((pass + 1)); echo "PASS $1"; }
bad() { fail=$((fail + 1)); echo "FAIL $1"; }

# A fake rysh-skills with two skills and a test file the bundle must drop.
repo="$t/rysh-skills"
mkdir -p "$repo/skills/a/scripts" "$repo/skills/b"
echo "a skill" > "$repo/skills/a/SKILL.md"
echo "print(1)" > "$repo/skills/a/scripts/run.py"
echo "test" > "$repo/skills/a/scripts/test_run.py"
echo "b skill" > "$repo/skills/b/SKILL.md"
git -C "$repo" init -q
git -C "$repo" -c user.name=t -c user.email=t@example.invalid add -A
git -C "$repo" -c user.name=t -c user.email=t@example.invalid commit -q -m one
pin="$(git -C "$repo" rev-parse HEAD)"

# A fake checkout: scripts/ + internal/skillsbundle/ only.
co="$t/co"
mkdir -p "$co/scripts" "$co/internal/skillsbundle"
cp "$here/scripts/check-skills-bundle.sh" "$co/scripts/"
echo "$pin" > "$co/internal/skillsbundle/PIN"
chk() { "$co/scripts/check-skills-bundle.sh" --skills-repo "$repo" "$@" > "$t/out" 2>&1; }

chk --write && ok "write + check a fresh bundle" || bad "write + check a fresh bundle"
tar -tf "$co/internal/skillsbundle/rysh-skills.tar" | grep -q test_run.py && bad "test_*.py left in the bundle" || ok "test_*.py filtered out (SK-2)"

cp "$co/internal/skillsbundle/rysh-skills.tar" "$t/good.tar"

# A changed file.
mkdir "$t/x" && tar -xf "$t/good.tar" -C "$t/x"
echo "changed" > "$t/x/skills/b/SKILL.md"
( cd "$t/x" && tar -cf "$co/internal/skillsbundle/rysh-skills.tar" skills )
chk && bad "a changed file passed" || { grep -q FAIL "$t/out" && ok "a changed file fails"; }

# An extra file.
rm -rf "$t/x" && mkdir "$t/x" && tar -xf "$t/good.tar" -C "$t/x"
echo "extra" > "$t/x/skills/b/extra.md"
( cd "$t/x" && tar -cf "$co/internal/skillsbundle/rysh-skills.tar" skills )
chk && bad "an extra file passed" || ok "an extra file fails"

# A missing file.
rm -rf "$t/x" && mkdir "$t/x" && tar -xf "$t/good.tar" -C "$t/x"
rm "$t/x/skills/a/scripts/run.py"
( cd "$t/x" && tar -cf "$co/internal/skillsbundle/rysh-skills.tar" skills )
chk && bad "a missing file passed" || ok "a missing file fails"

# An exec bit the pin does not have.
rm -rf "$t/x" && mkdir "$t/x" && tar -xf "$t/good.tar" -C "$t/x"
chmod +x "$t/x/skills/a/SKILL.md"
( cd "$t/x" && tar -cf "$co/internal/skillsbundle/rysh-skills.tar" skills )
chk && bad "a new exec bit passed" || ok "a new exec bit fails"

# A pin that is not a full commit, and one the clone does not have.
cp "$t/good.tar" "$co/internal/skillsbundle/rysh-skills.tar"
echo "${pin:0:12}" > "$co/internal/skillsbundle/PIN"
chk && bad "a short pin passed" || ok "a short pin fails"
echo "0000000000000000000000000000000000000000" > "$co/internal/skillsbundle/PIN"
set +e; chk; rc=$?; set -e
[[ "$rc" == 2 ]] && ok "an unknown pin exits 2" || bad "an unknown pin exited $rc"

echo "check-skills-bundle-test: $pass PASS, $fail FAIL"
[[ "$fail" == 0 ]]
