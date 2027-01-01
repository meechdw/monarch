# Monarch

Monarch is a hermetic, content-addressed build system. Its configuration describes workspaces,
declarations, and imports.

## Language

**Workspace**: The directory tree governed by a single top-level configuration file. _Avoid_:
Repository, project, package

**Workspace root**: The directory containing a **Workspace**'s top-level configuration file.
_Avoid_: Project root, repo root

**Project**: A set of **Workspaces** connected by workspace dependencies within a single boundary.
_Avoid_: Repository, monorepo

**Project root**: The directory marking a **Project**'s boundary, found by walking up from a
**Workspace** to the nearest configuration marked `root: true`, or else the highest ancestor
configuration, or else the **Workspace** itself. _Avoid_: Repo root

**Workspace dependency**: A declared edge from one **Workspace** to another **Workspace** directory
within the same **Project**. _Avoid_: Package dependency, module

**Declaration**: A named tool, group, or task defined in configuration. _Avoid_: Definition, entry,
symbol

**Import**: A configuration file whose **Declarations** are merged into a **Workspace** through
`use`. _Avoid_: Include, dependency

**Task**: A named **Declaration** that defines an action template: its command, parameters, inputs,
outputs, and dependencies. _Avoid_: Target, job, rule

**Action**: A fully instantiated **Task** with a resolved parameter map, inputs, outputs, tools,
environment, command, and dependencies; the unit of execution and caching. _Avoid_: Task instance,
node

**Sandbox**: The isolated execution environment for a hermetic **Action**, exposing only declared
inputs, tools, and environment, with inputs and tools read-only, only declared outputs and ephemeral
scratch writable, and networking denied. _Avoid_: Container, jail

**Tool**: A named **Declaration** describing an external executable or tool tree that **Actions**
can use. _Avoid_: Dependency, toolchain, package

**Group**: A parameterless, actionless **Declaration** that bundles inputs, tools, environment, and
dependencies into every **Task** that references it. _Avoid_: Bundle, preset, profile

**Parameter**: A named string or string-list value declared by a **Task** with a default, optionally
supplied by CLI or dependency reference, and forwarded to dependencies that declare the same name.
_Avoid_: Arg, variable

**Live task**: A **Task** marked `live: true` that runs non-hermetically on the invoking machine
with attached stdio and is never cached. _Avoid_: Interactive task, host task

**Built-in variable**: A generic `MONARCH_*` value supplied for configuration interpolation, not an
inherited environment variable. _Avoid_: Env var, magic variable

**Integration**: A named top-level **Declaration** that points Monarch at an external command which
generates configuration fragments for a **Workspace** before validation. _Avoid_: Plugin, extension,
language support

**Generated fragment**: A configuration file emitted by an **Integration** into a **Workspace**'s
hidden managed directory and implicitly imported before explicit imports and local declarations.
_Avoid_: Generated config, output config
