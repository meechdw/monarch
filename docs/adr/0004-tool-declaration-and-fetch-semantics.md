# Tool declaration and fetch semantics

A **Tool** is a named tool declaration with a required `fetch` source and an optional ordered list
of `path` directories (default empty) exposed relative to the tool root. All tool declarations in
the effective config are fetched eagerly during preparation on each machine into a per-machine local
cache under `${XDG_CACHE_HOME:-~/.cache}/monarch`, verified only by an optional user-supplied
`verify` shell command, and mounted read-only into action sandboxes at `/monarch/tools/<name>`.
Tools are not stored in the shared CAS; fetching from declared `https://` URLs outside sandboxes is
enough because a cold worker pays the same download-and-extract cost either way, and local caching
avoids adding non-action artifacts, upload paths, GC references, and S3 egress to the CAS.

## Considered Options

- **Shared CAS storage for tools**: would support internet-isolated workers and survive upstream URL
  disappearance, but gives no cold-worker speedup and couples tool fetching with CAS layout and GC.
  Rejected in favour of a per-machine local cache with outbound HTTPS on misses.
- **Lazy per-selected-action fetching**: avoids downloading unused declarations from broad shared
  imports, but selective `use` imports already control declaration scope, and eager parallel
  fetching is simpler and keeps shell hooks and cache warm-up uniform. Rejected in favour of eager
  fetching of all declared tools.
- **Mandatory built-in checksum/verifier types**: rejected because Linux already supplies tools such
  as `sha256sum`, ecosystems have incompatible integrity schemes (such as Go dirhash), and encoding
  them in core creates a verification subsystem. `verify` is an optional user shell command with no
  verification records or built-in hashing.
- **Archive-byte digest as tool identity**: rejected because repacking or mirroring the same tree
  changes the archive hash and causes needless cache misses. Identity is the extracted-tree digest
  plus `path` entries; archive SHA-256 only addresses downloaded bytes.
- **Draft platform keys (`linux/x86-64`, `linux/aarch64`) and mandatory `select`**: replaced with
  Go-style `linux/amd64` and `linux/arm64` exact matches, with `select` optional for a single URL.
- **Default `path: [ "." ]`**: rejected in favour of an empty default, so tools consumed via
  `MONARCH_TOOL_<NAME>` (SDKs, sysroots, libraries) do not shadow ambient executables on `PATH`.

## Consequences

- `fetch` declares either a single `url` or a platform `select` map of URL strings, not both; URLs
  are `https://` only, HTTPS-only redirects are followed, and there are no automatic retries, auth
  headers, or mirrors in v1. A missing current-platform entry is a validation/planning error.
- Archive format is auto-detected by magic bytes for tar (plain, gzip, xz, zstd) and zip;
  `options.extract.strip` strips leading components (default 0), while `options.extract: false`
  stores the raw download under its URL basename or `options.filename` with mode `0755`. Extraction
  rejects absolute paths, `..` traversal, device/special files, and escaping symlinks/hardlinks
  while preserving safe relative symlinks and executable bits, protecting the host during extraction
  before any sandbox exists.
- `verify` runs once per cache miss after extraction and before cache commit, via
  `/bin/bash -euo pipefail -c` on the host with host environment/network, working directory set to
  the extracted tool root, and `MONARCH_TOOL_NAME`, `MONARCH_TOOL_ARCHIVE`, `MONARCH_TOOL_ROOT`, and
  `MONARCH_PLATFORM` set. Non-zero exit discards the temporary tree and fails the fetch with
  captured output; local cache hits skip verification and no verification state is stored.
- The canonical tree digest hashes sorted relative paths, entry types, file contents, executable
  bits, and symlink targets, ignoring mtimes and ownership. Tool identity for action caching is the
  tree digest plus `path` entries. Concurrent fetches for the same artifact are deduplicated, cache
  is checked first, and offline execution succeeds from cache hits but fails clearly on misses
  before scheduling; there is no dedicated offline flag.
- Each `path` entry is normalized, confined to the tool root, and must exist as a directory after
  extraction; entries contribute `<tool-root>/<entry>` to action `PATH` in declaration order (groups
  then task) ahead of system directories, per ADR-0003. Omitted or empty `path` adds nothing to
  `PATH`.
- `MONARCH_TOOL_<NAME>` is an interpolation-only built-in resolving to the tool root (sandbox path
  for actions, host cache path for `live` tasks), with names uppercased and non-alphanumerics
  replaced by `_`; collisions are validation errors. No environment variables are injected
  implicitly.
- Top-level `load` remains an ordered list of declared tools that shell hooks expose in the user's
  shell at the same fetched versions; unknown names are validation errors, and `load` does not
  change what gets fetched. `MONARCH_DOWNLOAD_DIR` remains a separate read-only store for dependency
  downloads produced by language integrations, not tool trees.
