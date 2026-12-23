# Monarch

Monarch is an ergonomic, high-performance build system for any codebase.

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
plain, declarative configuration that is inherited and composed across your project, so shared
settings, toolchains, and dependencies can be declared once and reused everywhere. Tasks can be as
coarse or as fine-grained as you want to make them.

### Efficient and reliable

Monarch runs your tasks in dependency order, caches every result by content, and reuses that work
across runs and machines, so a build only ever does what actually changed.

Builds are hermetic by design: a task runs in a sandbox where it can only read what it declares, so
an undeclared dependency surfaces as an error instead of silently poisoning the cache, and tasks
with identical inputs reuse the cached result.

## Installation

> Monarch supports only Linux.

Install Monarch with the following command:

```sh
curl -fsSL https://raw.githubusercontent.com/meechdw/monarch/main/install.sh | bash
```

Set up shell hooks by adding the appropriate line to your shell profile:

```sh
eval "$(monarch hook sh)"   # sh
eval "$(monarch hook ash)"  # ash
eval "$(monarch hook bash)" # bash
eval "$(monarch hook zsh)"  # zsh
monarch hook fish | source  # fish
```

Like direnv, the hooks activate the tools declared for the directory you're in, so the versions on
your `PATH` match the ones your tasks use.

## Core concepts

Examples that use Go assume the `go` tool and `go` group shown below are declared.

### Tasks

Tasks are defined in `monarch.yaml` files throughout a codebase. The most basic task is a name with
a command to run:

```yaml
tasks:
  hello: echo "Hello, World!"
  goodbye: echo "Goodbye, World!"
```

The `hello` task can be run with the following command:

```sh
monarch run hello
```

Both tasks can be run in parallel with the following command:

```sh
monarch run hello goodbye
```

A task is skipped, and treated as not defined, when it sets `skip: true`.

### Tools

Tools are programs that developers use from the command line and/or that are required to run tasks.
For example, a Go project may want to provide Go on the developer's command line and use it to run
tests in a task.

A tool is a fetched artifact plus the directories within it to put on `PATH`. In the following
configuration, the Go toolchain is fetched from the `fetch` URL, and `go/bin` is put on `PATH` for
the user and for any task that lists the tool.

```yaml
tools:
  go:
    fetch: https://go.dev/dl/go1.27.5.linux-{{arch}}.tar.gz
    path: [go/bin]

tasks:
  build:
    cmd: go build -o bin/app ./cmd/app
    inputs:
      tools: [go]
```

`{{arch}}` is `amd64` or `arm64`.

