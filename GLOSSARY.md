# Monarch

Monarch is a hermetic, content-addressed build system. Its configuration describes workspaces,
declarations, and imports.

## Language

**Workspace**: The directory tree governed by a single top-level configuration file. _Avoid_:
Repository, project, package

**Workspace root**: The directory containing a **Workspace**'s top-level configuration file.
_Avoid_: Project root, repo root

**Declaration**: A named tool, group, or task defined in configuration. _Avoid_: Definition, entry,
symbol

**Import**: A configuration file whose **Declarations** are merged into a **Workspace** through
`use`. _Avoid_: Include, dependency
