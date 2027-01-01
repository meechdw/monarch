# Command execution, environment, and interpolation semantics

An **Action**'s command is a Bash script string resolved at action instantiation from `{{...}}`
templates over the task's parameters and generic `MONARCH_*` built-ins, then executed with
`/bin/bash -euo pipefail -c` in its workspace root. Hermetic actions receive a strictly constructed
environment (no host inheritance) whose `PATH` prepends declared tool directories to standard system
directories, while the host filesystem (including `/bin` and `/usr/bin`) is mounted read-only in the
sandbox so ordinary tools such as `mkdir` remain usable. Lifecycle, timeout, cancellation, and
cleanup are owned by the launcher through PID-namespace teardown without cgroups, and logs are
streamed live and stored in CAS for replay on cache hits. A `live: true` task is the explicit,
uncached, non-hermetic escape hatch that runs on the invoking machine with attached stdio.

## Considered Options

- **Shell string vs argv list for `cmd`**: argv exec avoids shell parsing but cannot express the
  multi-line scripts, pipes, and shell control flow the configuration already relies on; `cmd` is
  always a Bash string, with no argv form or per-task shell override in v1.
- **Interpolating environment variables**: rejected because the shell already owns `$VAR`; Monarch
  interpolates only task parameters and built-ins, so `{{...}}` stays deterministic and statically
  checkable. Undefined names and malformed templates are validation errors.
- **Inheriting a sanitized host environment**: rejected in favour of an empty base environment plus
  `PATH`, ephemeral `HOME`/`TMPDIR`, and declared `env` overlays, so ambient host variables cannot
  affect action results.
- **Pinned system root/toolchain**: a full sysroot is large and mostly duplicates work declared
  `tools` already perform; the host root is mounted read-only and treated as trusted ambient input
  outside the cache key, with declared tools able to shadow it.
- **Cgroups for teardown and resource limits**: cgroups are frequently unavailable (read-only or
  undelegated containers) and are unnecessary for kill-all cleanup; PID-namespace teardown is always
  available wherever the sandbox works. Resource limits via cgroups are deferred.
- **`cache: false` vs `live: true`**: an uncached-but-sandboxed flag had no clear use in v1; `live`
  covers the dev-server/REPL/`go run` escape hatch and implies uncached, local-only, unsandboxed,
  and attached stdio.
- **Sandboxing `live` tasks**: rejected because they need network, terminal, host environment, and
  often writes outside declared outputs, and are never cached — so sandboxing provides no cache
  safety while breaking the use case.

## Consequences

- Interpolation is parsed properly, supports `{{{{` for a literal `{{`, and applies to `cmd`, `env`
  values, `inputs.files`, and `outputs`; task names, defaults, and `depends_on` references are not
  templated. Scalar parameters substitute their string as-is; list parameters substitute their
  elements joined by a single space, unquoted.
- Built-in variables `MONARCH_WORKSPACE_ROOT`, `MONARCH_PROJECT_ROOT`, and `MONARCH_DOWNLOAD_DIR`
  exist only for interpolation, not as env vars. `MONARCH_DOWNLOAD_DIR` is an ambient read-only
  content-addressed store, not cache-keyed; generic tooling consumes it, with Go integration as an
  example rather than core support.
- Host system binaries and libraries are ambient inputs outside the cache key; cross-machine
  reproducibility depends on consistent hosts unless a future pinned-root feature is introduced.
- Normal actions have stdin `/dev/null`, no TTY, separate stdout/stderr streams, optional `timeout`,
  and configurable `grace` (default 5s); output is streamed live and cached logs replay on hits.
- Toolchain caches (`GOCACHE`/`GOMODCACHE` and equivalents) live under ephemeral `HOME` and are cold
  per action execution; reusing them across executions is deferred.
