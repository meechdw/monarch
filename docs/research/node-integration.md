# Node toolchain and dependency mechanics for Monarch integration

Research for issue #5. Scope: what a hermetic Node task needs from the Node toolchain and the
project's package manager, how dependency state is laid out and mutated, and which facts constrain a
Node integration that updates without a manual Monarch step. Primary sources are the official Node
v24.16.0 release artifact and v24.x documentation, npm documentation bundled with that Node release,
pnpm and Yarn documentation, and local reproductions of npm and pnpm installs.

## Summary of key constraints

- The Node tarball is a full relocatable install tree, not just a binary. `bin/npm`, `bin/npx`, and
  `bin/corepack` are relative symlinks into `lib/node_modules/...`, and their scripts use
  `#!/usr/bin/env node`. Extracting with strip 1 and putting `bin` on `PATH` works only if the rest
  of the tree and its symlinks are preserved, `env`/`node` are on `PATH`, and the host rootfs
  supplies glibc/libstdc++ for the ELF binary. [node-tarball] [node-platforms]
- `node_modules` is generated state, not a single artifact in the lockfile. npm uses hoisted
  physical files plus relative `.bin` symlinks; pnpm uses a hardlinked virtual store plus relative
  symlinks and machine-specific metadata; modern Yarn uses `.pnp.cjs`/`.pnp.loader.mjs` loaders and
  zip archives in `.yarn/cache` with no `node_modules`. A sandbox must preserve symlinks and their
  targets, and node_modules input state must account for platform-specific native packages.
  [npm-folders] [pnpm-layout] [yarn-pnp] [docs-lock]
- Node resolves symlinks to real paths before walking parent `node_modules` directories, so symlink
  targets must remain inside the declared, materialized input tree at their expected paths; simply
  copying symlink files without their targets, or relocating a target outside the sandbox, breaks
  resolution. [node-modules] [node-preserve]
- Package managers write caches outside the workspace (`~/.npm/_cacache`, pnpm's store, Yarn's
  global cache, Corepack's `$HOME/.cache/node/corepack`) and may read user/global npmrc or
  `.yarnrc.yml`. Hermetic tasks cannot rely on those ambient caches or home directories. Offline
  installs work only after the package-manager cache/store is populated; empty-cache
  `npm ci --offline` fails with `ENOTCACHED`, while populated-cache `npm ci --offline` succeeds.
  [npm-cache] [npm-observed] [pnpm-observed] [corepack]
- Install commands are the durable dependency-update trigger. `npm install <pkg>` updates
  `package.json`, `package-lock.json`, and `node_modules`; `npm ci` rewrites `node_modules` but
  never the manifests; `pnpm`/`yarn` similarly update their lockfiles and generated trees. The
  lockfiles carry resolved versions and integrity for all transitive packages, so an integration can
  derive a pinned dependency graph from them without doing version resolution itself. [npm-install]
  [npm-ci] [npm-lockfile] [pnpm-lock] [yarn-install]
- Several files generated inside `node_modules` are non-deterministic (mtimes, absolute paths,
  timestamps): pnpm v12 writes `storeDir` and `prunedAt` into `node_modules/.modules.yaml` and
  absolute project paths plus `mtimeNs`/`ctimeNs` into `node_modules/.pnpm-workspace-state-v1.json`.
  Content-addressing `node_modules` wholesale without filtering these would make otherwise identical
  installs hash differently. [pnpm-observed] [npm-hidden-lockfile]

## 1. Node toolchain artifact

### Tarball layout

The official Node v24.16.0 Linux arm64 tarball (`node-v24.16.0-linux-arm64.tar.xz`, 30,390,352
bytes) extracts to a single top-level directory `node-v24.16.0-linux-arm64/` containing:
[node-tarball]

- `bin/node` — a 121,333,752-byte dynamically linked aarch64 ELF executable.
- `bin/npm -> ../lib/node_modules/npm/bin/npm-cli.js`
- `bin/npx -> ../lib/node_modules/npm/bin/npx-cli.js`
- `bin/corepack -> ../lib/node_modules/corepack/dist/corepack.js`
- `lib/node_modules/npm/` — npm 11.13.0, including its docs and `node-gyp`.
- `lib/node_modules/corepack/` — Corepack 0.35.0.
- `include/node/` — Node headers and `config.gypi`/`common.gypi`.
- `share/doc/node/`, `share/man/man1/node.1`, `CHANGELOG.md`, `LICENSE`, `README.md`.

After stripping the top directory, `lib/node_modules` and `include` must remain siblings of `bin`
for the symlinks to resolve and for `node-gyp` headers to exist. The extracted tree is about 200 MB.
[node-tarball]

`bin/npm` and `bin/npx` point at tiny scripts whose shebang is `#!/usr/bin/env node`; for example
`npm-cli.js` contains `#!/usr/bin/env node` and `require('../lib/cli.js')(process)`. Thus invoking
`npm`/`npx` needs both `node` and a working `/usr/bin/env` visible in the sandbox. [node-tarball]

The release tree also includes `README.md` documentation on verifying downloads using
`SHASUMS256.txt.asc` and a release keyring. The v24.16.0 `SHASUMS256.txt` publishes checksums for
both `linux-x64` and `linux-arm64` `.tar.xz`/`.tar.gz` artifacts, e.g. `524659...` for
`node-v24.16.0-linux-arm64.tar.xz` and `d804845...` for `node-v24.16.0-linux-x64.tar.xz`.
[node-tarball] [node-shasums]

### Platform and runtime dependencies

Official Linux x64 and arm64 binaries are Tier 1 on kernel >= 4.18 and glibc >= 2.28, and require
libstdc++ >= 6.0.25 (`GLIBCXX_3.4.25`), according to Node's platform table and RHEL 8 build notes.
[node-platforms]

Running `ldd bin/node` on the extracted v24.16.0 arm64 binary shows dynamic dependencies on
`libdl.so.2`, `libstdc++.so.6`, `libm.so.6`, `libgcc_s.so.1`, `libpthread.so.0`, and `libc.so.6`,
plus interpreter `/lib/ld-linux-aarch64.so.1`. A hermetic sandbox therefore needs a base rootfs (or
host system library view) providing these libraries; the Node tarball alone is not self-contained.
[node-tarball]

The official Linux tarballs are glibc builds. Node's platform table also lists GNU/Linux with musl
as a separate Tier 2 support line (kernel >= 6.12, musl >= 1.2.5), not satisfied by the glibc
tarball; projects using Alpine/musl need a musl-compatible Node artifact and musl native npm
packages. [node-platforms]

### Bundled package manager and Corepack

The Node 24.16.0 tarball ships npm 11.13.0 and Corepack 0.35.0. Corepack "lets you use Yarn, npm,
and pnpm without having to install them"; it is distributed with Node.js from 14.19.0 up to (but not
including) 25.0.0, and `corepack enable` installs Yarn/pnpm shims on `PATH`. [node-tarball]
[corepack]

