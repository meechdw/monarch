# Configuration import semantics

Monarch configuration is composed through flat, ordered `use` imports: imports merge declarations by
kind and name into one namespace, later sources override earlier scalars, maps merge recursively,
and arrays append. Imports resolve relative to the importing file and may point outside the
**workspace root** so nested workspaces can share parent configuration, while declaration paths
remain relative to and confined within the **workspace root**; absolute import paths are rejected
for portability.

## Considered Options

- **Errors on duplicate declarations vs ordered merge**: ordered merge allows shared base
  configuration to be layered without restating whole declarations; conflicts between unrelated
  imports are the cost.
- **Replace vs append arrays**: append supports extending base declarations; glob negation covers
  exclusions since remove/delete syntax was deferred.
- **Confining imports to the workspace root**: rejected because project-root shared configuration
  should be reusable by nested workspaces.

## Consequences

- Declaration file paths in shared imported files match files in the importing workspace, not the
  shared file's directory.
- Selective imports pull in the transitive closure of referenced declarations from the same file.
- Repeated imports deduplicate by canonical path and union selections; cycles are hard errors.