Every fetched artifact is verified against a checksum recorded in the [lockfile](#lockfile).

#### Lockfile

Monarch records the checksum of every fetched URL in `monarch.lock` at the root of the codebase.
Commit it. The lockfile is a flat map from URL to checksum:

```json
{
  "https://go.dev/dl/go1.27.5.linux-amd64.tar.gz": "sha256:...",
  "https://go.dev/dl/go1.27.5.linux-arm64.tar.gz": "sha256:..."
}
```

Entries are keyed by URL alone, so a URL has the same checksum everywhere in the codebase, and
directories that use different versions of a tool simply have different entries.

- **Locking:** When a URL is fetched, its checksum is recorded in the lockfile. If the URL comes
  from an `{{arch}}` pattern, every architecture's URL in the set is fetched and recorded, so a
  lockfile written on one architecture also works on the other.
- **First fetch:** Locally, fetching a URL that isn't in the lockfile records it automatically. With
  `--locked` it is an error, so a build never trusts an unlocked download.
- **Mismatches:** If a locked URL's content changes, the task fails. To accept the new content,
  delete the URL's entry from the lockfile and run again.
- **Explicit checksums:** A `fetch` can also be an object, `{url, sha256}`. The given checksum is
  used instead of the lockfile, so generators can pin dependencies to the checksums in your
  ecosystem's own lockfile.

### Inputs and outputs

Most tasks have inputs, such as source files, tools, and downloaded artifacts, and outputs, such as
the binaries the task produces.

Inputs can be combined freely. The following `build` task uses a tool, source files, and an artifact
fetched just for this task:

```yaml
tasks:
  build:
    cmd: go build -o bin/app ./cmd/app
    inputs:
      tools: [go]
      files:
        - go.mod
        - go.sum
        - "**/*.go"
      fetch: https://example.com/schema.json
    outputs: [bin/app]
```

#### Groups

Groups bundle inputs that are used by many tasks. A group can contain anything a task's `inputs`
can, and a task can use a group alongside any other inputs it needs.

```yaml
groups:
  go:
    tools: [go]
    files:
      - go.mod
      - go.sum
      - "**/*.go"

tasks:
  build:
    cmd: go build -o bin/app ./cmd/app
    inputs:
      groups: [go]
    outputs: [bin/app]

  test:
    cmd: go test ./...
    inputs:
      groups: [go]
      files: [testdata/**]
```

### Exports and imports

When a task needs the source of another directory, such as a shared library, it can list that
directory's exports in `imports`. The export's files are placed at the same relative path in the
task's sandbox so the code can be used:

```yaml
tasks:
  run:
    cmd: go run ./cmd/app
    imports: [../lib:util]
    inputs:
      groups: [go]
```

The library declares the export in its own `monarch.yaml`:

```yaml
exports:
  util:
    inputs:
      groups: [go]
    imports: [../base:core]
```

An export only describes files: its `inputs` can contain `files` and `groups`, and anything else,
such as `tools` or `fetch`, is an error. It has no task dependencies, and nothing runs. Imports are
transitive, so a task that imports `util` also gets the files of `../base:core`.

The consumer compiles the library's source itself, inside its own sandbox. If a library is slow to
compile, give it a task with `outputs` instead, and have consumers list those outputs as `inputs`
and depend on the task.

### Hermetic execution

Each task runs in a sandbox containing only its declared inputs, built with Linux namespaces.
Reading anything that wasn't declared is an error.

Outputs are linked back to their real paths in your working tree after a task finishes. On a cache
hit the task doesn't run, and its outputs are restored to those paths if they're missing.

Task dependencies only control ordering. A task that needs another task's outputs must declare them
as inputs.

### Task dependencies

Tasks can depend on other tasks either from the same directory or from different directories. A
dependency between tasks in different directories is called a cross-directory dependency. A prefix
of `$` denotes one.

In the following example, the `build` task depends on the `test` task from the same directory, and
the `test` task depends on `$test`, which is the `test` task from each directory listed in
`dependencies`.

A cross-directory dependency resolves to every directory in `dependencies` where the task is
defined. A task is defined if, after processing every `monarch.yaml` file, it has a `cmd` property
and is not skipped.

```yaml
dependencies: [../lib]
tasks:
  build:
    cmd: go build -o bin/app ./cmd/app
    depends_on: [test]
    inputs:
      groups: [go]
  test:
    cmd: go test ./...
    depends_on: [$test]
    inputs:
      groups: [go]
```

When the following command is run from the terminal, the tasks are executed in the order
`../lib:test`, `test`, `build`:

```sh
monarch run build
```

### Parameters

Parameters can be provided to a task's command via the command line. Consider the following
configuration:

```yaml
tasks:
  test:
    cmd: go test {{opts}} ./...
    inputs:
      groups: [go]
```

Since the `opts` parameter has no default value, it is optional. If no value is provided, the
parameter is removed from the command. To run the command `go test -timeout 10s ./...`, run the
following, where `{{opts}}` is replaced with `-timeout 10s`:

```sh
monarch run --params opts="-timeout 10s" test
```

Default values can be provided via the `params` property:

```yaml
tasks:
  test:
    cmd: go test -timeout {{timeout}} ./...
    inputs:
      groups: [go]
    params:
      timeout: 10s
```

Multiple parameters can be provided to multiple tasks via the command line. Parameters are matched
to tasks positionally: the first `--params` applies to the first task, the second `--params` to the
second task, and so on. Consider the following configuration:

```yaml
tasks:
  build:
    cmd: go build -o {{out}} ./cmd/app
    inputs:
      groups: [go]
    params:
      out: bin/app
  test:
    cmd: go test -timeout {{timeout}} {{opts}} ./...
    inputs:
      groups: [go]
    params:
      timeout: 10s
```

The following command runs `go build -o bin/myapp ./cmd/app` for the `build` task and
`go test -timeout 12s -short -v ./...` for the `test` task:

```sh
monarch run --params "out=bin/myapp" --params "timeout=12s opts='-short -v'" build test
```

Parameters can be passed to dependencies using the `pass_to` property. Use the object form when you
need `pass_to`, either alone to forward the parameter's current value to a dependency, or combined
with `value` to forward a specific value. The forwarded value overrides any default the dependency
has for that parameter.

In the following example, `test` defaults its `out` parameter to `lib`, but receives `app` when run
as a dependency of `build`.

```yaml
tasks:
  build:
    cmd: go build -o bin/{{out}} ./cmd/app
    depends_on: [test]
    inputs:
      groups: [go]
    params:
      out:
        value: app
        pass_to: [test]
  test:
    cmd: go test -o bin/{{out}}-test ./cmd/app
    inputs:
      groups: [go]
    params:
      out: lib
```

### Definition merging

Task definitions in the same linear directory path, from the current directory up to the nearest
`root: true`, are merged together to create the final definition. This is useful for making small
tweaks to tasks in certain directories.

Maps are merged key by key. Scalars and lists in a subdirectory replace those from its parents.

For example, suppose the root `monarch.yaml` contains the following content:

```yaml
root: true
tasks:
  test:
    cmd: go test -timeout {{timeout}} ./...
    depends_on: [$test]
    inputs:
      groups: [go]
    params:
      timeout: 10s
    env:
      CGO_ENABLED: "0"
      PGHOST: localhost
```

A subdirectory named `app` contains a `monarch.yaml` with the following configuration:

```yaml
tasks:
  build:
    cmd: go build ./...
    inputs:
      groups: [go]
  test:
    depends_on: [build]
    params:
      timeout: 5s
    env:
      PGHOST: postgres
      PORT: "8000"
```

When `monarch run test` is run from the `app` directory, the final task definition is:

```yaml
tasks:
  test:
    cmd: go test -timeout {{timeout}} ./...
    depends_on: [build]
    inputs:
      groups: [go]
    params:
      timeout: 5s
    env:
      CGO_ENABLED: "0"
      PGHOST: postgres
      PORT: "8000"
```

### Presets

A preset is a named bundle of tools, groups, and tasks that a directory can adopt with one line, so
a new project starts with its tasks already defined. Presets are declared at the root:

```yaml
root: true
presets:
  go:
    tools:
      go:
        fetch: https://go.dev/dl/go1.27.5.linux-{{arch}}.tar.gz
        path: [go/bin]
    groups:
      go:
        tools: [go]
        files:
          - go.mod
          - go.sum
          - "**/*.go"
    tasks:
      build:
        cmd: go build ./...
        inputs:
          groups: [go]
      test:
        cmd: go test ./...
        depends_on: [$test]
        inputs:
          groups: [go]
      lint:
        cmd: go vet ./...
        inputs:
          groups: [go]
```

A directory picks one preset:

```yaml
# apps/api/monarch.yaml
preset: go
```

That is the whole configuration for a new Go project: it has `build`, `test`, and `lint`, plus the
`go` tool on `PATH`. Paths in a preset are relative to the directory that uses it.

A preset is merged the same way as a parent directory's configuration (see
[definition merging](#definition-merging)), with the directory's own configuration layered on top.
To change one task, override only the fields that differ:

```yaml
preset: go
tasks:
  test:
    params:
      timeout: 5s
```

A directory uses at most one preset. A directory that mixes languages defines its own tasks instead,
for example `test-go` and `test-node`, with `test` depending on both.

### Workspaces

A workspace is a set of sub-projects within the codebase. The `workspace` property defines which
directories belong to the workspace using glob patterns. When a task is run from the workspace root,
it is run for each workspace directory that defines the task.

```yaml
workspace: ["apps/*"]
```

Each member lists the directories it depends on, so a task like `$test` resolves per member:

```yaml
# apps/api/monarch.yaml
preset: go
dependencies: [../util]
```

With the `go` preset above, `monarch run test` from the workspace root runs `test` in `apps/util`
before `apps/api`.

### Third-party dependencies

Third-party dependency resolution is automated through generated configuration. A task can generate
`monarch.yaml`-style config files, and groups can depend on that task, which makes every task that
uses the group depend on it too. Consider the following configuration:

```yaml
groups:
  go:
    tools: [go]
    files:
      - go.mod
      - go.sum
      - "**/*.go"
    depends_on: [generate-go]

tasks:
  generate-go:
    cmd: go run ./generators/go
    inputs:
      tools: [go]
      files: [go.mod, go.sum, "generators/go/*.go"]
    outputs: ["{{MONARCH_GENERATED_DIR}}/monarch.go_deps.yaml"]

  build:
    cmd: go build -o bin/app ./cmd/app
    inputs:
      groups: [go]
    outputs: [bin/app]

  test:
    cmd: go test ./...
    inputs:
      groups: [go]
```

The `go` group lists the `generate-go` task in `depends_on`. A preset's `go` group can do the same.
Thus, if `go.mod` or `go.sum` has changed since the previous run of `build` or `test`, the
configuration files that load the dependencies are regenerated.

A generator can emit any configuration. For dependency resolution, it typically emits inputs with
`fetch` objects, each with the URL and checksum of a dependency from your ecosystem's lockfile.
These carry their own checksums, so they don't go through `monarch.lock`.

Monarch looks for generated files in `MONARCH_GENERATED_DIR` on every run. It is accessible via
`{{MONARCH_GENERATED_DIR}}` in both `inputs` and `outputs`, and is set as an environment variable
for every `cmd`.

See [generators](./generators/) for how Monarch implements third-party dependency resolution.

## Configuration reference

Monarch is configured with YAML files named `monarch.yaml`, which can appear in any directory. Paths
in a `monarch.yaml` file are relative to the directory that contains it.

### `dependencies`

The directories this directory depends on. A [`$` dependency](#depends_on) in a task resolves
against this list: `$test` is the `test` task from every directory listed here that defines it.

```yaml
dependencies: [../lib, ../shared]
```

### `exports`

A map from a name to a set of files that other directories can bring into a task's sandbox with
[`imports`](#imports-1). An export only describes files: nothing runs, and it has no task
dependencies.

```yaml
exports:
  util:
    inputs:
      groups: [go]
    imports: [../base:core]
```

#### `imports`

Other exports this one needs, as `path:name` references. Imports are transitive: a task that imports
`util` also receives the files of `../base:core`.

#### `inputs`

The files to share. It accepts `files` and `groups`. Using `tools` or `fetch` is an error.

### `groups`

A map from a group name to a bundle of inputs. A task uses a group with
[`inputs.groups`](#inputs-1).

A group accepts everything that [`inputs`](#inputs-1) accepts, which is `tools`, `files`, `groups`
and `fetch`, plus `depends_on`: a list of tasks that every task using the group depends on.

```yaml
groups:
  go:
    tools: [go]
    files:
      - go.mod
      - go.sum
      - "**/*.go"
    depends_on: [generate-go]
```

Groups are local to the directory tree that declares them. To share files with other directories,
use [`exports`](#exports).

### `preset`

The preset this directory uses. A directory uses at most one preset.

```yaml
preset: go
```

Paths in a preset are relative to the directory that uses it. A preset is merged like the
configuration of a parent directory, with the directory's own configuration layered on top.

### `presets`

A map from a preset name to a bundle of `tools`, `groups` and `tasks`, each with the same meaning as
at the top level. Presets are declared in the root `monarch.yaml`.

```yaml
root: true
presets:
  go:
    tools:
      go:
        fetch: https://go.dev/dl/go1.27.5.linux-{{arch}}.tar.gz
        path: [go/bin]
    groups:
      go:
        tools: [go]
        files: [go.mod, go.sum, "**/*.go"]
    tasks:
      build:
        cmd: go build ./...
        inputs:
          groups: [go]
      test:
        cmd: go test ./...
        depends_on: [$test]
        inputs:
          groups: [go]
```

### `root`

Marks a directory as the top of the [merging](#definition-merging) chain. Definitions from
directories above it are not merged in. Presets are declared in the root `monarch.yaml`.

Defaults to `false`.

```yaml
root: true
```

### `tasks`

A map from a task name to its definition. The simplest definition is a string, which is the command
to run:

```yaml
tasks:
  hello: echo "Hello, World!"
```

The object form has the following fields:

```yaml
tasks:
  build:
    cmd: go build -o bin/{{out}} ./cmd/app
    depends_on: [test]
    inputs:
      groups: [go]
    outputs: [bin/app]
    imports: [../lib:util]
    params:
      out: app
    env:
      CGO_ENABLED: "0"
```

A task is _defined_ when, after every `monarch.yaml` file has been processed, it has a `cmd` and is
not skipped. A task that isn't defined doesn't run and isn't resolved by `$` dependencies.

#### `cmd`

The command to run. It may contain [`{{param}}`](#params) placeholders.

#### `depends_on`

The tasks that must finish before this one starts. Dependencies only control ordering. A task that
needs another task's outputs must also declare them in [`inputs`](#inputs-1).

- `name` is the task `name` in the same directory.
- `$name` is the task `name` in each directory listed in [`dependencies`](#dependencies) that
  defines it.

#### `env`

The environment variables set for the command, as a map from names to string values. Quote values
that YAML would otherwise read as numbers or booleans.

```yaml
env:
  CGO_ENABLED: "0"
  PGHOST: localhost
```

#### `imports`

The [exports](#exports) of other directories that the task needs, as `path:name` references, where
`path` is the directory and `name` is the export. The export's files are placed at the same relative
path in the task's sandbox.

```yaml
imports: [../lib:util]
```

#### `inputs`

Everything the task's sandbox contains. Reading anything that isn't declared is an error. It is
always an object, and all of its fields are optional and can be combined:

```yaml
inputs:
  tools: [go]
  groups: [go]
  files: [testdata/**]
  fetch: https://example.com/schema.json
```

- `tools`: a list of tool names to put on `PATH` for this task.
- `groups`: a list of group names to include.
- `files`: a list of glob patterns matching files in the directory.
- `fetch`: an artifact fetched for this task. See [`fetch`](#fetch).

#### `outputs`

The paths the task produces. After a task finishes, its outputs are linked back to their real paths
in your working tree. On a cache hit the task doesn't run, and its outputs are restored to those
paths if they're missing. A path may contain `{{MONARCH_GENERATED_DIR}}`. See
[third-party dependencies](#third-party-dependencies).

```yaml
outputs: [bin/app]
```

#### `params`

The parameters that fill `{{name}}` placeholders in `cmd`. A value can come from a default here, or
from the command line with `monarch run --params`.

```yaml
tasks:
  test:
    cmd: go test -timeout {{timeout}} {{opts}} ./...
    params:
      timeout: 10s
```

A parameter with no default is optional. If no value is provided, its placeholder is removed from
the command.

A parameter is either a string, which is its default value, or an object with these fields:

- `value`: the default value.
- `pass_to`: a list of dependencies that receive this parameter.

`pass_to` forwards the parameter's current value to the listed dependencies, replacing any default
they have for it. With `value`, it forwards that value instead:

```yaml
tasks:
  build:
    depends_on: [test]
    params:
      out:
        value: app
        pass_to: [test]
```

#### `skip`

When `true`, the task is skipped and treated as not defined.

Defaults to `false`.

### `tools`

A map from a tool name to its definition. A tool is a fetched artifact plus the directories within
it to put on `PATH`. The tool is on `PATH` for the developer when the shell hook is active, and for
any task that lists it in [`inputs.tools`](#inputs-1).

```yaml
tools:
  go:
    fetch: https://go.dev/dl/go1.27.5.linux-{{arch}}.tar.gz
    path: [go/bin]
```

#### `fetch`

Where to download the artifact from. It is either a URL string, whose checksum is recorded in
`monarch.lock` at the root of the codebase, or an object with an explicit checksum, which is used
instead of the lockfile.

```yaml
fetch: https://example.com/tool.tar.gz
```

```yaml
fetch:
  url: https://example.com/tool.tar.gz
  sha256: "<checksum>"
```

The URL may contain `{{arch}}`. Every fetched artifact is verified against its checksum. A `fetch`
object carries its own checksum, so it is not recorded in `monarch.lock`; generators use this form
to pin dependencies to the checksums in your ecosystem's own lockfile.

`fetch` takes the same forms wherever it appears, including in [`inputs`](#inputs-1) and
[`groups`](#groups-1).

#### `path`

The directories inside the artifact to put on `PATH`.

### `workspace`

The directories that make up a workspace. When a task is run from the workspace root, it is run once
for each workspace directory that defines the task.

```yaml
workspace: ["apps/*"]
```