Corepack reads the `packageManager` field in `package.json` (and `devEngines.packageManager`) and
downloads/caches a matching package manager version; a range or missing version may require registry
lookup, and Corepack's cache lives at `$HOME/.cache/node/corepack` on non-Windows unless
`COREPACK_HOME` is set. It has an offline workflow (`corepack pack`, `--cache-only`) but without a
populated cache/network it cannot supply pnpm or Yarn. Also, only `bin/corepack` exists in the Node
tarball; `bin/pnpm` and `bin/yarn` are not present until enabled or separately installed. [corepack]
[node-tarball]

### Observed runtime environment behavior

Running the extracted v24.16.0 binary in a clean environment with only `bin` on `PATH` and a fresh
`HOME` showed:

- `node -p "require('module').globalPaths"` includes `$HOME/.node_modules`, `$HOME/.node_libraries`,
  and `<extract-root>/lib/node`. Node documents these global folders and `NODE_PATH` as fallback
  module search locations, though local `node_modules` is strongly preferred. [node-tarball]
  [node-modules]
- `npm --version` reports the bundled 11.13.0.
- `npm config get prefix` resolves to the directory containing the extracted tree (the parent of
  `bin`), and `npm config get cache` resolves to `$HOME/.npm`. npm documents global installs as
  `{prefix}/lib/node_modules` with bins in `{prefix}/bin` (or `node_modules/.bin` for local
  installs), and the cache default as `~/.npm` on POSIX. [npm-folders] [npm-config] [node-tarball]

Consequences for Monarch: moving the tool tree changes npm's global prefix and Node's
`<prefix>/lib/node`; with a read-only tool tree, `npm install -g` has nowhere writable to go and is
not suitable for hermetic tasks. `HOME`, `TMPDIR`, `PATH`, `NODE_OPTIONS`, `NODE_PATH`, and
`npm_config_*` all affect Node/npm behavior: Node uses `$HOME` for `os.homedir()` and
`TMPDIR`/`TMP`/`TEMP` for `os.tmpdir()`; npm gives command-line flags, `npm_config_*` env vars, and
`.npmrc` files precedence over defaults; `NODE_OPTIONS` can inject preload/require flags and
`NODE_PATH` adds module search paths. [node-os] [npm-config] [npmrc] [node-cli]

### Node module resolution and symlinks

Node's `require()`/`import` resolution for bare specifiers starts at the calling module's directory,
adds `/node_modules`, and walks parent directories to `/`; `NODE_PATH` and global folders are
fallbacks. Node "looks up the `realpath` of any modules it loads (that is, it resolves symlinks) and
then looks for their dependencies in `node_modules` folders." [node-modules]

`--preserve-symlinks` changes resolution to use the symlink path rather than realpath, with
documented side effects; it does not apply to the main module unless `--preserve-symlinks-main` is
also used. A hermetic sandbox should normally preserve the expected layout and relative symlink
targets instead of relying on these flags. [node-modules]

`npm` scripts add `node_modules/.bin` to `PATH`; `node --run` also prepends ancestor
`node_modules/.bin` directories when running package scripts. Bin targets must be executable and
typically begin with `#!/usr/bin/env node`, so the task's `PATH` must put the Node tool's `bin` (and
the relevant project `node_modules/.bin` when invoking local binaries directly) first. [npm-scripts]
[npm-package-json] [node-cli]

## 2. `package.json` and lockfiles

### Relevant manifest fields

`package.json` supplies the dependency ranges and install behavior: `dependencies`,
`devDependencies`, `optionalDependencies`, `peerDependencies`, `workspaces`, `scripts` (including
`preinstall`/`install`/`postinstall`/`prepare`), `bin`, `os`/`cpu`/`libc`,
`engines`/`devEngines`/`packageManager`, `type`, `exports`, and `overrides`. Optional dependencies
whose `os`, `cpu`, or `libc` do not match the host are skipped; `bin` entries become executable
links; `workspaces` are auto-symlinked into `node_modules` during install. [npm-package-json]
[npm-workspaces]

This repo has two package roots, `/package.json` + `/package-lock.json` and `docs/package.json` +
`docs/package-lock.json`, both with lockfileVersion 3 and no `packageManager` field. The root
draft's `package*.json` glob matches manifests at multiple depths, so a Node integration cannot
assume a single package root by that glob alone. [repo-lockfiles]

### npm `package-lock.json`

npm lockfiles use `lockfileVersion`: 1 (npm v5/v6), 2 (npm v7/v8), and 3 (npm v9+, backwards
compatible with v7). They are meant to be committed and describe the exact dependency tree so
installs reproduce it. [npm-lockfile]

The v3 `packages` map is keyed by install path relative to the project (root `""`, packages like
`node_modules/prettier`, nested duplicates like `node_modules/a/node_modules/b`). Entries include
`version`, `resolved` (tarball URL, git URL, or link target), `integrity` (SRI `sha512`/`sha1`),
`bin`, `os`, `cpu`, `dev`/`optional`/`devOptional`, `link`, `hasInstallScript`, and dependency
metadata. Legacy `dependencies` data is kept for v1 compatibility. [npm-lockfile]

The repo's root lockfile has 73 `packages` entries, each with a registry tarball `resolved` URL and
`integrity`; `docs/package-lock.json` has 414 entries and includes many of the optional
platform-specific packages (for example `@img/sharp-linux-arm64`,
`@rolldown/binding-linux-arm64-gnu`, `@astrojs/compiler-binding-linux-arm64-gnu`) with `os`/`cpu`
and `optional: true`, plus some `hasInstallScript: true` (`fsevents`). [repo-lockfiles]

