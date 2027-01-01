# Language integration extension contract

Monarch core stays language-agnostic through **Integration** declarations: top-level `integrations:`
entries merged through `use` like other declarations and active only where declared. Each
integration declares a required `generate` Bash command, a required `inputs` list of workspace-root
relative globs, and an optional `version` string. Monarch invokes a single pre-graph generator hook
host-side via `/bin/bash -euo pipefail -c` from the workspace root, unsandboxed with the host
environment inherited, network access allowed, and `MONARCH_WORKSPACE_ROOT`, `MONARCH_PROJECT_ROOT`,
`MONARCH_GENERATED_DIR`, and `MONARCH_DOWNLOAD_DIR` injected into the environment. Writes are
contractually confined to the generated directory, the download store, and ephemeral
`HOME`/`TMPDIR`; generated output must be deterministic and portable.

Generation is cached like an action but runs before configuration validation and graph planning. Its
key combines protocol version, integration name, the declaration (`generate`, `inputs`, `version`),
and the resolved input manifest. A per-machine local cache either materializes the integration's
generated directory or runs the generator into a temporary directory, snapshots the output, installs
it atomically, and commits the cache entry. Generated fragments live in the workspace's hidden
`.monarch/<integration>/` directory with `main.yaml` as the implicit entrypoint; fragments may `use`
other files, may declare only `use`, `tools`, `groups`, and `tasks`, and are merged as an implicit
import before explicit `use` imports and local declarations.

There are no separate core fetch or verifier hooks: fetching and verification live inside the
generator or ordinary generated tasks. `MONARCH_DOWNLOAD_DIR` remains the persistent per-machine
dependency store, host-writable by integration generators and read-only to sandboxes via
interpolation, separate from the generation cache.

## Considered Options

- **First-class declaration vs convention or auto-detection**: auto-detecting ecosystems from
  `go.mod`/`package.json` would put language knowledge in core; a pure convention would leave core
  with no declared command, inputs, or generated fragment to load. Rejected in favour of top-level
  `integrations:` declarations.
- **Declarative Bash hook vs fixed executable subcommand protocol**: a fixed `<command> generate
  <dir>` protocol forces wrapper binaries, while a declared shell command matches tool `verify`,
  works for binaries or scripts, and receives paths through environment variables instead of
  positional arguments. Rejected the fixed protocol.
- **Single generator hook vs separate fetch/verify hooks**: extra core-invoked phases would need
  their own lifecycle, caching, and failure semantics for language-specific work. Rejected;
  verification and fetching belong in the generator or generated tasks.
- **Action-like input/output cache vs unconditional generation**: unconditional generation repeats
  expense on every config load, and trigger globs alone lacked output restoration. Rejected in
  favour of declared inputs, a content-addressed generation key, and restorable cached output.
- **Shared CAS vs per-machine local generation cache**: generators run host-side and non-hermetic
  using host toolchains, network, and environment, and workers consume action graphs rather than
  running generators. Rejected shared CAS in favour of a per-machine local cache.
- **Unconditional lock vs no cross-process lock**: a lock adds coordination for rare concurrent
  invocations; deterministic generation with atomic directory installation and immutable cache
  writes is enough, allowing duplicate work with last-writer-wins convergence.
- **Sandboxed generator write confinement vs documented trust**: sandboxing a host hook that needs
  host toolchains, credentials, and network is expensive in v1 and matches tool `verify`, which is
  also trusted host execution. Rejected enforcement for v1.
- **Committed generated files vs derived local outputs**: committed lockfiles remain the source of
  truth, and a fresh machine runs the generator once to seed its cache anyway. Generated fragments
  are hidden derived outputs under `.monarch/`, excluded from source/input globs and normally
  ignored by version control.

## Consequences

- `inputs` is required (explicit `[]` allowed); omission is a validation error because the
  unsandboxed generator cannot detect undeclared reads.
- Cache hits restore missing or differing generated files; force regeneration by changing inputs,
  the declaration, or `version`, or by clearing the local cache entry. Generator behaviour changes
  must bump `version` (or change the command).
- Non-zero generator exit aborts the invocation before validation with captured output, leaving the
  previous generated directory and cache entry untouched. No default timeout exists in v1;
  concurrent runs may duplicate work.
- Generated fragments reject `integrations`, `root`, `dependencies`, and `load`. Their `use` entries
  resolve relative to the fragment and may escape the workspace root, while declaration paths remain
  workspace-root-relative; normal merge semantics apply at lowest precedence.
- A fresh machine or cleared cache re-runs generation; generated files are not trusted on a cache
  miss. `.monarch/<integration>/` is hidden, derived, and normally gitignored.
- `MONARCH_DOWNLOAD_DIR` persists independent of generation cache entries; wiping it requires
  forcing regeneration or clearing the integration cache.
