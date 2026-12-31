# Go toolchain, module, and `go get` mechanics for Monarch integration

Research for issue #4. Findings are based on the official Go documentation and the Go 1.27.5 source
tree (the version this repository's `go.mod` targets and the toolchain installed in the research
environment). Inline `S-*` citations link directly to the cited documentation section or Go source;
the full source list is in [Sources](#sources).

## Summary

- `go get` is a lockfile editor, not a build step. Since Go 1.18 it only updates `go.mod`
  requirements (and `go.sum`), after resolving queries. It downloads modules into the developer's
  module cache but does not build/install binaries, does not update `vendor/`, and does not produce
  any Monarch file. Any automatic `go get` flow must therefore watch or react to changes in
  `go.mod`/`go.sum` (and `go.work`/`go.work.sum` in workspaces).
  ([S-mod-ref-get](https://go.dev/ref/mod#go-get);
  [S-get-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modget/get.go))
- The Go module lock state is split across two files: `go.mod` records selected minimum versions
  (including indirect requirements for pruned Go 1.17+ modules) and `go.sum` records cryptographic
  content hashes. Go has no lockfile that lists the full module graph or download URLs.
  ([S-mod-ref-mvs](https://go.dev/ref/mod#minimal-version-selection);
  [S-mod-ref-graph-pruning](https://go.dev/ref/mod#graph-pruning);
  [S-mod-ref-gosum](https://go.dev/ref/mod#go-sum-files))
- `go.sum` hashes are `h1:` directory hashes, not SHA-256 hashes of the raw `.zip` bytes. A module
  zip's compression, ordering, alignment, and metadata are excluded from the hash; two proxies can
  serve different zip bytes for the same valid module content. A CAS keyed on raw artifact bytes is
  not the same identity as a Go module version.
  ([S-mod-ref-auth](https://go.dev/ref/mod#authenticating);
  [S-mod-ref-cache](https://go.dev/ref/mod#module-cache);
  [S-mod-ref-zip](https://go.dev/ref/mod#zip-files);
  [S-dirhash](https://github.com/golang/go/blob/go1.27.5/src/cmd/vendor/golang.org/x/mod/sumdb/dirhash/hash.go))
- `GOPROXY=file://...` is a supported proxy. It must be an absolute `file:///` URL with no host,
  query, or fragment, and its directory tree mirrors the module proxy URL space (which is also the
  layout of `$GOMODCACHE/cache/download`). `GOSUMDB=off` disables checksum-database lookups, but
  `-mod=readonly` builds still fail when a required `go.sum` entry is missing.
  ([S-mod-ref-proxy](https://go.dev/ref/mod#goproxy-protocol);
  [S-mod-ref-env](https://go.dev/ref/mod#environment-variables);
  [S-proxy-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/proxy.go);
  [S-web-url](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/web/url.go);
  [S-mod-ref-auth](https://go.dev/ref/mod#authenticating);
  [S-import-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/import.go))
- `go mod verify` is not a gate on fetched artifacts: it compares files already in the module cache
  against the cache's own `.ziphash` files, skips modules not in the cache, does not use `go.sum`,
  and can download missing `go.mod` files (and write `go.sum` entries). Verification of fetched
  proxy files against `go.sum` must be implemented by `monarch-go verify` (using Go's `h1`
  algorithm) or left to the Go command when it loads the file proxy.
  ([S-mod-ref-verify](https://go.dev/ref/mod#go-mod-verify);
  [S-verify-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modcmd/verify.go);
  [S-mod-ref-download](https://go.dev/ref/mod#go-mod-download))
- The default Go toolchain selection (`GOTOOLCHAIN=auto`) can download and execute a different Go
  toolchain (`golang.org/toolchain@v0.0.1-goVERSION.GOOS-GOARCH`) through `GOPROXY`, requires the
  checksum database, and may rewrite `go`/`toolchain` lines during `go get`. This is the largest
  source of hidden network/executable inputs for a hermetic Go task; pinning `GOTOOLCHAIN=local` and
  keeping the tool version at least the module's `go` line avoids it.
  ([S-toolchain](https://go.dev/doc/toolchain); [S-select](https://go.dev/doc/toolchain#select);
  [S-switch](https://go.dev/doc/toolchain#switch);
  [S-sumdb-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/sumdb.go))
- Go requires writable `GOCACHE` (absolute, never `off`), writable `GOMODCACHE` for normal
  downloads/extraction/locks (a shared cache also creates hidden inputs), writable temporary
  storage, and a sanitized Go environment (`GOENV=off`, explicit `GOPROXY`/`GOMODCACHE`/`GOCACHE`/
  `GOTOOLCHAIN`/`GOSUMDB`, cleared `GOPRIVATE`/`GONOPROXY`/`GOFLAGS` etc.).
  ([S-go-cache](https://go.dev/cmd/go/#hdr-Build_and_test_caching);
  [S-cfg-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cfg/cfg.go);
  [S-cache-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/cache.go);
  [S-mod-ref-env](https://go.dev/ref/mod#environment-variables);
  [S-mod-ref-cache](https://go.dev/ref/mod#module-cache))

## 1. What `go get` actually does

### Command behavior

- `go get` resolves arguments as packages, package patterns, or module paths with optional
  `@version` queries (`@latest`, `@upgrade`, `@patch`, `@none`, branch, revision, or version). With
  no arguments it acts as `.` and therefore defaults to the `@upgrade` query.
  ([S-mod-ref-get](https://go.dev/ref/mod#go-get))
- It resolves version queries against the configured module source (`@v/list`, `@latest`,
  `@v/<version>.info`), runs MVS, and updates the main module's `go.mod` `require` directives so the
  desired versions stay selected. Changing one module can add, upgrade, or downgrade others (and add
  `// indirect` requirements). It also warns about retracted versions and deprecated modules.
  ([S-mod-ref-get](https://go.dev/ref/mod#go-get);
  [S-mod-ref-mvs](https://go.dev/ref/mod#minimal-version-selection);
  [S-query-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/query.go))
- If an argument is a package/pattern, `go get` may download module zips to discover which module
  provides matching packages (`MatchInModule` calls `fetch`, which calls `Download`); it also
  resolves missing imports by querying and downloading candidate modules. Thus a `go get` commonly
  populates both `.mod`/`.info` metadata and `.zip` files in the developer's module cache.
  ([S-get-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modget/get.go);
  [S-search-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/search.go);
  [S-import-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/import.go))
- Since Go 1.18, `go get` does not build or install packages; `-d` is always enabled. The command is
  dedicated to adjusting dependencies in `go.mod`; `go install package@version` is the way to
  install binaries. `go get` requires a main module (`go.mod`).
  ([S-mod-ref-get](https://go.dev/ref/mod#go-get);
  [S-get-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modget/get.go);
  [S-cmd-go-get](https://go.dev/cmd/go/#hdr-Add_dependencies_to_current_module_and_install_them))
- `go get` updates `go.mod` through `WriteGoMod`. Changes may include: `require` lines (direct and
  `// indirect`), the `go` directive (bumped to at least the `go` line of required modules), the
  `toolchain` directive (recording the toolchain that performed the update), and `tool` directives
  for `go get -tool`. It can also remove requirements with `@none` and update `go.mod`
  formatting/comments. ([S-mod-ref-get](https://go.dev/ref/mod#go-get);
  [S-toolchain-get](https://go.dev/doc/toolchain#get);
  [S-writegomod-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/init.go))
- It updates `go.sum` with the `h1:` hashes of `.mod` and `.zip` files that it loaded while
  resolving/checking the requested packages. `go.sum` may legitimately contain extra entries for
  older or unused versions; `go mod tidy` is the command that canonicalizes and trims both files.
  `go get` alone is not a guarantee that every test-only or otherwise unvisited package's sums
  exist. ([S-mod-ref-gosum](https://go.dev/ref/mod#go-sum-files);
  [S-mod-ref-tidy](https://go.dev/ref/mod#go-mod-tidy);
  [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go);
  [S-load-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/load.go))
- `go get` ignores the vendor directory for its own operation and does not update `vendor/`. It
  updates only `go.mod`/`go.sum` in a single module; in a workspace it mostly ignores the workspace
  but may update `go.work`'s `go` line and `go.work.sum`.
  ([S-mod-ref-vendoring](https://go.dev/ref/mod#vendoring);
  [S-toolchain-get](https://go.dev/doc/toolchain#get);
  [S-get-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modget/get.go))

### Version queries and toolchain updates

- Version queries hit the proxy endpoints `@v/list` (versions, not pseudo-versions), `@latest` if no
  suitable version is listed, and `@v/<version>.info` (JSON metadata; `Time` optional), then `.mod`
  and `.zip` for content. Lists and `.info` metadata are not authenticated and may change over time.
  ([S-mod-ref-goproxy](https://go.dev/ref/mod#goproxy-protocol);
  [S-mod-ref-communicating](https://go.dev/ref/mod#communicating-with-proxies);
  [S-proxy-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/proxy.go))
- `go get` can encounter a dependency whose `go.mod` requires a newer Go version. With
  `GOTOOLCHAIN=auto` the command may switch to a newer toolchain, then write the updated `go` and
  `toolchain` lines back to `go.mod`. It also supports explicit `go get go@...` and
  `go get toolchain@...` (and `@none`) queries.
  ([S-toolchain-switch](https://go.dev/doc/toolchain#switch);
  [S-toolchain-get](https://go.dev/doc/toolchain#get))
- `go get` is therefore not a purely local file transformation in the developer environment: it can
  read user configuration (`GOENV`, `go env -w`), use `GOPROXY` with fallback (`direct`, custom
  proxies), consult `GOSUMDB` (default `sum.golang.org`), consult `GOPRIVATE`/`GONOPROXY`/
  `GONOSUMDB`/`GOINSECURE`, and switch toolchains.
  ([S-mod-ref-env](https://go.dev/ref/mod#environment-variables);
  [S-cfg-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cfg/cfg.go);
  [S-toolchain](https://go.dev/doc/toolchain))

### What `go get` does not write

It does not write a `monarch.go_deps.yaml`, a vendor tree, or any lockfile beyond `go.mod`/`go.sum`
(and `go.work`/`go.work.sum` in workspace mode). A plain developer `go get` also does not invoke a
Monarch hook. The observable contract is therefore the changed Go module files.

## 2. Module proxy protocol and file:// layout

### Endpoints and addressing

A module proxy serves GET requests (no query parameters) at:
([S-mod-ref-proxy](https://go.dev/ref/mod#goproxy-protocol))

| Path                             | Meaning                                                         |
| -------------------------------- | --------------------------------------------------------------- |
| `$base/$module/@v/list`          | Known versions, one per line, excluding pseudo-versions         |
| `$base/$module/@v/$version.info` | JSON metadata `{"Version": "...", "Time": "..."}` (`Time` opt.) |
| `$base/$module/@v/$version.mod`  | The module's `go.mod` (synthesized if absent)                   |
| `$base/$module/@v/$version.zip`  | Module zip contents                                             |
| `$base/$module/@latest`          | Latest version metadata (optional endpoint)                     |

- Module paths and versions are case-encoded by replacing each uppercase ASCII letter with `!`
  followed by its lowercase form (so `example.com/M` becomes `example.com/!m`). The `.zip` top-level
  paths must use the unescaped `$module@$version/` prefix.
  ([S-mod-ref-proxy](https://go.dev/ref/mod#goproxy-protocol);
  [S-mod-ref-zip](https://go.dev/ref/mod#zip-files);
  [S-module-escape](https://github.com/golang/go/blob/go1.27.5/src/cmd/vendor/golang.org/x/mod/module/module.go))
- Proxy responses use HTTP-like status semantics even for `file://`: 200 is success; 404/410 mean
  "not available here"; other errors are errors. A `GOPROXY` list separated by commas falls back
  only on 404/410; pipes fall back on any error. `file://` proxies support the same protocol.
  ([S-mod-ref-proxy](https://go.dev/ref/mod#goproxy-protocol);
  [S-mod-ref-env](https://go.dev/ref/mod#environment-variables);
  [S-proxy-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/proxy.go))
- `GOPROXY=file://...` must be a `file` URL containing only path elements (no host, userinfo, query,
  or fragment), and the path must be absolute. A relative URL such as `file://relative/path` parses
  a host and is rejected with "invalid file:// proxy URL with non-path elements".
  ([S-proxy-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/proxy.go);
  [S-web-url](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/web/url.go))
- The draft's `GOPROXY: file://{{MONARCH_DOWNLOAD_DIR}}/proxy.golang.org` is valid only if
  interpolation yields an absolute path (e.g. `file:///cache/.../proxy.golang.org`), properly
  escaped for spaces/`%`/`#`/`?` if those can occur in the download directory.
  ([S-proxy-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/proxy.go);
  [S-web-url](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/web/url.go))
- `GOPROXY=off` disallows all module downloads; `direct` fetches from VCS through `git`/`hg`/etc.
  `GONOPROXY`/`GOPRIVATE` can force matching modules to bypass the proxy even when `GOPROXY` is a
  `file://` URL, because the proxy list implicitly inserts a `noproxy` entry. A hermetic task must
  clear or override those variables (or explicitly allow only file lookup).
  ([S-mod-ref-env](https://go.dev/ref/mod#environment-variables);
  [S-mod-ref-private](https://go.dev/ref/mod#private-modules);
  [S-proxy-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/proxy.go);
  [S-repo-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/repo.go))

### Directory layout and cache correspondence

- The directory layout of `$GOMODCACHE/cache/download` is identical to a proxy URL space, so it can
  be used as a `file://` proxy or copied to become one. Downloaded `.info`, `.mod`, `.zip`,
  `.ziphash`, and transient lock/partial files live under `cache/download/$escapedModule/@v/`.
  ([S-mod-ref-cache](https://go.dev/ref/mod#module-cache);
  [S-mod-ref-proxy](https://go.dev/ref/mod#goproxy-protocol);
  [S-cache-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/cache.go))
- Extracted module source lives at `$GOMODCACHE/$escapedModule@$escapedVersion/`; Go creates these
  directories read-only by default (unless `-modcacherw`), while lock files, `.partial` markers,
  `.ziphash` files, and temporary files are written in `cache/download`.
  ([S-mod-ref-cache](https://go.dev/ref/mod#module-cache);
  [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go);
  [S-cache-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/cache.go))
- Module zips are constrained: at most 500 MiB compressed and 500 MiB uncompressed; `go.mod` and
  `LICENSE` limits of 16 MiB; every file must have the `$module@$version/` prefix; file metadata,
  order, compression, symlinks, and empty directories are not part of the module identity; vendor
  directories and nested modules (subdirectories with `go.mod`) are excluded when Go creates zips;
  paths must be case-fold unique and avoid reserved Windows names.
  ([S-mod-ref-zip](https://go.dev/ref/mod#zip-files))
- `.mod` and `.zip` content is authenticated by `go.sum`/checksum database; `@v/list`, `@latest`,
  and `.info` responses are not authenticated and may change over time.
  ([S-mod-ref-communicating](https://go.dev/ref/mod#communicating-with-proxies);
  [S-mod-ref-gosum](https://go.dev/ref/mod#go-sum-files))

## 3. `GOMODCACHE`, authentication, `go.sum`, `go mod download`, and `go mod verify`

### Download and authentication flow

- `go.sum` lines are `path version hash`; a version ending in `/go.mod` pins only that module's
  `go.mod` file, otherwise it pins the module zip contents. The only supported hash algorithm is
  `h1:` (SHA-256 based). Missing hashes cause a lookup in the checksum database unless disabled or
  excluded by `GOPRIVATE`/`GONOSUMDB`; conflicting hashes are a fatal security error.
  ([S-mod-ref-gosum](https://go.dev/ref/mod#go-sum-files);
  [S-mod-ref-auth](https://go.dev/ref/mod#authenticating);
  [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go))
- `h1:` is the `dirhash.Hash1` value: sort file names, hash each file with SHA-256, format
  `<hex-sha256>  <filename>\n` per file, SHA-256 the concatenation, and base64-encode with `h1:`
  prefix. For a zip, file names are the archive entry names (including the `$module@$version/`
  prefix); for a `.mod` file, Go hashes a synthetic one-file tree named `go.mod`. Zip ordering,
  compression, timestamps, and alignment are ignored.
  ([S-mod-ref-auth](https://go.dev/ref/mod#authenticating);
  [S-dirhash](https://github.com/golang/go/blob/go1.27.5/src/cmd/vendor/golang.org/x/mod/sumdb/dirhash/hash.go);
  [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go))
- When downloading a module zip, Go writes it to the module cache, computes its `h1` hash, checks it
  against `go.sum` (and checksum database if enabled), stores the hash in `ziphash`, and only then
  extracts it. If the hash is wrong, the downloaded file is discarded and not added to the cache.
  When using a cached module, Go checks the cached `ziphash` against the main module's `go.sum`; it
  avoids re-hashing the zip unless the `ziphash` is missing or invalid.
  ([S-mod-ref-auth](https://go.dev/ref/mod#authenticating);
  [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go);
  [S-cache-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/cache.go))
- With `GOSUMDB=off` (or a module excluded via `GONOSUMDB`/`GOPRIVATE`), Go accepts and caches
  unrecognized hashes without consulting the sum database. It still rejects a downloaded file whose
  computed hash conflicts with an existing `go.sum` entry.
  ([S-mod-ref-auth](https://go.dev/ref/mod#authenticating);
  [S-mod-ref-database](https://go.dev/ref/mod#checksum-database);
  [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go))
- In a `-mod=readonly` build (the default when not vendoring), missing `go.sum` entries for a module
  needed to load packages or `go.mod` files are errors; the Go command does not silently accept
  them, even with `GOSUMDB=off`. It reports messages such as
  `missing go.sum entry for module providing package ...` or `missing go.sum entry for go.mod file`.
  ([S-import-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/import.go);
  [S-modfile-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/modfile.go);
  [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go);
  [S-mod-ref-build](https://go.dev/ref/mod#build-commands))
- In contrast, commands that are allowed to modify module files can add sums. For example,
  `go mod download path@version` (explicit argument) updates `go.mod`/`go.sum`; with `GOSUMDB=off`
  it can add an unverified hash to `go.sum`. `-mod=mod` similarly allows Go to update `go.mod` and
  `go.sum`. A hermetic build must not run in a mode that permits these writes against the source
  tree.
  ([S-download-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modcmd/download.go);
  [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go);
  [S-mod-ref-build](https://go.dev/ref/mod#build-commands))
- `go mod download` with explicit arguments resolves and downloads those modules; `all` selects
  every module in the build list; with no arguments on Go 1.17+ it downloads the modules explicitly
  required by the main module (for Go 1.16 and lower it downloads all transitive requirements),
  while still loading the module graph to fetch dependency `go.mod` files. Without arguments it does
  not save zip sums for the downloaded modules, and explicit arguments do save sums.
  ([S-download-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modcmd/download.go);
  [S-mod-download-help](https://go.dev/cmd/go/#hdr-Download_modules_to_local_cache))
- `DownloadModule` fetches `.info` (`InfoFile`), `.mod` (`GoModFile`/`GoModSum`), and `.zip`
  (`DownloadZip`/`Download`); therefore a file proxy serving `go mod download` must include `.info`
  as well as `.mod` and `.zip` for each module it downloads (or the task must avoid commands that
  request `.info`). `.info` is not authenticated by `go.sum`; for a pinned canonical version a
  deterministic minimal `.info` with the matching `Version` is sufficient per the proxy protocol.
  ([S-download-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modcmd/download.go);
  [S-mod-ref-proxy](https://go.dev/ref/mod#goproxy-protocol);
  [S-query-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/query.go))
- `go mod verify` only checks that files already in the local module cache match the cache's
  recorded `ziphash` (it hashes the zip and extracted directory). It skips modules not downloaded,
  does not compare against `go.sum`, and may download `go.mod` files for MVS and add missing
  `go.sum` entries. An empty cache yields "all modules verified". It is not a substitute for
  checking fetched proxy artifacts against `go.sum`.
  ([S-mod-ref-verify](https://go.dev/ref/mod#go-mod-verify);
  [S-verify-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modcmd/verify.go))

### `GOMODCACHE` behavior

- Default location is `$GOPATH/pkg/mod` (`GOMODCACHE` overrides); the cache is shared across
  projects on a machine and concurrent Go commands coordinate with file locks. The module cache is
  unlimited and not auto-trimmed; `go clean -modcache` removes it.
  ([S-mod-ref-cache](https://go.dev/ref/mod#module-cache);
  [S-cmd-go-cache](https://go.dev/cmd/go/#hdr-Build_and_test_caching))
- `GOMODCACHE` must be absolute (`checkCacheDir` rejects relative paths) and is created if missing.
  The Go command writes lock files, `.partial` markers, `.ziphash` files, and extracted read-only
  module directories there; a read-only cache is only viable if every module and metadata file is
  already completely populated and no command needs locking or new extraction.
  ([S-cache-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/cache.go);
  [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go);
  [S-mod-ref-cache](https://go.dev/ref/mod#module-cache))
- `cache/download/sumdb/` holds checksum-database cache data when sumdb is used; `cache/vcs/` holds
  VCS clones for direct fetches. Neither is needed when `GOSUMDB=off` and `GOPROXY=file://...`.
  ([S-mod-ref-cache](https://go.dev/ref/mod#module-cache))

## 4. `GOCACHE` and the Go build cache

- `GOCACHE` is the build cache (`go help cache`), distinct from the module cache; default is
  `$XDG_CACHE_HOME/go-build` or `$HOME/.cache/go-build` (via `os.UserCacheDir`). It must be an
  absolute path; `GOCACHE=off` is fatal (build cache required since Go 1.12). It stores 256
  subdirectories with action entries (`<id>-a`) pointing at content-addressed output files
  (`<outputid>-d`). ([S-go-cache](https://go.dev/cmd/go/#hdr-Build_and_test_caching);
  [S-cache-default](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cache/default.go);
  [S-cache-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/cache.go))
- Cache action keys incorporate the Go toolchain version salt, command line/build flags,
  environment, input file contents, and tool executable contents; output files are keyed by unsalted
  SHA-256 of the output. The cache is concurrently safe on a local filesystem but not on a shared
  network filesystem; it trims old entries by access time and `go clean -cache` clears it.
  ([S-cache-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/cache.go);
  [S-cache-hash](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cache/hash.go);
  [S-cmd-go-cache](https://go.dev/cmd/go/#hdr-Build_and_test_caching))
- The build cache is not a correctness input: an empty/fresh cache must produce the same result. Go
  documents one correctness gap: it does not detect changes to C libraries used by cgo; use `-a` or
  clear cache when C libraries change. `GODEBUG=gocacheverify=1` audits cache reuse.
  ([S-cmd-go-cache](https://go.dev/cmd/go/#hdr-Build_and_test_caching);
  [S-go-cache](https://go.dev/cmd/go/#hdr-Build_and_test_caching))
- For Monarch, `GOCACHE` must be writable (it is opened and populated on every Go build/test) and
  should not be treated as a fetched input. A fresh per-action cache is safe but slower; a shared
  cache is an optimization with content-addressed keys, but for cgo tasks and strict hermetic
  isolation it can hide undeclared system library dependencies. Monarch's own action cache may make
  a shared Go build cache redundant.
  ([S-cmd-go-cache](https://go.dev/cmd/go/#hdr-Build_and_test_caching);
  [S-cache-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/cache.go))

## 5. `GOTOOLCHAIN` and toolchain downloads

- Starting in Go 1.21 a distribution includes a bundled Go toolchain (standard library, compiler,
  tools); the `go` command selects a toolchain from `GOTOOLCHAIN` and the main module/workspace `go`
  and `toolchain` lines. The default in standard toolchains is `GOTOOLCHAIN=auto` (set in
  `$GOROOT/go.env` unless overridden in the process env or user `go/env`).
  ([S-toolchain](https://go.dev/doc/toolchain);
  [S-toolchain-gotoolchain](https://go.dev/doc/toolchain#GOTOOLCHAIN);
  [S-cfg-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cfg/cfg.go))
- With `local`, Go always uses the bundled toolchain and refuses a module/workspace whose `go` line
  requires a newer version. With `auto` (or `path`), Go compares `toolchain`/`go` lines against the
  default toolchain; if a newer one is needed it first looks in `PATH` for `go<version>`, then
  downloads a toolchain module. `path` disables download fallback.
  ([S-toolchain-select](https://go.dev/doc/toolchain#select);
  [S-toolchain-switch](https://go.dev/doc/toolchain#switch);
  [S-select-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/toolchain/select.go))
- Toolchains are packaged as a normal module: module path `golang.org/toolchain`, version
  `v0.0.1-goVERSION.GOOS-GOARCH` (for the host OS/arch). Go downloads and extracts it through the
  configured `GOPROXY` into `GOMODCACHE`, marks its executables executable, and executes its
  `bin/go`. Toolchain checksums are not normally written to `go.sum` because the needed toolchain
  depends on host default/OS/arch; downloads are checked against the checksum database, and
  `GOPRIVATE`/ `GONOSUMDB` do not exempt them. The documentation states toolchain downloads fail for
  lack of verification when `GOSUMDB=off`.
  ([S-toolchain-download](https://go.dev/doc/toolchain#download);
  [S-select-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/toolchain/select.go);
  [S-sumdb-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/sumdb.go))
- Go 1.27.5 source contains a narrow exception: for a single `file://` `GOPROXY` (no comma/pipe) the
  checksum-database requirement for `golang.org/toolchain` is bypassed (also a proxy.golang.org
  self-test exception). Thus a mirrored toolchain zip can be downloaded from a file proxy with
  `GOSUMDB=off`, but this is an internal source-level exception, not the documented contract, and
  still requires the exact toolchain zip in the proxy plus writable module cache; do not rely on it
  as the integrity mechanism.
  ([S-sumdb-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/sumdb.go);
  [S-toolchain-download](https://go.dev/doc/toolchain#download))
- When a command such as `go get` encounters a dependency requiring a newer Go version, it obtains
  the available toolchain list from the `golang.org/toolchain` repository (via `GOPROXY` list
  endpoints), chooses a supported candidate, switches, and writes the updated `go` and `toolchain`
  lines to `go.mod` (unless `GOTOOLCHAIN=local`).
  ([S-toolchain-switch](https://go.dev/doc/toolchain#switch);
  [S-switch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/toolchain/switch.go);
  [S-toolchain-repo](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/toolchain.go))
- For a hermetic task, `GOTOOLCHAIN=local` plus a declared Go toolchain at least as new as the
  module's `go` line is the least surprising configuration. If toolchain switching is desired,
  Monarch must declare/fetch the exact platform-specific toolchain module (and any `@v/list` needed
  for automatic candidate selection) and treat executing it as a declared tool input.
  ([S-toolchain-select](https://go.dev/doc/toolchain#select);
  [S-select-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/toolchain/select.go);
  [S-switch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/toolchain/switch.go))

## 6. Vendoring

- `go mod vendor` writes `vendor/` containing copies of packages needed to build/test packages in
  the main module, plus `vendor/modules.txt` listing packages and module versions. With Go >=1.14 in
  `go.mod` and a `vendor/` directory present, build commands default to `-mod=vendor`; the command
  checks that module versions in `vendor/modules.txt` are consistent with `go.mod` and errors if
  `go.mod` changed since vendoring. ([S-mod-ref-vendoring](https://go.dev/ref/mod#vendoring);
  [S-mod-ref-mod-vendor](https://go.dev/ref/mod#go-mod-vendor);
  [S-init-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/init.go))
- When vendoring is enabled, build/test commands load packages from `vendor/` instead of accessing
  the network or module cache; the module cache/proxy are not needed for those build commands.
  However `go mod download`, `go mod tidy`, and `go get` behave normally (they still download/use
  the module cache and query sources). ([S-mod-ref-vendoring](https://go.dev/ref/mod#vendoring);
  [S-mod-ref-mod-vendor](https://go.dev/ref/mod#go-mod-vendor))
- Go does not verify that files in `vendor/` match `go.sum`; it only checks module version
  consistency in `modules.txt`. Integrity of the vendored tree must come from Monarch's
  content-addressed source inputs. ([S-mod-ref-mod-vendor](https://go.dev/ref/mod#go-mod-vendor);
  [S-mod-ref-vendoring](https://go.dev/ref/mod#vendoring))
- `go get` does not update `vendor/`; after a `go get` changes `go.mod`, a subsequent default build
  with a vendor directory fails the `modules.txt` consistency check until `go mod vendor` is run.
  Thus vendoring is not automatically compatible with "just run `go get` and no manual Monarch step"
  unless Monarch regenerates or ignores the vendor directory. It does simplify hermetic fetching
  (all third-party source is ordinary workspace files), but adds a regeneration/write step and loses
  Go's own `go.sum` content check during builds.
  ([S-mod-ref-vendoring](https://go.dev/ref/mod#vendoring);
  [S-mod-ref-get](https://go.dev/ref/mod#go-get);
  [S-init-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/init.go))

## 7. What a hermetic Go build task needs

### Files

- Source inputs: `go.mod`, `go.sum`; `go.work` and `go.work.sum` if workspace mode is used (or set
  `GOWORK=off`); all `.go` files for compiled packages including build-tagged files; `//go:embed`
  assets; cgo inputs (`.c`, `.h`, `#cgo` referenced headers/libraries), assembly (`.s`), `.syso`
  files; `default.pgo` if PGO auto is left enabled; test files and `testdata` needed by test tasks;
  `vendor/` and `vendor/modules.txt` if vendoring. Go command package loading, embed resolution, and
  PGO lookup are part of `load/pkg.go`; `go build` flags document `-pgo=auto`/`default.pgo`.
  ([S-load-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/load.go);
  [S-mod-ref-build](https://go.dev/ref/mod#build-commands);
  [S-mod-ref-vendoring](https://go.dev/ref/mod#vendoring);
  [S-work-build](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/work/build.go))
- With `-buildvcs=false`, `.git` is not needed. With the default `-buildvcs=auto`, if the main
  package, main module, and working directory are in a VCS repository and the VCS tool is on PATH,
  Go invokes `git`/`hg` and stamps revision/time/modified into the binary; otherwise it omits VCS
  info (and with `-buildvcs=true` errors). For deterministic output and no undeclared `.git`/VCS
  tool input, pass `-buildvcs=false`.
  ([S-work-build](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/work/build.go);
  [S-load-vcs](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/load/pkg.go))
- For reproducible outputs, `-trimpath` removes absolute filesystem paths from compiled binaries;
  without it, build directory paths can appear in the output. `-buildvcs=false`, `-trimpath`, and
  explicit `-pgo=off` (if `default.pgo` is not a declared input) are useful default task flags.
  ([S-work-build](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/work/build.go);
  [S-load-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/load.go))

### Fetched inputs and writable paths

- A module proxy mirror directory containing, for every module version Go may need, the immutable
  `.zip` and `.mod` files (and synthesized/deterministic `.info` if `go mod download` or version
  metadata is used; `@v/list` only if toolchain/version queries occur). The mirror itself can be
  read-only. ([S-mod-ref-proxy](https://go.dev/ref/mod#goproxy-protocol);
  [S-download-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modcmd/download.go))
- Writable `GOMODCACHE` (absolute) or an equivalent per-action materialization, because Go writes
  lock files, `.partial`, `.ziphash`, and extracted module trees unless every cache entry is
  pre-populated. Writable `GOCACHE` (absolute, not `off`), always populated/opened. Writable
  temporary directory (`GOTMPDIR` or TMPDIR). If `GOENV` is not `off`, writable user config/cache
  dirs; set `GOENV=off` and explicit paths instead.
  ([S-cache-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/cache.go);
  [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go);
  [S-cache-default](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cache/default.go);
  [S-cfg-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cfg/cfg.go))
- Tool inputs: a complete Go distribution (`GOROOT`, `bin/go`, `pkg/tool/...`, `src`, `pkg/include`
  for cgo as applicable); for cgo/race tests, a declared C compiler/toolchain and `CGO_ENABLED=1`
  (the draft's `go test -race` requires cgo/race support and a C toolchain). No VCS tool is needed
  when `GOPROXY` is file-only and `-buildvcs=false`.
  ([S-work-build](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/work/build.go);
  [S-work-init](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/work/init.go);
  [S-cmd-go-get](https://go.dev/cmd/go/#hdr-Add_dependencies_to_current_module_and_install_them);
  [S-mod-ref-env](https://go.dev/ref/mod#environment-variables))

### Environment

A sanitized Go environment should set/clear at least:
([S-cfg-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cfg/cfg.go);
[S-mod-ref-env](https://go.dev/ref/mod#environment-variables);
[S-cmd-go-env](https://go.dev/cmd/go/#hdr-Environment_variables);
[S-toolchain-gotoolchain](https://go.dev/doc/toolchain#GOTOOLCHAIN))

- `GOENV=off` (otherwise `$XDG_CONFIG_HOME/go/env` / `~/.config/go/env` can override settings); note
  `$GOROOT/go.env` still provides defaults such as `GOTOOLCHAIN`, but process environment wins.
- `GOPROXY=file:///...` (absolute, no `direct`, no fallback), `GOSUMDB=off` (only safe with complete
  `go.sum` and `-mod=readonly`), `GOTOOLCHAIN=local` (or a declared mirrored toolchain),
  `GONOPROXY=`, `GOPRIVATE=`, `GONOSUMDB=`, `GOINSECURE=`, `GOAUTH=off`/empty as applicable,
  `GOVCS=*:off` (prevents any VCS fallback), `GO111MODULE=on`, `GOWORK=off` (unless workspace files
  are declared).
- `GOMODCACHE=/abs/...`, `GOCACHE=/abs/...`, `GOPATH=/abs/...` (so defaults don't leak to `$HOME`),
  `GOTMPDIR=/abs/tmp`, `GOFLAGS=` (clear inherited `-mod=mod`/`-modfile` etc.; set `-mod=readonly`
  explicitly or via flags), `PATH` containing only declared tools, `GOROOT` matching the declared Go
  tool.
- Clear/inherit deliberately: `GOOS`, `GOARCH`, `CGO_ENABLED`, `CC`/`CGO_*`, `GOEXPERIMENT`,
  `GOFIPS140`, `GODEBUG`, telemetry (mode is read from the user config dir; an ephemeral `HOME`/
  `XDG_CONFIG_HOME` keeps telemetry local; `GOTELEMETRY` is a read-only `go env` value, not a
  reliable toggle), `HOME` (ephemeral or explicit), `XDG_CACHE_HOME`/`XDG_CONFIG_HOME`. Sanitizing
  these is necessary for content-addressed action keys to be deterministic across workers.
  ([S-cfg-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cfg/cfg.go);
  [S-load-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/load.go);
  [S-cmd-go-cache](https://go.dev/cmd/go/#hdr-Build_and_test_caching);
  [S-telemetry](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/telemetrycmd/telemetry.go))

### Hidden-input traps

- Shared `GOMODCACHE` can hide an undeclared module dependency: a task may find a module already
  extracted in a shared cache without requesting it from the declared proxy/inputs. It also allows
  write races and lock files through a path shared between nominally hermetic actions. Use an
  isolated/per-action module cache (or make cache access itself a declared, verified input) so
  undeclared dependencies fail. ([S-mod-ref-cache](https://go.dev/ref/mod#module-cache);
  [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go))
- Shared `GOCACHE` can hide changes to undeclared host C libraries in cgo builds; Go's cache is not
  a correctness oracle for system dependencies.
  ([S-cmd-go-cache](https://go.dev/cmd/go/#hdr-Build_and_test_caching))
- Workspace mode can write `go.work.sum` even in read-only build mode; avoid workspace mode or
  precompute and declare `go.work.sum`, and remember `go` searches parent directories for `go.work`
  unless `GOWORK=off`.
  ([S-writegomod-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/init.go);
  [S-mod-ref-workspaces](https://go.dev/ref/mod#workspaces))
- Missing `go.sum` entries fail in readonly builds, but commands like
  `go mod download module@version`, `go get`, or `-mod=mod` can write them; source inputs should be
  read-only and commands restricted to readonly build/test operations in the sandbox.
  ([S-import-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/import.go);
  [S-download-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modcmd/download.go);
  [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go))

## 8. Implications for `monarch-go generate`

What it can observe without network:

- `go.mod`: main module path, `go` and `toolchain` directives, `require` (path, version, direct vs
  `// indirect`), `replace`, `exclude`, `retract`, `tool`, `godebug`, `ignore`. `go.sum`: `h1:`
  hashes for `.zip` and `/go.mod` artifacts, including possibly extra/stale versions. `go.work`/
  `go.work.sum` if workspaces are supported.
  ([S-mod-ref-go-mod-file](https://go.dev/ref/mod#go-mod-file);
  [S-mod-ref-gosum](https://go.dev/ref/mod#go-sum-files);
  [S-mod-ref-workspaces](https://go.dev/ref/mod#workspaces))
- From those, it can derive deterministic fetch declarations for root requirements and their content
  hashes, but not, in general, the complete module graph from `go.mod` alone: MVS reads the `go.mod`
  files of dependencies, including modules whose own requirements may be pruned or transitively
  needed (especially for `go < 1.17`, where the main `go.mod` lists only direct requirements). Go
  1.17+ graph pruning makes the main `go.mod`'s explicit requirements include modules needed to
  build/test the main module, but full-graph commands (`go list -m all`, `go mod download`,
  `go mod verify`) still load dependency `.mod` files that are not derivable from the main `go.mod`
  without fetching them. ([S-mod-ref-graph-pruning](https://go.dev/ref/mod#graph-pruning);
  [S-mod-ref-mvs](https://go.dev/ref/mod#minimal-version-selection);
  [S-download-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modcmd/download.go))
- `replace` handling is mandatory: a `replace old => new@version` means the downloaded/summed module
  is `new@version` (its `.mod`/`.zip` hashes are keyed by the replacement, while the requirement
  names `old`), whereas `replace old => ./dir` is a workspace source input with no fetch and no
  `go.sum` entry. `exclude` changes graph selection. `tool` directives add tool package
  requirements.
  ([S-modfile-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/modfile.go);
  [S-mod-ref-replace](https://go.dev/ref/mod#go-mod-file-replace);
  [S-mod-ref-get](https://go.dev/ref/mod#go-get))
- For each module version, the conventional public proxy URL is
  `https://proxy.golang.org/<escaped module>/@v/<escaped version>.{mod,zip}` (plus `.info` if
  needed). `go.sum` supplies expected `h1` hashes for `.mod` and `.zip`, not raw file hashes. The
  generator can emit URLs, paths, versions, and `h1` expectations, but cannot derive a raw SHA-256
  for a specific zip byte representation from `go.sum`, because Go's identity ignores zip encoding.
  ([S-mod-ref-proxy](https://go.dev/ref/mod#goproxy-protocol);
  [S-mod-ref-auth](https://go.dev/ref/mod#authenticating);
  [S-mod-ref-cache](https://go.dev/ref/mod#module-cache);
  [S-dirhash](https://github.com/golang/go/blob/go1.27.5/src/cmd/vendor/golang.org/x/mod/sumdb/dirhash/hash.go))
- It cannot assume `proxy.golang.org` is the source: private/custom proxies, `GONOPROXY`/`GOPRIVATE`
  modules, direct VCS modules, and local replacements are possible. Either the generated config must
  parameterize/configure the proxy origin(s) and credentials (handled outside sandboxes), or
  generation must reject unsupported sources with a clear error. `.info`/`list` are mutable and
  unauthenticated; prefer deterministic synthesis or omission.
  ([S-mod-ref-private](https://go.dev/ref/mod#private-modules);
  [S-mod-ref-env](https://go.dev/ref/mod#environment-variables);
  [S-mod-ref-proxy](https://go.dev/ref/mod#goproxy-protocol))
- It can read `go` and `toolchain` directives to know the minimum required Go version. If
  `GOTOOLCHAIN=local` with a fixed tool is used, generation should verify the declared tool is new
  enough; if Monarch supports automatic toolchain provisioning, generation must emit the
  platform-specific toolchain artifact/module (and list if needed) or fail clearly rather than
  relying on the developer's `go get` toolchain.
  ([S-toolchain-config](https://go.dev/doc/toolchain#config);
  [S-toolchain-download](https://go.dev/doc/toolchain#download);
  [S-toolchain-get](https://go.dev/doc/toolchain#get))

What it could produce:

- A deterministic, sorted generated config (for example `monarch.go_deps.yaml`) declaring each
  module artifact to fetch and place in the proxy-layout tree under `MONARCH_DOWNLOAD_DIR`, plus
  expected `h1` verification metadata and/or a declaration that `monarch-go verify` will validate
  them against `go.mod`/`go.sum`. Include the hash/identity of `go.mod`/`go.sum`/generator version
  in generated output so stale generated files are detectable.
  ([S-mod-ref-proxy](https://go.dev/ref/mod#goproxy-protocol);
  [S-mod-ref-auth](https://go.dev/ref/mod#authenticating))
- It could also emit/verify environment/tool requirements (proxy base URL, Go version) or only
  dependency declarations, depending on the extension contract. Whatever the schema, output must be
  a pure function of declared inputs/config (no host paths, timestamps, env secrets, or network
  order) so it can be content-addressed and reproduced on workers.

Constraints/bootstrapping:

- `cmd/monarch-go` is itself a Go program. The draft `generate-go` task runs
  `go run ./cmd/monarch-go` with inputs `go.mod`, `go.sum`, `cmd/monarch-go/main.go`; the current
  skeleton imports `github.com/urfave/cli/v3` and `internal/command`. Running it needs the Go tool
  and those module dependencies, which is circular if generation is what declares module
  dependencies for the hermetic graph. Either make the generator/verifier stdlib-only (plus a
  declared Go tool build step), pre-build it as a declared tool, or declare a bootstrap dependency
  set separate from user dependencies.
  ([S-get-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modget/get.go);
  [S-mod-ref-build](https://go.dev/ref/mod#build-commands))
- If `generate` is allowed to run `go` commands that resolve the full graph, it needs those module
  `.mod` files (network/cache access). Under Monarch's "task network denied; tool fetching outside
  sandboxes" constraint, generation must either be offline over `go.mod`/`go.sum` and accept the
  root-require/lazy-loading scope, or be given an explicit verified input cache/fetch phase to
  compute the exact closure. Simply assuming `go.sum` entries equal the needed set is not safe
  because it is a superset with stale entries.
  ([S-mod-ref-graph-pruning](https://go.dev/ref/mod#graph-pruning);
  [S-mod-ref-gosum](https://go.dev/ref/mod#go-sum-files);
  [S-mod-ref-download](https://go.dev/ref/mod#go-mod-download))

## 9. Implications for `monarch-go verify`

- Verification should run against the fetched tree under `MONARCH_DOWNLOAD_DIR` before sandboxed
  builds. It can parse `go.mod`/`go.sum`, enumerate the declared module artifacts, and for each:
  - verify `<escaped module>/@v/<escaped version>.mod` hashes with `Hash1(["go.mod"], content)` and
    matches the `path version/go.mod h1:...` line in `go.sum`;
  - verify `<escaped module>/@v/<escaped version>.zip` with `dirhash.HashZip` (or equivalent) and
    matches the `path version h1:...` line in `go.sum`;
  - reject missing `go.sum` entries, conflicting entries, missing files, malformed versions/paths,
    and zip layout violations; optionally reject unexpected extra files;
  - ignore or deterministically synthesize `.info`/`@v/list`, which are not covered by `go.sum`.
    `.ziphash` is a Go cache file, not part of a fresh proxy mirror; if copied, check it as a hint
    only and still verify against `go.sum`.
    ([S-mod-ref-auth](https://go.dev/ref/mod#authenticating);
    [S-dirhash](https://github.com/golang/go/blob/go1.27.5/src/cmd/vendor/golang.org/x/mod/sumdb/dirhash/hash.go);
    [S-mod-ref-proxy](https://go.dev/ref/mod#goproxy-protocol);
    [S-mod-ref-zip](https://go.dev/ref/mod#zip-files);
    [S-mod-ref-gosum](https://go.dev/ref/mod#go-sum-files))
- It should not shell out to `go mod verify` as its integrity check: that command checks cache
  `ziphash` files rather than `go.sum`, skips undownloaded modules, and can mutate `go.sum`.
  ([S-mod-ref-verify](https://go.dev/ref/mod#go-mod-verify);
  [S-verify-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modcmd/verify.go))
- Because `.mod`/`.zip` hashes are `h1` directory hashes, Monarch's raw-content CAS digest and Go's
  module hash are different things. The fetch/verify layer needs to record and verify the Go `h1`
  expectation (or verify extracted content) in addition to any raw artifact CAS hash; a generator
  cannot compute the raw zip SHA-256 from `go.sum` alone.
  ([S-mod-ref-auth](https://go.dev/ref/mod#authenticating);
  [S-dirhash](https://github.com/golang/go/blob/go1.27.5/src/cmd/vendor/golang.org/x/mod/sumdb/dirhash/hash.go);
  [S-mod-ref-cache](https://go.dev/ref/mod#module-cache))
- `verify` should have no network dependency, no writes to the workspace, and a stable exit
  status/error format. Like `generate`, it is a Go program and needs its own tool/module
  dependencies bootstrapped independently of the modules it verifies. The draft's `verify-go` task
  input group `go-deps` plus `go run ./cmd/monarch-go` has the same self-dependency concern.
  ([S-get-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modget/get.go);
  [S-mod-ref-build](https://go.dev/ref/mod#build-commands))

## 10. Constraints for making `go get` require no manual Monarch step

1. **Trigger on Go's lock files.** `go get` only changes `go.mod`/`go.sum` (and workspace
   `go.work`/`go.work.sum`). Monarch must treat those as the trigger/source of truth and
   automatically re-run generation (or derive fetch inputs inline) before planning; there is no
   Go-side hook to call Monarch. A checked-in generated file will go stale after plain `go get`
   unless Monarch itself regenerates/updates it or treats it as an ignored derived artifact keyed by
   the lock files. ([S-mod-ref-get](https://go.dev/ref/mod#go-get);
   [S-get-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modget/get.go);
   [S-toolchain-get](https://go.dev/doc/toolchain#get))
2. **Keep resolution in Go.** Do not re-resolve versions in Monarch. Generated fetches must pin the
   exact module versions/`h1` hashes from the developer's `go get` output; `go.sum` supplies hashes,
   while selection/graph semantics stay in `go.mod`/Go MVS. Because `go get` can add, upgrade,
   downgrade, remove, and mark indirect requirements, regenerated declarations must be a full
   diff/rebuild, not an append-only list. ([S-mod-ref-get](https://go.dev/ref/mod#go-get);
   [S-mod-ref-mvs](https://go.dev/ref/mod#minimal-version-selection);
   [S-mod-ref-gosum](https://go.dev/ref/mod#go-sum-files))
3. **Handle graph completeness explicitly.** For Go 1.17+ pruned modules, root `go.mod` requirements
   cover packages needed to build/test the main module; lazy loading may need only those modules'
   `.mod` files plus imported package zips. Full-graph commands need additional dependency `.mod`
   files. For go <1.17, transitive closure is not listed in main `go.mod`. If Monarch only fetches
   root requirements, restrict sandbox tasks accordingly and make missing artifacts fail clearly;
   otherwise generation/fetch needs a module-graph resolution phase with `.mod` files available.
   ([S-mod-ref-graph-pruning](https://go.dev/ref/mod#graph-pruning);
   [S-mod-ref-lazy](https://go.dev/ref/mod#lazy-loading);
   [S-download-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modcmd/download.go))
4. **Account for `replace`, `exclude`, and tool directives.** Regeneration must follow module
   replacements to the actual replacement module/version for fetch and `go.sum` lookup, treat local
   directory replacements as workspace source inputs, apply exclusions/selection, and include `tool`
   packages when `go get -tool` is used.
   ([S-modfile-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/modfile.go);
   [S-mod-ref-replace](https://go.dev/ref/mod#go-mod-file-replace);
   [S-mod-ref-get](https://go.dev/ref/mod#go-get))
5. **Do not assume the public proxy or developer environment.** `go get` can use private
   proxies/VCS, `GOPRIVATE`/`GONOPROXY`, authentication, or a different `GOPROXY` setting. The
   generated fetch layer must have a declared proxy policy/config (credentials outside sandboxes);
   otherwise `go get` of such a module cannot flow automatically into hermetic builds.
   ([S-mod-ref-env](https://go.dev/ref/mod#environment-variables);
   [S-mod-ref-private](https://go.dev/ref/mod#private-modules);
   [S-proxy-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/proxy.go);
   [S-repo-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/repo.go))
6. **Track the Go toolchain too.** A plain `go get` can update `go`/`toolchain` directives (for a
   dependency requiring a newer Go) and use a toolchain newer than the tool pinned in
   `monarch.yaml`. With `GOTOOLCHAIN=local` and an older tool, builds then fail; with `auto` and
   `GOSUMDB=off`, they may attempt toolchain download (with the file-proxy exception or a checksum
   error). Either pin/align developer and Monarch Go versions, or let generated config
   provision/select the required toolchain artifact. This decision is part of zero-manual-step
   `go get`. ([S-toolchain-get](https://go.dev/doc/toolchain#get);
   [S-toolchain-select](https://go.dev/doc/toolchain#select);
   [S-toolchain-download](https://go.dev/doc/toolchain#download);
   [S-sumdb-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/sumdb.go))
7. **Watch for incomplete `go.sum` and vendor drift.** Plain `go get` may not add sums for packages
   only reached by other packages/tests that it did not load; those builds will fail readonly with a
   missing `go.sum` entry (the fix is `go mod tidy`/`go get`, a Go-side action). Likewise, if a
   `vendor/` directory exists, `go get` leaves it stale and default builds fail the
   `vendor/modules.txt` consistency check until `go mod vendor` runs. To keep "just `go get`",
   either avoid vendor-dependent tasks / force `-mod=readonly`, or include vendor regeneration in
   the automatic flow.
   ([S-import-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/import.go);
   [S-mod-ref-vendoring](https://go.dev/ref/mod#vendoring);
   [S-mod-ref-get](https://go.dev/ref/mod#go-get);
   [S-mod-ref-tidy](https://go.dev/ref/mod#go-mod-tidy))
8. **Isolate caches and sanitize environment.** A shared `GOMODCACHE` can mask undeclared module
   inputs and needs writes; a shared `GOCACHE` can mask cgo host libraries. Use per-action/ephemeral
   caches (or treat shared caches as verified, non-input accelerators) and set an explicit hermetic
   Go environment; otherwise the graph cannot honestly declare all inputs.
   ([S-mod-ref-cache](https://go.dev/ref/mod#module-cache);
   [S-fetch-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go);
   [S-cmd-go-cache](https://go.dev/cmd/go/#hdr-Build_and_test_caching);
   [S-cfg-src](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cfg/cfg.go))
9. **Keep generated inputs content-addressed and path-independent.** Generated dependency config and
   action keys should include `go.mod`/`go.sum` content, module versions and `h1` hashes, toolchain
   version, and declared source inputs, but not host cache paths, mutable proxy metadata, or
   developer `go env` state. Sandbox paths should be stable or normalized; use
   `-trimpath`/`-buildvcs=false` so absolute paths and VCS state do not leak into outputs.
   ([S-work-build](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/work/build.go);
   [S-load-vcs](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/load/pkg.go);
   [S-cache-hash](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cache/hash.go))

## Sources

Official documentation (Go 1.27 era):

- [Ref mod] [Go Modules Reference](https://go.dev/ref/mod): sections
  [#go-get](https://go.dev/ref/mod#go-get),
  [#go-mod-download](https://go.dev/ref/mod#go-mod-download),
  [#go-mod-verify](https://go.dev/ref/mod#go-mod-verify),
  [#go-mod-tidy](https://go.dev/ref/mod#go-mod-tidy),
  [#go-mod-vendor](https://go.dev/ref/mod#go-mod-vendor),
  [#module-cache](https://go.dev/ref/mod#module-cache),
  [#authenticating](https://go.dev/ref/mod#authenticating),
  [#go-sum-files](https://go.dev/ref/mod#go-sum-files),
  [#checksum-database](https://go.dev/ref/mod#checksum-database),
  [#goproxy-protocol](https://go.dev/ref/mod#goproxy-protocol),
  [#communicating-with-proxies](https://go.dev/ref/mod#communicating-with-proxies),
  [#module-proxy](https://go.dev/ref/mod#module-proxy),
  [#zip-files](https://go.dev/ref/mod#zip-files),
  [#graph-pruning](https://go.dev/ref/mod#graph-pruning),
  [#lazy-loading](https://go.dev/ref/mod#lazy-loading),
  [#minimal-version-selection](https://go.dev/ref/mod#minimal-version-selection),
  [#build-commands](https://go.dev/ref/mod#build-commands),
  [#vendoring](https://go.dev/ref/mod#vendoring), [#workspaces](https://go.dev/ref/mod#workspaces),
  [#private-modules](https://go.dev/ref/mod#private-modules),
  [#environment-variables](https://go.dev/ref/mod#environment-variables).
- [Go Toolchains](https://go.dev/doc/toolchain): [#config](https://go.dev/doc/toolchain#config),
  [#GOTOOLCHAIN](https://go.dev/doc/toolchain#GOTOOLCHAIN),
  [#select](https://go.dev/doc/toolchain#select), [#switch](https://go.dev/doc/toolchain#switch),
  [#download](https://go.dev/doc/toolchain#download), [#get](https://go.dev/doc/toolchain#get).
- [go command documentation](https://go.dev/cmd/go/): build flags and caching
  ([#hdr-Build_and_test_caching](https://go.dev/cmd/go/#hdr-Build_and_test_caching)), environment
  ([#hdr-Environment_variables](https://go.dev/cmd/go/#hdr-Environment_variables)), download
  ([#hdr-Download_modules_to_local_cache](https://go.dev/cmd/go/#hdr-Download_modules_to_local_cache)),
  verify
  ([#hdr-Verify_dependencies_have_expected_content](https://go.dev/cmd/go/#hdr-Verify_dependencies_have_expected_content)).
- Local `go help cache`, `go help environment`, `go help build`, `go help mod download` (Go 1.27.5).

Go source at tag `go1.27.5` (link base `https://github.com/golang/go/blob/go1.27.5/`):

- [`src/cmd/go/internal/modget/get.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modget/get.go)
  (`runGet`, `updateTools`, `checkPackageProblems`, package resolution).
- [`src/cmd/go/internal/modcmd/download.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modcmd/download.go)
  (`runDownload`, `DownloadModule`; no-arg vs explicit sum behavior).
- [`src/cmd/go/internal/modcmd/verify.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modcmd/verify.go)
  (`runVerify`, `verifyMod`, skipping absent modules).
- [`src/cmd/go/internal/modfetch/proxy.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/proxy.go)
  (`proxyList`, `newProxyRepo`, `Versions`, `Stat`, `GoMod`, `Zip`).
- [`src/cmd/go/internal/modfetch/cache.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/cache.go)
  (`CachePath`, `DownloadDir`, `checkCacheDir`, lock/extract layout).
- [`src/cmd/go/internal/modfetch/fetch.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/fetch.go)
  (`Download`, `DownloadZip`, `hashZip`, `checkModSum`, `WriteGoSum`, `goModSum`).
- [`src/cmd/go/internal/modfetch/sumdb.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/sumdb.go)
  (`useSumDB`, checksum database lookups, toolchain exceptions).
- [`src/cmd/go/internal/modfetch/repo.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/repo.go)
  (`lookup`, `GONOPROXY`/`direct`/proxy dispatch).
- [`src/cmd/go/internal/modfetch/toolchain.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modfetch/toolchain.go)
  (`toolchainRepo`, `go@`/`toolchain@` version queries).
- [`src/cmd/go/internal/modload/modfile.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/modfile.go)
  (`Replacement`, `resolveReplacement`, `goModSummary`, `mustHaveSums`).
- [`src/cmd/go/internal/modload/import.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/import.go)
  (`fetch`, `mustHaveSums`, `sumMissingError`).
- [`src/cmd/go/internal/modload/query.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/query.go)
  (`Query`, `queryProxy`, version query endpoints).
- [`src/cmd/go/internal/modload/search.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/search.go)
  (`MatchInModule`, package scanning).
- [`src/cmd/go/internal/modload/load.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/load.go)
  (`WriteGoSum`/trim sum flow during package loading).
- [`src/cmd/go/internal/modload/init.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/modload/init.go)
  (`WriteGoMod`, `UpdateGoModFromReqs`, `commitRequirements`, `mustHaveCompleteRequirements`,
  `keepSums`).
- [`src/cmd/go/internal/cfg/cfg.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cfg/cfg.go)
  (`EnvFile`, `Getenv`, `initEnvCache`, environment defaults).
- [`src/cmd/go/internal/cache/default.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cache/default.go)
  (`DefaultDir`, GOCACHE default/validation).
- [`src/cmd/go/internal/cache/hash.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/cache/hash.go)
  (hash salt/file hash).
- [`src/cmd/go/internal/toolchain/select.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/toolchain/select.go)
  (`Select`, `Exec`, toolchain module download/extraction and exec bit handling).
- [`src/cmd/go/internal/toolchain/switch.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/toolchain/switch.go)
  (`Switcher`, `autoToolchains`, `newerToolchain`).
- [`src/cmd/go/internal/web/url.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/web/url.go)
  and [`web/api.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/web/api.go).
- [`src/cmd/go/internal/work/build.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/work/build.go)
  (`-buildvcs`, `-trimpath`, `-pgo`, `-mod`, `-modfile`, `-overlay` help text).
- [`src/cmd/go/internal/load/pkg.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/internal/load/pkg.go)
  (`setBuildInfo` VCS stamping, embed resolution, PGO profile lookup).
- [`src/cmd/vendor/golang.org/x/mod/sumdb/dirhash/hash.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/vendor/golang.org/x/mod/sumdb/dirhash/hash.go)
  (`Hash1`, `HashZip`, `HashDir`).
- [`src/cmd/vendor/golang.org/x/mod/module/module.go`](https://github.com/golang/go/blob/go1.27.5/src/cmd/vendor/golang.org/x/mod/module/module.go)
  (`EscapePath`, `EscapeVersion`).
- Go command tests illustrating behavior:
  [`mod_download.txt`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/testdata/script/mod_download.txt),
  [`mod_download_toolchain_gosum.txt`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/testdata/script/mod_download_toolchain_gosum.txt),
  [`mod_sum_readonly.txt`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/testdata/script/mod_sum_readonly.txt),
  [`mod_file_proxy.txt`](https://github.com/golang/go/blob/go1.27.5/src/cmd/go/testdata/script/mod_file_proxy.txt).