npm also reads `npm-shrinkwrap.json` with precedence over `package-lock.json`, and can use
`yarn.lock` as a lower-precedence fallback when no npm lockfile exists. [npm-install] [npm-lockfile]

Inside `node_modules`, npm v7+ writes a hidden lockfile `node_modules/.package-lock.json`
(lockfileVersion 3) that avoids rescanning the tree. npm treats it as valid only when every
referenced package folder exists, no unlisted package folder exists, and its mtime is at least as
recent as all referenced package folders; manually editing package contents may not change the
package folder mtime, so npm recommends deleting the hidden lockfile after manual edits. It is
generated bookkeeping, not a source-of-truth lockfile. [npm-hidden-lockfile]

### pnpm `pnpm-lock.yaml`

pnpm uses `pnpm-lock.yaml` rather than JSON. The current documented format (v9) has three layers:
`importers` (direct dependencies per workspace project directory), `packages` (facts per package
version keyed `<name>@<version>`, including `resolution: { integrity: ... }`, optionally
`os`/`cpu`/`libc`, `hasBin`, `engines`), and `snapshots` (resolved dependency edges per peer
context). For a registry package, resolution records `integrity` and the tarball URL is derived from
the registry and package key; non-registry tarballs record a tarball URL. pnpm compares recorded
settings, catalogs, overrides, checksums, and patches with current config and treats a mismatch as
making `--frozen-lockfile` fail. [pnpm-lock]

A pnpm v12.31.0 install in a scratch project produced a v9 lockfile with
`importers['.'].dependencies` containing `specifier` and `version`, `packages` entries containing
only integrity (and `engines`/`hasBin` metadata), and a separate `snapshots` graph such as
`is-odd@3.0.1 -> is-number: 6.0.0`. [pnpm-observed]

### Yarn lockfiles and config

Modern Yarn (v2+/v4) reads `.yarnrc.yml` rather than `.yarnrc`; `.yarnrc.yml` is where `nodeLinker`,
`cacheFolder`, `enableGlobalCache`, `enableScripts`, `enableNetwork`, `pnp*`, and registry settings
live, and environment variables such as `YARN_CACHE_FOLDER` can override settings. `packageManager`
in `package.json` is used by Corepack and similar tools to select the Yarn version. [yarn-yarnrc]
[yarn-manifest]

Yarn's `yarn install` is split into resolution, fetch (into `cacheFolder`), link (generate files
such as `.pnp.cjs` or `node_modules`), and build (dependency build scripts). `--immutable` aborts if
the lockfile would change (default on CI); `--immutable-cache` aborts if cache files would change;
`--check-cache` refetches and validates checksums. [yarn-install]

Yarn 1 (Classic) uses a `yarn.lock` v1 file and installs into `node_modules`; it supports
`--frozen-lockfile` and `--offline`. [yarn1-install] [yarn1-lock]

## 3. `node_modules` layout, symlinks, and platform binaries

### npm layout

npm's default `install-strategy` is `hoisted`: non-duplicated packages go at the top-level
`node_modules` and conflicting versions are nested under dependents. Other strategies are `nested`,
`shallow`, and experimental `linked` (packages in `node_modules/.store`, linked in place,
unhoisted). [npm-ci-config]

Locally installed package executables are linked into `./node_modules/.bin`; scoped packages live
under `node_modules/@scope/name`; npm walks upward from the current directory to find the package
root containing `package.json` or `node_modules`. [npm-folders]

Observed in a local `npm ci` of this repo's root lockfile: `node_modules` is a regular directory
tree of physical files; `node_modules/.bin/*` are relative symlinks such as
`prettier -> ../prettier/bin/prettier.cjs`, `commitlint -> ../@commitlint/cli/cli.js`, and
`jiti -> ../jiti/lib/jiti-cli.mjs`; `node_modules/.package-lock.json` is present; bin target files
are mode `755` and start with `#!/usr/bin/env node`. [npm-observed]

npm workspaces create symlinks from the root `node_modules` to workspace directories, e.g.
`node_modules/a -> ../packages/a`. `npm link` creates symlinks through the global prefix
`{prefix}/lib/node_modules`, and local `file:` dependencies outside the project root may also be
symlinked rather than copied unless `--install-links` is used. [npm-workspaces] [npm-link]
[npm-install]

### pnpm layout

pnpm's default `nodeLinker` is `isolated`. Its documented structure uses
`node_modules/.pnpm/<pkg>@<version>/node_modules/<pkg>` as the virtual store, with files hardlinked
from a content-addressable store. Direct dependencies are relative symlinks from root
`node_modules/<pkg>` into `.pnpm/...`; each package's dependencies are relative symlinks from its
`.pnpm/.../node_modules` directory to sibling entries in `.pnpm`; pnpm hoists all dependencies by
default into `node_modules/.pnpm/node_modules` (configurable via `hoist`). [pnpm-layout] [pnpm-nm]

`storeDir` defaults to `$PNPM_HOME/store` if `PNPM_HOME` is set, else `$XDG_DATA_HOME/pnpm/store`
(on Linux, otherwise `~/.local/share/pnpm/store`). It should be on the same filesystem for
hardlinks; a different disk or disallowed hardlink environment falls back to copying, and if no
writable parent accepts a store pnpm creates `node_modules/.pnpm-store` inside the project.
`packageImportMethod` controls hardlink/copy/clone behavior. [pnpm-store] [pnpm-nm]

Observed with pnpm v12.31.0 in a scratch project: [pnpm-observed]

- `node_modules/prettier -> .pnpm/prettier@3.10.3/node_modules/prettier` and
  `node_modules/is-odd -> .pnpm/is-odd@3.0.1/node_modules/is-odd` (relative symlinks from project
  `node_modules`).
- `node_modules/.pnpm/is-odd@3.0.1/node_modules/is-number -> ../../is-number@6.0.0/node_modules/is-number`;
  `node_modules/.pnpm/node_modules/is-number -> ../is-number@6.0.0/node_modules/is-number` (relative
  symlinks inside the tree).
- Package contents under `.pnpm` are hardlinked from the store (`package.json` link count 2).
- `node_modules/.bin/prettier` was a mode-755 POSIX shell shim in this pnpm version, not a symlink;
  integrations must handle executable files in `.bin` as well as symlinks.
