# Contributing

## Setup

Install the Git hooks and dependencies:

```sh
npm ci
go tool lefthook install
```

This installs the `commit-msg` hook that enforces Conventional Commits locally.

## Checks

Run these before opening a pull request:

```sh
CGO_ENABLED=1 go test -race -shuffle=on -count=1 ./...
go build ./...
golangci-lint run ./...
npx prettier --check .
```

CI runs the build, lint, and test checks on every pull request.

## Commits and pull requests

Use [Conventional Commits](https://www.conventionalcommits.org/) for commit messages and pull
request titles, in the form `<type>: <description>` with types `build`, `chore`, `ci`, `docs`,
`feat`, `fix`, `perf`, `refactor`, `revert`, `style`, `test`.

- Description: imperative present tense, lowercase, no trailing period.
- Body: optional; explain why, not what. Skip it for small self-explanatory changes.

Pull requests require the `lint`, `build`, `test`, and `pr-title` checks to pass and are merged with
squash.

## Documentation

The docs site lives in [`docs/`](./docs/). To run it locally:

```sh
cd docs
npm ci
npm run dev
```

## Questions

Open an issue for bugs, ideas, or larger changes before starting work.
