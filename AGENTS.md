# Agent Guide

## Commits

Use Conventional Commits in the form `<type>: <description>`, enforced by commitlint through the
`commit-msg` hook. Types: `build`, `chore`, `ci`, `docs`, `feat`, `fix`, `perf`, `refactor`,
`revert`, `style`, `test`.

- The description is mandatory: use the imperative present tense ("change", not "changed" or
  "changes"), lowercase, with no trailing period.
- The body is optional. When included, explain why rather than what, in the imperative present
  tense. Skip it for small self-explanatory changes.
- Run `npm ci` if `node_modules` is missing, otherwise the commit hook cannot find commitlint.

## Linting

Always run lint checks after making changes:

```sh
golangci-lint run ./...
npx prettier --check .
```

Let `golangci-lint` automatically wrap lines: do NOT manually wrap them.

## Documentation

This section applies to the documentation website in the [docs](./docs/).

### Development

When starting the dev server, use background mode:

```
astro dev --background
```

Manage the background server with `astro dev stop`, `astro dev status`, and `astro dev logs`.

### More information

Full documentation: https://docs.astro.build

Consult these guides before working on related tasks:

- [Adding pages, dynamic routes, or middleware](https://docs.astro.build/en/guides/routing/)
- [Working with Astro components](https://docs.astro.build/en/basics/astro-components/)
- [Using React, Vue, Svelte, or other framework components](https://docs.astro.build/en/guides/framework-components/)
- [Adding or managing content](https://docs.astro.build/en/guides/content-collections/)
- [Adding styles or using Tailwind](https://docs.astro.build/en/guides/styling/)
- [Supporting multiple languages](https://docs.astro.build/en/guides/internationalization/)