- Generated metadata included `node_modules/.modules.yaml` (JSON content) with
  `storeDir: "/tmp/.../pnpmdata/pnpm/store/v11"` and `prunedAt: "Thu, 31 Dec 2026 ..."`, plus
  `node_modules/.pnpm-workspace-state-v1.json` with absolute project path, `lastValidatedTimestamp`,
  `mtimeNs`/`ctimeNs`, and digests; `node_modules/.pnpm/lock.yaml` was a copy of the lockfile.

`nodeLinker` can also be `hoisted` (npm-like flat `node_modules`), `pnp` (Plug'n'Play), or `loaded`;
global virtual stores (`enableGlobalVirtualStore`) can put the virtual store outside the project,
which would make symlink targets leave the project tree. [pnpm-nm] [pnpm-settings]

### Yarn PnP and node-modules linkers

Yarn 4's default strategy is Plug'n'Play (PnP). PnP does not create `node_modules`; it generates
`.pnp.cjs`, a loader containing the dependency tree that patches Node's `require`/`import`
resolution, and optionally `.pnp.data.json` when `pnpEnableInlining` is false and `.pnp.loader.mjs`
for ESM. Packages are stored as zip archives in the cache (default `cacheFolder: ./.yarn/cache`);
packages that cannot be loaded from zip archives (e.g. native addons or packages needing build
output) are extracted into `pnpUnpluggedFolder` (default `./.yarn/unplugged`). [yarn-pnp]
[yarn-yarnrc]

Yarn's own script environment adds the PnP preload to `NODE_OPTIONS` (`--require <path>/.pnp.cjs`,
plus an ESM loader flag when `.pnp.loader.mjs` exists), so `yarn run`/`yarn node` work with PnP,
whereas a bare `node` invocation needs the equivalent preload or a wrapper. Yarn's source also
removes any prior PnP `--require`/loader entries from `NODE_OPTIONS` before constructing the script
environment. [yarn-pnp-source]

Yarn can also be configured with `nodeLinker: node-modules` (npm-like physical `node_modules`, with
`nmMode` copy/hardlink choices) or `nodeLinker: pnpm` (symlinks and hardlinks). `enableGlobalCache`
defaults to true, storing cache files under `globalFolder` instead of the project's `cacheFolder`;
setting it false makes `.yarn/cache` project-local and enables offline-mirror/zero-install
workflows. `enableScripts` defaults to false for third-party package postinstall scripts in Yarn 4,
and `enableNetwork: false` forbids network requests. Zero-installs commit `.pnp.cjs` and the cache;
Yarn notes that packages with native dependencies still require `yarn install` to extract/unplug
them. [yarn-yarnrc] [yarn-cache]

### Native and platform-specific packages

Packages can restrict installation with `package.json` `os`, `cpu`, and (Linux-only) `libc`;
optional dependencies whose constraints don't match the host are skipped; npm also accepts `--os`,
`--cpu`, `--libc` overrides. [npm-package-json] [npm-config]

The docs lockfile shows the practical effect: a single project's lockfile contains optional prebuilt
binaries for many OS/CPU/libc combinations (`@img/sharp-*`, `@rolldown/binding-*`,
`@astrojs/compiler-binding-*`, `lightningcss-*`, `pagefind-*`), while an installed `node_modules`
only contains the variants matching the install host (plus any packages whose lifecycle scripts
ran). A workspace `node_modules` is therefore platform-specific even though the lockfile is
portable. [docs-lock] [npm-package-json]

Packages with `binding.gyp` and no explicit `install`/`preinstall` script default to
`node-gyp rebuild`; `node-gyp` requires Python, `make`, and a C/C++ compiler on Unix and normally
downloads Node development headers, or can use supplied headers via `--nodedir`/`--dist-url`. The
Node tarball includes `include/node` headers, but a hermetic native build must also declare the
compiler/python toolchain and any required headers; otherwise install scripts that download binaries
or compile will fail with network denied. [npm-scripts] [node-gyp] [node-tarball]

## 4. Install and offline behavior

### npm

- `npm ci` requires a `package-lock.json` or `npm-shrinkwrap.json`; errors if lockfile and
  `package.json` disagree; cannot add individual deps; deletes any existing `node_modules` before
  installing; never writes `package.json` or lockfiles. It runs lifecycle scripts in order
  (`preinstall`, `install`, `postinstall`, `prepublish`, `preprepare`, `prepare`, `postprepare`)
  after unpacking unless `--ignore-scripts` is set. It also runs `prepare` and workspace scripts.
  [npm-ci] [npm-scripts]
- `npm install` installs from `package-lock`/shrinkwrap/yarn lock when present; compares
  `package.json` ranges to lock; if lock versions satisfy ranges, lock wins; if ranges conflict, npm
  resolves new versions and updates lock. `npm install <pkg>` saves to `dependencies` by default (or
  dev/optional/peer flags) and updates `package.json` and the lockfile; `--no-save` prevents saving.
  `npm install` updates the hidden lockfile in `node_modules`. [npm-install] [npm-hidden-lockfile]
- `npm cache` stores opaque data in a `_cacache` content-addressable directory under the configured
  cache (default `~/.npm`); data is verified on insertion/extraction, but npm documentation
  explicitly says the cache "is strictly a cache: it should not be relied upon as a persistent and
  reliable data store." `--offline` forces no network requests; `--prefer-offline` allows network
  for missing data. [npm-cache] [npm-config]
- Local reproduction (npm 11.21.3, aarch64): copying this repo's root
  `package.json`/`package-lock.json` and running
  `npm ci --offline --cache <empty-dir> --ignore-scripts` failed immediately with `ENOTCACHED` for
  `yargs-parser-22.0.1.tgz`. Running the same `npm ci` once online into a fresh cache, deleting
  `node_modules`, then running `npm ci --offline --cache <same-dir>` succeeded
  (`added 72 packages in 2s`). The populated cache was 6.7 MB; `node_modules` was 40 MB.
  [npm-observed]
- `npm exec`/`npx` can fetch packages that are not locally installed into a folder in the npm cache
  and add it to `PATH`; in CI/non-TTY it assumes `--yes`. This is network/cache-dependent. The draft
  `lint` task's `npx --yes prettier@3.10.3 --check .` therefore works only if the package is already
  cached or network is available; a hermetic task should use a declared local dependency/tool or a
  pre-populated cache. [npm-exec] [repo-draft]

