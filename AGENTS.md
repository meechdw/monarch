# AGENTS.md

## Skills

### Issue tracker

Issues live in GitHub Issues for meechdw/monarch, managed with the `gh` CLI. See
`docs/agents/issue-tracker.md`.

### Triage labels

Default five-role triage vocabulary (needs-triage, needs-info, ready-for-agent, ready-for-human,
wontfix). See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: `GLOSSARY.md` and `docs/adr/` at the repo root. See `docs/agents/domain.md`.

## Commits

Use Conventional Commits in the form `<type>: <description>` with types `build`, `chore`, `ci`,
`docs`, `feat`, `fix`, `perf`, `refactor`, `revert`, `style`, `test`. Pull request titles use the
same format.

- Description: imperative present tense, lowercase, no trailing period.
- Body: optional; explain why, not what. Skip it for small self-explanatory changes.

## Linting

Always run lint checks after making changes:

```sh
golangci-lint run ./...
npx prettier --check .
```

Let `golangci-lint` automatically wrap lines: do NOT manually wrap them.
