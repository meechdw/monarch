# Sandbox mechanism and output capture

Every hermetic **Action** runs in a dedicated sandbox created by an in-repo single-threaded native
helper that composes new user, mount, PID, and network namespaces and uses a tmpfs root with
`pivot_root`. Unprivileged user namespaces and mount/PID/network namespace support are hard
prerequisites: if host or container policy denies them, the action fails with an actionable error
rather than degrading to weaker isolation, and `live: true` remains the explicit escape hatch. The
sandbox always creates a fresh user namespace even when Monarch runs as root, maps the invoking
UID/GID 1:1, and drops all capabilities before `exec`. A curated read-only host system view (`/usr`,
`/bin`, `/sbin`, `/lib`, `/lib64`, `/etc`), fresh PID-namespace `/proc`, minimal `/dev`, and
ephemeral tmpfs `/tmp` and `/home/monarch` (`TMPDIR` and `HOME` respectively) are mounted; the
workspace appears at its real absolute path as a synthetic tree containing only declared inputs as
per-path read-only bind mounts, tools appear read-only at `/monarch/tools/<name>`, and the download
store appears read-only at its real path. The root is remounted read-only after setup, network
always runs in a fresh namespace with loopback up only, and the baseline hardening is
`no_new_privs`, capability drop, `nosuid`/`nodev` mounts, and a small seccomp filter blocking
namespace/mount escape syscalls; OverlayFS and Landlock are excluded from v1. Declared outputs are
produced in per-action staging outside the workspace and committed only on success: writable staging
directories cover output paths and parents (so atomic rename works) with declared inputs beneath
them re-bound read-only, and after a zero exit every declared output must exist with no undeclared
entries created in staging before outputs are digested into CAS and atomically installed into the
workspace. Failed, timed-out, or cancelled actions discard staging and leave the workspace
untouched; timeout, grace, logs, and PID-namespace teardown follow ADR-0003.

## Considered Options

- **In-repo native helper vs external bubblewrap/nsjail**: bubblewrap packages the namespace
  primitives but adds a host runtime dependency and still leaves read-only root, timeout, output
  staging, and precise exit status to the caller; nsjail and OCI runtimes are heavier. A custom
  helper owns those behaviors, and because a Go daemon's runtime is multithreaded and cannot
  `unshare(CLONE_NEWUSER)`, the helper is a small single-threaded native process invoked per action
  rather than a Go subcommand.
- **Namespace composition vs Landlock/seccomp-only fallback**: Landlock cannot synthesize or hide
  paths, does not provide PID or full network isolation, and its network rights are ABI-dependent
  (no UDP before ABI 10); seccomp cannot express path policy. Neither satisfies the hermetic
  contract alone, so unavailable namespaces are a hard error rather than a degraded mode.
- **Curated read-only system paths vs whole host root**: binding the whole host root read-only
  exposes undeclared project and host files and metadata; curated system directories keep ordinary
  host tooling working while hiding the rest of the host. Host system binaries and libraries remain
  trusted ambient inputs outside the cache key per ADR-0003.
- **Per-path read-only bind mounts vs materialized input tree or OverlayFS**: bind mounts copy no
  data and expose exactly declared paths; hardlink/symlink staging adds per-file metadata work and
  OverlayFS allows writes to inputs and undeclared paths via copy-up, adds copy-up/fsync cost, and
  needs post-hoc filtering. OverlayFS was rejected; per-path mounts with cost proportional to
  declared paths are accepted in v1.
- **Network namespace vs socket filters**: a fresh network namespace with only loopback is the
  strongest low-complexity denial and isolates abstract Unix sockets; it is always on with no
  per-task opt-in, and loopback is brought up for localhost-only tests and tools.
- **Seccomp baseline vs Landlock hardening**: seccomp can block namespace/mount escapes, `ptrace`,
  `bpf`, `keyctl`, and handle-opening syscalls in a single precompiled filter; Landlock adds
  filesystem/network allowlisting that is largely redundant with namespaces and mount flags while
  carrying ABI skew, so it is excluded from v1.
- **Output staging vs direct workspace writes**: direct writes would mutate the workspace on failure
  and make undeclared writes persistent; staging allows validation, CAS upload, and atomic
  installation. Exact file mountpoints reject atomic rename with `EBUSY`, so writable staging
  directories for output paths/parents with post-run undeclared-entry rejection are used instead.
- **Rootless identity mapping**: mapping the invoking UID/GID 1:1 rather than mapping to root inside
  keeps file ownership and tool expectations normal; always creating a user namespace even as root
  keeps one code path and prevents root from bypassing mount policy.
- **Tmpfs quota and numeric latency SLA**: per-task tmpfs quotas and cgroup/rlimit resource limits
  are deferred with cgroup limits per ADR-0003; setup is constrained qualitatively (no input copies,
  one helper and tmpfs root per action, output-only copies) without a numeric SLA.

## Consequences

- Hermetic actions cannot run on hosts or containers that block unprivileged user namespaces (Debian
  sysctl, Ubuntu AppArmor profiles, unprivileged Docker seccomp profiles); the failure is explicit
  and actionable, and CI/containers must allow namespace creation.
- The sandbox requires Linux with user, mount, PID, and network namespace support and `pivot_root`;
  the helper is security-sensitive native code that needs tests on supported architectures
  (`linux/amd64`, `linux/arm64`).
- Inputs and tools are read-only and no input is copied; mount count and setup cost scale with
  declared inputs/outputs, bounded by namespace and mount limits. Tools and the download store bind
  once.
- Tasks that expect to write anywhere in the source tree fail; writes must land in declared outputs
  or ephemeral `/tmp`/`HOME`. Declared missing outputs fail the action; tasks with no outputs remain
  cacheable. Failed actions leave the workspace untouched and staging is discarded; undeclared
  entries in writable output staging fail the action.
- `/tmp` and `/home/monarch` are ephemeral tmpfs instances with no per-task quota in v1 (kernel
  default cap); cgroup/rlimit CPU, memory, and PID limits remain deferred.
- Networking is unavailable except loopback; host sockets are not mounted and inherited network
  descriptors are closed.
- Every hermetic action runs in its own PID namespace with a PID 1 reaper; lingering descendants are
  killed with the namespace, parent death tears the sandbox down, and timeout/grace behavior is
  unchanged from ADR-0003.
- Host system paths (`/usr`, `/bin`, `/sbin`, `/lib`, `/lib64`, `/etc`) are ambient and outside the
  cache key; new host paths required by tasks must extend the curated set.