### pnpm

- `pnpm install --offline` uses only packages already in the store and fails if a package is
  missing; `--prefer-offline` uses cache first and network for misses. `--frozen-lockfile` refuses
  to modify the lockfile and fails if out of sync; in CI it is on by default. `pnpm ci` runs a clean
  then frozen install. [pnpm-install] [pnpm-ci]
- Local reproduction (pnpm 12.31.0, fresh store in `/tmp`): online install populated `store/v11` and
  `node_modules/.pnpm`; deleting `node_modules` and running
  `pnpm install --offline --frozen-lockfile --ignore-scripts` succeeded in 22 ms with "resolved 3,
  reused 3, downloaded 0". [pnpm-observed]
- pnpm can also manage Node runtimes declared in `devEngines.runtime` (`pnpm runtime set node`);
  such runtime downloads/store paths are additional external artifacts if used. [pnpm-readme]
  [pnpm-install]

### Yarn

- Yarn 4 `enableNetwork: false` makes Yarn never contact the network and throw instead;
  `enableOfflineMode` makes it read metadata from cache only. `enableGlobalCache: true` (default)
  writes to a global cache; `enableGlobalCache: false` keeps packages as zips in project
  `.yarn/cache`. `--immutable`/`--immutable-cache` prevent modifying lockfile/cache;
  `yarn install --immutable` is documented as the zero-install validation flow. [yarn-yarnrc]
  [yarn-install] [yarn-cache]
- Yarn 1 supports `--offline` and `--frozen-lockfile` for its `node_modules` install.
  [yarn1-install]

### Implications for hermetic tasks and sandboxes

A hermetic task runs with network denied and inputs read-only. Consequently:

- Running `npm ci`, `npm install`, `pnpm install`, or `yarn install` inside the task requires
  writable `node_modules`/output paths, a writable ephemeral `HOME`/cache directory, and
  pre-populated package data. `npm ci` deletes `node_modules` first, so it cannot run with a
  read-only `node_modules` input. [npm-ci] [npm-observed]
- An integration that wants tasks to consume dependencies without installs inside the sandbox can
  either (a) treat the developer's installed `node_modules` (or Yarn cache/PnP files) as declared
  inputs, or (b) generate a dependency-fetch/materialization step that prepares a writable
  `node_modules` tree from lockfile data outside the network-denied task. The facts above show both
  are possible, with different tradeoffs. [npm-lockfile] [pnpm-layout] [yarn-pnp]
- Tool trees and `node_modules` must be materialized preserving symlinks and relative targets, not
  flattened into files; pnpm hardlinks are content-equivalent to regular files in a read-only
  snapshot. Symlink targets escaping the declared tree (workspace symlinks must point to declared
  workspace source; `npm link` or `file:` outside the workspace; pnpm global virtual stores) either
  need to be included as declared inputs or rejected/normalized. [node-modules] [npm-workspaces]
  [pnpm-layout]
- Environment should include the Node tool `bin` (and project `node_modules/.bin` when needed), an
  ephemeral writable `HOME` and `TMPDIR`, and sanitized `NODE_OPTIONS`/`NODE_PATH`/`npm_config_*`
  unless intentionally declared. [node-cli] [node-os] [npm-config]

## 5. How dependency state changes, and "no manual Monarch step"

### What commands mutate

| Command                           | `package.json`                | lockfile                          | `node_modules` / generated state                     | Other                                                |
| --------------------------------- | ----------------------------- | --------------------------------- | ---------------------------------------------------- | ---------------------------------------------------- |
| `npm install`                     | updates if needed             | updates if manifest/lock conflict | rewrites tree, `.bin`, hidden lockfile               | cache `~/.npm`                                       |
| `npm install <pkg>`               | adds dep (unless `--no-save`) | updates                           | adds package and bins                                | cache                                                |
| `npm ci`                          | never writes                  | never writes; errors if mismatch  | deletes and recreates from lock                      | cache if not offline                                 |
| `npm update` / `uninstall`        | may update/remove deps        | updates                           | prunes/updates tree                                  | cache                                                |
| `npx` / `npm exec` (missing pkg)  | no                            | no                                | may not touch local `node_modules`                   | writes `_npx`/cache; needs network or cache          |
| `pnpm install` / `add` / `remove` | add/remove updates manifest   | updates unless frozen             | rewrites `.pnpm`, symlinks, metadata files           | store + metadata cache; `pnpm ci` cleans then frozen |
| `yarn install` / `add` / `remove` | add/remove updates manifest   | updates unless `--immutable`      | PnP loaders or `node_modules`; cache zips; unplugged | global or project cache                              |

Sources: [npm-install] [npm-ci] [npm-cache] [npm-exec] [pnpm-install] [pnpm-observed] [yarn-install]
[yarn-yarnrc].

### Durable triggers vs volatile state

- The committed dependency graph is `package.json` plus the active lockfile
  (`package-lock.json`/`npm-shrinkwrap.json`, `pnpm-lock.yaml`, or `yarn.lock`) plus
  package-manager/workspace config (`.npmrc`, `pnpm-workspace.yaml`, `.yarnrc.yml`, workspace
  manifests). Those change when a developer adds/updates/removes a dependency and are the natural
  content-hash trigger for regeneration. [npm-lockfile] [pnpm-lock] [yarn-manifest] [npmrc]
- `npm ci` and re-running an install can rewrite `node_modules` without changing the lockfile:
  mtimes/inodes change, `.bin` symlinks are recreated, hidden lockfile mtime changes. `pnpm` writes
  timestamps/absolute paths into `.modules.yaml` and `.pnpm-workspace-state-v1.json`; pnpm `.bin`
  content can differ by pnpm version (v12 shell shim observed). If `node_modules` is hashed as an
  input, these metadata differences would spuriously invalidate caches; if installs are
  deterministic tasks, locking package-manager version matters. [npm-observed] [pnpm-observed]
  [npm-hidden-lockfile]
- Lifecycle scripts can produce arbitrary side effects and platform-specific native output;
  `--ignore-scripts` changes the resulting tree. The lockfile records `hasInstallScript` for
  packages that need scripts, and `node-gyp` builds depend on declared host toolchains.
  [npm-lockfile] [npm-scripts] [node-gyp]

