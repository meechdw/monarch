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

## Linting

Always run the appropriate lint check(s) after making changes:

```sh
# Go changes
golangci-lint run ./...

# Docs and other non-Go changes
npx prettier --check .
```

Let `golangci-lint` automatically wrap lines: do NOT manually wrap them.

## Commits

Read and follow the commit and PR title conventions in
[CONTRIBUTING.md](./CONTRIBUTING.md#commits-and-pull-requests).
