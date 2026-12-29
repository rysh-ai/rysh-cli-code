---
name: review
version: 1
vars: [pr]
---
Review pull request {{pr}} against its base branch. List correctness bugs first, then risky changes and
missing tests, each with file:line and one line on why it matters. Do not change any file.
