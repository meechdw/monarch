---
name: conventional-commits
description:
  Formats git commit messages using this repository's Conventional Commits standard. Always use
  before running git commit.
---

This repository uses conventional commits with the following form:

```
<type>: <description>

<body>
```

## Type

- `build` Commits that affect build-related components such as build tools, dependencies, project
  version, ...
- `chore` Commits that represent tasks like initial commit, modifying `.gitignore`, ...
- `docs` Commits that exclusively affect documentation
- `feat` Commits that add, adjust or remove a feature to/of/from the API or UI
- `fix` Commits that fix an API or UI bug of a preceded `feat` commit
- `ops` Commits that affect operational aspects like infrastructure (IaC), deployment scripts, CI/CD
  pipelines, backups, monitoring, or recovery procedures, ...
- `perf` Commits are special type of `refactor` commits that specifically improve performance
- `refactor` Commits that rewrite or restructure code without altering API or UI behavior
- `revert`: A code change that neither fixes a bug nor adds a feature
- `style` Commits that address code style (e.g., white-space, formatting, missing semi-colons) and
  do not affect application behavior
- `test` Commits that add missing tests or correct existing ones

## Description

The `description` contains a concise description of the change.

- The description is a **mandatory** part
- Use the imperative, present tense: "change" not "changed" nor "changes"
  - Think of `This commit will...` or `This commit should...`
- **Do not** capitalize the first letter
- **Do not** end the description with a period (`.`)

## Body

The `body` should include the motivation for the change and contrast this with previous behavior.

- The body is an **optional** part
- Use the imperative, present tense: "change" not "changed" nor "changes"
- Include a body when the reason isn't obvious from the description and diff
- Explain why, not what; omit it for small self-explanatory changes
