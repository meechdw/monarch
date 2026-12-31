# Agent Guide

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