### What a Node integration could generate or declare

Based on the above and the existing `monarch-go` generate/verify pattern, a Node integration could:

1. Detect package root(s) and package manager from lockfiles/`packageManager` (and
   `devEngines.packageManager`) — npm is fully derivable from `package-lock.json`; pnpm from
   `pnpm-lock.yaml`; Yarn needs `.yarnrc.yml`/`.pnp.cjs`/`.yarn/cache`. Generate declarations per
   package root because lockfiles are rooted per project (`docs/` is a separate root here).
   [repo-lockfiles] [pnpm-lock] [yarn-yarnrc]
2. Declare the Node tool artifact per platform (v24.16.0 tarball with `extract.strip: 1`,
   `path: [bin]` is consistent with the inspected layout), plus a package-manager tool if the
   project requires a specific pnpm/Yarn version rather than bundled npm 11.13.0/Corepack. Include
   integrity checks against `SHASUMS256.txt`/registry integrity and preserve the full extracted tree
   and symlinks. [node-tarball] [node-shasums] [corepack]
3. Generate a dependency-fetch/verify/install task that consumes lockfile `resolved`+`integrity`
   entries (npm) or pnpm lock resolution/store metadata and writes/materializes `node_modules` (or
   Yarn PnP cache), or alternatively declare the existing workspace `node_modules`/cache as inputs
   keyed by lockfile digest and platform. A verifier can validate fetched tarballs against lockfile
   integrity before any hermetic task runs, analogous to `monarch-go verify`. [npm-lockfile]
   [pnpm-lock] [yarn-install]
4. Declare environment: `PATH` with Node tool `bin` and relevant `node_modules/.bin`; writable
   ephemeral `HOME`/`TMPDIR`; explicit cache paths if install runs; sanitized
   `NODE_PATH`/`NODE_OPTIONS`/npm config env; no reliance on host `~/.npm`, pnpm store, Yarn global
   cache, or Corepack home unless declared. [node-cli] [node-os] [npm-cache] [pnpm-store]
   [yarn-yarnrc] [corepack]
5. Make updates automatic by content-hashing the package manifests/lockfiles/config and regenerating
   when they change (no watcher required if the graph planner regenerates from current content each
   run; or the integration contract triggers generation on changed inputs). `npm install <pkg>`,
   `pnpm add`, or a Dependabot lockfile PR then changes the generated graph automatically; `npm ci`
   or reinstall with unchanged lockfile changes no graph. [npm-install] [pnpm-install]
   [yarn-install] [repo-lockfiles]

### Gaps in the rough draft `monarch.yaml`

The draft's Node section provides a starting point but leaves these facts unhandled: [repo-draft]

- `tools.node` uses `extract.strip: 1` and `path: [bin]`, which matches the official tarball; it
  must preserve `bin/npm`/`bin/npx`/`bin/corepack` symlinks and the sibling `lib/node_modules`,
  `include`, and `share` trees, and provide a glibc/libstdc++ rootfs. [node-tarball]
  [node-platforms]
- `groups.node.files` includes `**/*.js`, `**/*.mjs`, `**/*.ts`, and `package*.json`, but not
  `node_modules` (which is currently ignored by `.monarchignore`/`.gitignore`), not lockfile
  variants `pnpm-lock.yaml`/`yarn.lock`, not
  `.npmrc`/`pnpm-workspace.yaml`/`.yarnrc.yml`/`.pnp.cjs`/`.yarn/cache`, and `package*.json` spans
  both root and `docs/` roots. [repo-draft] [repo-lockfiles]
- The draft `lint` task invokes `npx --yes prettier@3.10.3 --check .`, which can fetch from the
  network or npm cache; it is not hermetic unless prettier is declared/fetched as a tool or
  dependency and the task specifies how `node_modules/.bin`/npx cache is available. [repo-draft]
  [npm-exec]
- There is no declaration yet for how `node_modules` is produced or mounted (workspace input vs
  generated output), how symlinks/symlink targets are handled in the sandbox, how platform-specific
  native packages are selected for x64/arm64 workers, or how package-manager versions and
  private-registry auth are resolved outside the sandbox. [node-modules] [docs-lock] [pnpm-layout]
  [npm-config]

## Sources

- [node-tarball]: Official Node v24.16.0 Linux arm64 release tarball, inspected 2026-12-31:
  <https://nodejs.org/dist/v24.16.0/node-v24.16.0-linux-arm64.tar.xz>. Includes `README.md`,
  `bin/*`, `lib/node_modules/npm` (npm 11.13.0), `lib/node_modules/corepack` (0.35.0), and
  `include/node`. Layout, file sizes, symlink targets, `ldd` output, and clean-environment checks
  (`npm config get prefix`/`cache`, `module.globalPaths`) are from this artifact.
- [node-shasums]: Node v24.16.0 release checksums:
  <https://nodejs.org/dist/v24.16.0/SHASUMS256.txt>.
- [node-platforms]: Node.js v24.x `BUILDING.md`, "Platform list", "Supported toolchains", "Official
  binary platforms and toolchains", and footnotes 1/6:
  <https://github.com/nodejs/node/blob/v24.x/BUILDING.md#platform-list>.
- [node-modules]: Node.js v24.x API docs, "Modules": module resolution algorithm, "Loading from
  `node_modules` folders", "Loading from the global folders", realpath/symlink behavior, and
  "`--preserve-symlinks`": <https://github.com/nodejs/node/blob/v24.x/doc/api/modules.md>.
- [node-preserve]: Node.js v24.x `cli.md`, "`--preserve-symlinks`" and "`--preserve-symlinks-main`":
  <https://github.com/nodejs/node/blob/v24.x/doc/api/cli.md#--preserve-symlinks>. Also documents
  `NODE_OPTIONS`, `NODE_PATH`, and `--run` prepending `node_modules/.bin`.
- [node-cli]: Node.js v24.x `cli.md`, "`NODE_OPTIONS=options...`", "`NODE_PATH=path[:...]`", and
  "`--run`": <https://github.com/nodejs/node/blob/v24.x/doc/api/cli.md>.
- [node-os]: Node.js v24.x `os.md`, "`os.homedir()`" (`$HOME` on POSIX) and "`os.tmpdir()`"
  (`TMPDIR`, `TMP`, `TEMP`): <https://github.com/nodejs/node/blob/v24.x/doc/api/os.md>.
