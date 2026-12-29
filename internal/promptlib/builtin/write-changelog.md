---
name: write-changelog
version: 1
vars: [since]
---
Write the changelog for the commits since {{since}}. Group them under Added, Changed and Fixed, one short
line each in plain words for a user, not a developer. Leave out internal refactors and test-only changes.
Do not commit anything.
