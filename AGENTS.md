## Linting

Always run lint checks after making changes:

```sh
golangci-lint run ./...
npx --yes prettier@3.10.3 --check .
```

Let `golangci-lint` automatically wrap lines: do NOT manually wrap them.