- [npm-folders]: npm 11.13.0 bundled docs, `configuring-npm/folders.md` in Node v24.16.0 tarball
  (`lib/node_modules/npm/docs/content/`): local/global install locations, `node_modules`, `.bin`,
  cache, prefix search. Online mirror: <https://docs.npmjs.com/cli/v11/configuring-npm/folders>.
- [npm-lockfile]: npm 11.13.0 bundled docs, `configuring-npm/package-lock-json.md`: lockfile
  versions, `packages` fields, `resolved`/`integrity`/`bin`/`os`/`cpu`/`hasInstallScript`/`link`,
  shrinkwrap precedence. Online mirror:
  <https://docs.npmjs.com/cli/v11/configuring-npm/package-lock-json>.
- [npm-hidden-lockfile]: npm 11.13.0 bundled docs, `configuring-npm/package-lock-json.md`, "Hidden
  Lockfiles": `node_modules/.package-lock.json` validity/mtime semantics. Online mirror:
  <https://docs.npmjs.com/cli/v11/configuring-npm/package-lock-json#hidden-lockfiles>.
- [npm-ci]: npm 11.13.0 bundled docs, `commands/npm-ci.md`: clean install, required lockfile,
  mismatch error, deletes existing `node_modules`, never writes manifests/lockfile, install
  configuration (`ignore-scripts`, `install-strategy`, `omit`, etc.). Online mirror:
  <https://docs.npmjs.com/cli/v11/commands/npm-ci>.
- [npm-ci-config]: npm 11.13.0 bundled docs, `commands/npm-ci.md`, "Configuration"
  (`install-strategy`, `ignore-scripts`, `bin-links`, `package-lock`, etc.). Online mirror:
  <https://docs.npmjs.com/cli/v11/commands/npm-ci#configuration>.
- [npm-install]: npm 11.13.0 bundled docs, `commands/npm-install.md`: lockfile precedence
  (`npm-shrinkwrap.json`, `package-lock.json`, `yarn.lock`), how install uses lock vs manifest,
  `npm install <pkg>` saving/updating, folder/file/tarball dependency behavior, `install-links`.
  Online mirror: <https://docs.npmjs.com/cli/v11/commands/npm-install>.
- [npm-config]: npm 11.13.0 bundled docs, `using-npm/config.md`: config precedence (flags,
  `npm_config_*`, npmrc files), `cache`, `offline`, `prefer-offline`, `prefix`, `os`, `cpu`, `libc`,
  `ignore-scripts`, `bin-links`, `package-lock`. Online mirror:
  <https://docs.npmjs.com/cli/v11/using-npm/config>.
- [npmrc]: npm 11.13.0 bundled docs, `configuring-npm/npmrc.md`: per-project/per-user/global/builtin
  npmrc locations and auth scoping. Online mirror:
  <https://docs.npmjs.com/cli/v11/configuring-npm/npmrc>.
- [npm-cache]: npm 11.13.0 bundled docs, `commands/npm-cache.md`: opaque `_cacache`
  content-addressable cache under configured cache, integrity verification, "strictly a cache"
  warning, `cache` config default `~/.npm`. Online mirror:
  <https://docs.npmjs.com/cli/v11/commands/npm-cache>.
- [npm-exec]: npm 11.13.0 bundled docs, `commands/npm-exec.md`: `npm exec`/`npx` fetch/install
  missing packages into a folder in the npm cache and add to `PATH`; `--yes` behavior non-TTY/CI.
  Online mirror: <https://docs.npmjs.com/cli/v11/commands/npm-exec>.
- [npm-scripts]: npm 11.13.0 bundled docs, `using-npm/scripts.md`: lifecycle order
  (`preinstall`/`install`/`postinstall`/`prepare`, etc.), `node-gyp` default for `binding.gyp`,
  scripts run from package root, `node_modules/.bin` added to `PATH`. Online mirror:
  <https://docs.npmjs.com/cli/v11/using-npm/scripts>.
- [npm-package-json]: npm 11.13.0 bundled docs, `configuring-npm/package-json.md`: dependency
  fields, `bin`, `scripts`, `workspaces`, `engines`, `os`, `cpu`, `libc`, `gypfile`, `type`, etc.
  Online mirror: <https://docs.npmjs.com/cli/v11/configuring-npm/package-json>.
- [npm-workspaces]: npm 11.13.0 bundled docs, `using-npm/workspaces.md`: workspace symlink
  `node_modules/a -> ../packages/a`. Online mirror:
  <https://docs.npmjs.com/cli/v11/using-npm/workspaces>.
- [npm-link]: npm 11.13.0 bundled docs, `commands/npm-link.md`: global prefix symlinks and
  `node_modules` link behavior. Online mirror: <https://docs.npmjs.com/cli/v11/commands/npm-link>.
- [npm-observed]: Local reproduction 2026-12-31 on Linux aarch64 with npm 11.21.3:
  `npm ci --offline --cache <empty>` failed `ENOTCACHED`; online `npm ci` into fresh cache then
  deleting `node_modules` and `npm ci --offline --cache <populated>` succeeded; observed
  `node_modules` tree, relative `.bin` symlinks, mode 755 bin script shebang, hidden lockfile, 6.7
  MB cache/40 MB `node_modules`.
- [node-gyp]: `node-gyp` README bundled with npm 11.13.0 in Node v24.16.0 tarball
  (`lib/node_modules/npm/node_modules/node-gyp/README.md`): Python/make/compiler requirements and
  downloaded headers / `--nodedir`/`--dist-url`. Online mirror:
  <https://github.com/nodejs/node-gyp#readme>.
- [pnpm-layout]: pnpm docs, "Symlinked `node_modules` structure": virtual store `.pnpm`, hardlinks
  from content-addressable store, relative symlinks, peer-dependency caveat, default hoisting into
  `.pnpm/node_modules`, Node realpath resolution.
  <https://pnpm.io/symlinked-node-modules-structure>.
- [pnpm-install]: pnpm docs, `pnpm install`: `--offline`, `--prefer-offline`, `--frozen-lockfile`,
  CI defaults, `--lockfile-only`, `--dry-run`, `--prod`, runtime options.
  <https://pnpm.io/cli/install>.
