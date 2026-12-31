# Monarch

Monarch is an ergonomic, performant, deterministic distributed build system for any codebase.

## Why Monarch?

### Minimally invasive

Monarch is designed to fit the way you already work. Build artifacts land at the paths you already
use, so editors, language servers, and other tooling find them where they expect.

The tools a project builds with resolve to the same versions in your tasks as they do in your own
shell, with no wrapper scripts to maintain.

Third-party dependencies can be consumed from your existing lockfiles as pinned inputs, so
resolution stays in the package managers you already run.

### Simple and extensible configuration

There is no build language to learn: configuration files are just YAML. Tasks are described in
plain, declarative configuration that can import shared base files, so settings, toolchains, and
dependencies can be declared once and reused everywhere. Tasks can be as coarse or as fine-grained
as you want to make them.

### Efficient and reliable

Monarch runs your tasks in dependency order, caches every result by content, and reuses that work
across runs and machines, so a build only ever does what actually changed.

Builds are hermetic by design: a task runs in a sandbox where it can only read what it declares, so
an undeclared dependency surfaces as an error instead of silently poisoning the cache, and tasks
with identical inputs reuse the cached result.

## Development

Install the Git hooks and their dependencies:

```sh
npm ci
go tool lefthook install
```

This installs the `commit-msg` hook that enforces Conventional Commits with commitlint. Skipping it
only means you won't get local validation before pushing.
