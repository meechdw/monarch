# Task graph and project workspace semantics

Monarch composes multiple **Workspaces** into a **Project** through top-level `dependencies`
pointing at sibling workspace directories, bounded by a **Project root** discovered by walking up to
the nearest `root: true` configuration (otherwise the highest ancestor configuration, otherwise the
workspace itself), and identifies workspaces for caching by path relative to that root.
Cross-workspace task references cover direct dependencies only: `^task` targets every direct
dependency that defines the task, and `path:task` targets a named task in a declared dependency.
Within a workspace, tasks, groups, inputs, and parameters resolve into a static **Action** graph
before execution: groups merge bundles into consuming tasks; source globs expand against a frozen
invocation-start snapshot while dependency outputs flow only by explicit paths; and configuration
fragments produced by language-integration generators are loaded before validation so `plan` sees
the complete graph.

## Considered Options

- **Dynamic glob and configuration expansion**: re-evaluating globs or loading task-generated
  configuration mid-build would let tasks produce configuration and match generated files, but makes
  input sets depend on execution timing, breaks deterministic cache keys, and prevents `plan` from
  showing the full graph. Rejected in favour of static resolution plus pre-graph generation hooks.
- **Implicit forwarding of all parameter values**: forwarding defaults as well as explicit values
  makes a task's default depend on its caller. Rejected in favour of forwarding only explicitly
  supplied or inherited values by matching parameter name.
- **Common-ancestor project roots**: rejected as complex; explicit `root: true` or the highest
  ancestor configuration is predictable and needs no VCS dependency.
- **Task-generated configuration with lazy expansion**: rejected because it requires graph mutation
  mid-build and breaks up-front planning; integration generators run before configuration validation
  instead.

## Consequences

- Generated configuration fragments are merged before validation, so references such as `go-deps`
  exist on first run without a task dependency on the generator.
- Symlink inputs may resolve outside their workspace but must remain inside the project root, and
  their target content is captured as part of the action's inputs.
- Workspace dependency cycles are allowed, while the instantiated action graph must be acyclic.