- [pnpm-ci]: pnpm docs, "Continuous Integration": CI auto frozen-lockfile, `pnpm ci` runs clean then
  frozen install, lockfile behavior, store/cache caveats, Corepack note.
  <https://pnpm.io/continuous-integration>.
- [pnpm-store]: pnpm docs, "Store & Lockfile Settings": `storeDir` defaults (`$PNPM_HOME/store`,
  `$XDG_DATA_HOME/pnpm/store`, `~/.local/share/pnpm/store`), same-filesystem hardlink requirement,
  project-local `.pnpm-store` fallback, integrity settings. <https://pnpm.io/settings/store>.
- [pnpm-nm]: pnpm docs, "Node Modules Settings": `nodeLinker` (`isolated`, `hoisted`, `pnp`,
  `loaded`), `virtualStoreDir`, `packageImportMethod` (hardlink/copy/clone),
  `enableGlobalVirtualStore`, `virtualStoreOnly`. <https://pnpm.io/settings/node-modules>.
- [pnpm-settings]: pnpm docs, "Settings" overview: configuration sources (`pnpm-workspace.yaml`,
  global config, `.npmrc` for auth/registry/TLS), setting categories. <https://pnpm.io/settings>.
- [pnpm-lock]: pnpm docs, "Lockfile format": v9 lockfile layers `importers`/`packages`/`snapshots`,
  package keys, resolution `integrity` and derived tarball URL, `os`/`cpu`/`libc` skipping,
  workspace importers, settings comparison. <https://pnpm.io/lockfile-format>.
- [pnpm-observed]: Local reproduction 2026-12-31 on Linux aarch64 with pnpm 12.31.0 and Node
  26.15.1: generated `pnpm-lock.yaml` v9, `.pnpm` hardlinks (link count 2), relative symlinks,
  `.bin/prettier` POSIX shell shim, `.modules.yaml` (`storeDir` absolute path, `prunedAt`),
  `.pnpm-workspace-state-v1.json` (absolute project path, timestamps),
  `node_modules/.pnpm/lock.yaml`; offline frozen reinstall from populated store succeeded in 22 ms.
- [pnpm-readme]: pnpm GitHub README: content-addressable store, `packageManager`/runtime management,
  lockfile. <https://github.com/pnpm/pnpm/blob/main/README.md>.
- [yarn-pnp]: Yarn 4 docs, "Plug'n'Play": PnP default, no `node_modules`, `.pnp.cjs` loader, zip
  cache references, shared installs. <https://v4.yarnpkg.com/features/pnp>.
- [yarn-pnp-source]: Yarn `plugin-pnp` source `packages/plugin-pnp/sources/index.ts` (master):
  `getPnpPath` (`.pnp.cjs`, `.pnp.data.json`, `.pnp.loader.mjs`), script environment adds
  `--require <path>/.pnp.cjs` and ESM loader to `NODE_OPTIONS`.
  <https://github.com/yarnpkg/berry/blob/master/packages/plugin-pnp/sources/index.ts>.
- [yarn-yarnrc]: Yarn 4 docs, "Settings (`.yarnrc.yml`)": `cacheFolder`, `enableGlobalCache`,
  `nodeLinker`, `nodeLinker: node-modules`/`pnpm`, `nmMode`, `enableScripts`, `enableNetwork`,
  `enableOfflineMode`, `pnpEnableInlining`, `pnpEnableEsmLoader`, `pnpUnpluggedFolder`, environment
  variable overrides. <https://v4.yarnpkg.com/configuration/yarnrc>.
- [yarn-install]: Yarn 4 docs, `yarn install`: resolution/fetch/link/build steps, `--immutable`,
  `--immutable-cache`, `--check-cache`, zero-installs validation.
  <https://v4.yarnpkg.com/cli/install>.
- [yarn-cache]: Yarn 4 docs, "Cache strategies": offline mirror (`enableGlobalCache: false`,
  `.yarn/cache`), zero-installs, native dependency caveat requiring install/unplug.
  <https://v4.yarnpkg.com/features/caching>.
- [yarn-manifest]: Yarn 4 docs, "Manifest (`package.json`)": `packageManager` field, dependency
  fields including optionalDependencies os/cpu/libc filtering, workspaces.
  <https://v4.yarnpkg.com/configuration/manifest>.
- [yarn1-install]: Yarn 1 Classic docs, `yarn install`: installs to local `node_modules`,
  `yarn.lock`, `--frozen-lockfile`, `--offline`. <https://classic.yarnpkg.com/en/docs/cli/install>.
- [yarn1-lock]: Yarn 1 Classic docs, `yarn.lock`: v1 lockfile format with
  `version`/`resolved`/`integrity`-style URL hash and dependencies.
  <https://classic.yarnpkg.com/en/docs/yarn-lock>.
- [corepack]: Corepack README: distributed with Node.js 14.19.0 up to (not including) 25.0.0;
  `corepack enable`; `packageManager`/`devEngines.packageManager`; downloads/caches package
  managers; offline workflow; default `COREPACK_HOME` `$HOME/.cache/node/corepack`.
  <https://github.com/nodejs/corepack/blob/main/README.md>.
- [repo-draft]: Rough draft in `/projects/monarch/monarch.yaml`, read without modification:
  `tools.node` v24.16.0 tarball with `strip: 1`, `path: [bin]`; `groups.node` tools `[node]` and
  files `**/*.js`, `**/*.mjs`, `**/*.ts`, `package*.json`; `lint` task uses
  `npx --yes prettier@3.10.3 --check .`; `.monarchignore`/`.gitignore` list `node_modules/`.
- [repo-lockfiles]: Repository files at commit `4eba55f`: root `package.json`/`package-lock.json`
  (lockfileVersion 3, 73 packages) and `docs/package.json`/`docs/package-lock.json` (lockfileVersion
  3, 414 packages), inspected 2026-12-31.
- [docs-lock]: Observed entries in `docs/package-lock.json` at commit `4eba55f`: platform-specific
  optional packages (`@img/sharp-*`, `@rolldown/binding-*`, `@astrojs/compiler-binding-*`,
  `lightningcss-*`, `pagefind-*`) with `os`/`cpu`/`optional`, and `fsevents` with
  `hasInstallScript`. This is a concrete example of lockfile portability vs host-specific
  `node_modules`.
