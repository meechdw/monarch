# Contributing

## Setup

Install tooling dependencies:

```sh
npm ci
```

## Commits and pull requests

This repository uses [Conventional Commits](https://www.conventionalcommits.org/) for pull request
titles, and optionally for commit messages. Run the following command to install the `commit-msg`
hook that enforces Conventional Commits locally:

```sh
go tool lefthook install
```

Use the form `<type>: <description>` with types `build`, `chore`, `ci`, `docs`, `feat`, `fix`,
`perf`, `refactor`, `revert`, `style`, `test`.

- Description: imperative present tense, lowercase, no trailing period.
- Body: optional; explain why, not what. Skip it for small self-explanatory changes.

## CI

The following checks run on every pull request:

- `build`: All Go code builds successfully.
  ```sh
  go build ./...
  ```
- `lint`: All code passes lint checks.
  ```sh
  golangci-lint run ./...
  npx prettier --check .
  ```
- `pr-title`: The PR title follows Conventional Commits.
  ```sh
  printf '%s\n' "$PR_TITLE" | npx commitlint
  ```
- `test`: All tests pass.
  ```sh
  CGO_ENABLED=1 go test -race -shuffle=on -count=1 ./...
  ```

## Documentation

The docs site lives in [`docs/`](./docs/). To run it locally:

```sh
cd docs
npm ci
npm run dev
```
