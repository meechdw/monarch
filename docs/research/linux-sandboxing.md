# Linux sandboxing mechanisms for Monarch's hermetic execution contract

Research for issue #3. This note records facts and trade-offs about Linux primitives and sandbox
tools; it does not choose a final mechanism.

Date: 2026-12-31. Primary sources are linked inline; source documents are current as of that date
(kernel mainline 7.4, Linux man-pages 6.20, bubblewrap `main`).

## Contract being evaluated

Monarch is a Linux-only hermetic, content-addressed build system. From the repository README and the
issue framing, an execution sandbox needs to:

- expose only declared inputs, tools, and environment at their normal workspace paths;
- make inputs and tools read-only;
- make only declared output paths writable, plus ephemeral `tmp`/`HOME`;
- deny network access for tasks;
- isolate and reliably clean up the task process tree;
- support signal/timeout handling and capture stdout/stderr and output files;
- avoid excessive filesystem overhead and be cheap enough to create per action;
- work rootless/unprivileged on mainstream Linux, with acceptable kernel/distro requirements.

Tool fetching happens outside the sandbox, so the sandbox only consumes already-present paths.

## 1. User namespaces

User namespaces isolate user and group IDs and grant a full capability set **within** the new
namespace, but only capabilities that apply to resources owned by that namespace; actions affecting
the initial user namespace (such as changing time, loading modules, or mounting block devices) still
require initial-namespace privilege
([user_namespaces(7)](https://man7.org/linux/man-pages/man7/user_namespaces.7.html),
[kernel threat model](https://docs.kernel.org/process/threat-model.html)).

- **Rootless operation:** since Linux 3.8 an unprivileged process can create a user namespace with
  `CLONE_NEWUSER`; combining `CLONE_NEWUSER` with other `CLONE_NEW*` flags in one `clone`/`unshare`
  succeeds because the user namespace is created first and owns the other namespaces
  ([user_namespaces(7)](https://man7.org/linux/man-pages/man7/user_namespaces.7.html),
  [unshare(2)](https://man7.org/linux/man-pages/man2/unshare.2.html)).
- **Mapping limits:** an unprivileged writer of `uid_map`/`gid_map` can write a single line mapping
  its own effective UID/GID to one ID in the child; for `gid_map`, `setgroups` must first be denied
  via `/proc/pid/setgroups`. Mapping UID 0 in the parent also requires `CAP_SETFCAP` since Linux
  5.12. Broader or subordinate ID mappings require privilege or helpers such as
  `newuidmap`/`newgidmap`
  ([user_namespaces(7)](https://man7.org/linux/man-pages/man7/user_namespaces.7.html)). For build
  tasks, the common pattern is to map the invoking user to the sandbox user (or to root in the
  namespace) and drop all namespaced capabilities before exec.
- **Kernel requirements:** `CONFIG_USER_NS`; user namespaces are not a compile-time default
  (`default n` in [init/Kconfig](https://github.com/torvalds/linux/blob/master/init/Kconfig)).
  Mounting `/proc`, `/sys`, `devpts`, `tmpfs`, `ramfs`, `mqueue`, `bpf`, and overlayfs with
  `CAP_SYS_ADMIN` in the owning user namespace is allowed; block-based filesystems require the
  initial user namespace
  ([user_namespaces(7)](https://man7.org/linux/man-pages/man7/user_namespaces.7.html)). Nested depth
  is limited to 32 levels, and per-user namespace counts are capped by
  `/proc/sys/user/max_*_namespaces` (failures return `ENOSPC`)
  ([namespaces(7)](https://man7.org/linux/man-pages/man7/namespaces.7.html),
  [user_namespaces(7)](https://man7.org/linux/man-pages/man7/user_namespaces.7.html)).
- **Distro restrictions:** Debian kernels have a `kernel.unprivileged_userns_clone` sysctl. Ubuntu
  23.10+ ships AppArmor-based unprivileged user namespace restrictions controlled by
  `/proc/sys/kernel/apparmor_restrict_unprivileged_userns`; on Ubuntu 24.04 the AppArmor package
  enables it via `/usr/lib/sysctl.d/10-apparmor.conf`. Unconfined processes without `CAP_SYS_ADMIN`
  are denied `userns_create` unless confined by a profile that has an `allow userns create,` rule
  (or the admin turns the sysctl off). Confined applications need that rule in their profile;
  AppArmor profiles in the distro package cover selected applications
  ([AppArmor wiki](https://gitlab.com/apparmor/apparmor/-/wikis/unprivileged_userns_restriction),
  [Ubuntu AppArmor documentation](https://documentation.ubuntu.com/security/security-features/privilege-restriction/apparmor/)).
  This means a custom launcher binary or an installed `bwrap` must be allowed by host policy; host
  policy can also block namespace creation in containers/CI.
- **Threading constraint:** `unshare(CLONE_NEWUSER)` requires the calling process not be
  multithreaded, which matters for a Go daemon whose runtime is multithreaded; sandbox setup is
  therefore normally done in a dedicated helper process before it execs the task
  ([unshare(2)](https://man7.org/linux/man-pages/man2/unshare.2.html)).
- **Contract role:** enables the other namespaces rootlessly; does not itself isolate files,
  network, or processes. It also creates kernel attack surface; bubblewrap has `--disable-userns` to
  block nested user namespace creation, implemented by setting `user.max_user_namespaces=1` and
  entering a nested user namespace
  ([bwrap(1)](https://github.com/containers/bubblewrap/blob/main/bwrap.xml)). Newer Landlock (ABI
  12, current Linux 7.4 docs) can also gate namespace creation and capability use
  ([Landlock docs](https://docs.kernel.org/userspace-api/landlock.html)).

## 2. Mount namespaces

Mount namespaces give each set of processes its own mount list
([mount_namespaces(7)](https://man7.org/linux/man-pages/man7/mount_namespaces.7.html)). They are the
core mechanism for presenting declared inputs and tools at normal workspace paths while hiding
everything else.

- **Rootless operation:** creating a mount namespace with `clone`/`unshare(CLONE_NEWNS)` requires
  `CAP_SYS_ADMIN` in the owning user namespace; rootless operation therefore composes a user
  namespace with the mount namespace
  ([unshare(2)](https://man7.org/linux/man-pages/man2/unshare.2.html),
  [user_namespaces(7)](https://man7.org/linux/man-pages/man7/user_namespaces.7.html)).
- **Propagation:** when a new mount namespace is created it receives a copy of the parent's mount
  list. systemd marks host mounts `MS_SHARED` at boot, so a sandbox must mark its root private or
  slave (for example `mount(NULL, "/", NULL, MS_SLAVE | MS_REC, NULL)`) to avoid propagating mounts
  back to the host
  ([mount_namespaces(7)](https://man7.org/linux/man-pages/man7/mount_namespaces.7.html)).
- **Less-privileged (user-namespace-owned) mount namespaces:** shared mounts become slaves; mounts
  inherited as a unit are locked together and may not be individually unmounted; `MS_RDONLY`,
  `MS_NOSUID`, `MS_NOEXEC`, and atime flags from a more privileged namespace are locked and cannot
  be cleared. New mounts can still be stacked over inherited ones. This is why sandboxes typically
  mount a fresh tmpfs root and `pivot_root` into it rather than trying to unmount host mounts one by
  one ([mount_namespaces(7)](https://man7.org/linux/man-pages/man7/mount_namespaces.7.html)).
- **Allowed mounts:** with `CAP_SYS_ADMIN` in the owning user namespace, bind mounts and the
  filesystem types listed above (`tmpfs`, `proc`, `sysfs`, `devpts`, `mqueue`, `ramfs`, `bpf`,
  `overlayfs` since 5.11) are permitted
  ([user_namespaces(7)](https://man7.org/linux/man-pages/man7/user_namespaces.7.html)). Bind mounts
  are metadata-only operations that make an existing file/directory subtree visible at another point
  and can cross filesystem boundaries
  ([mount(2)](https://man7.org/linux/man-pages/man2/mount.2.html)). Read-only bind mounts are
  produced by a bind followed by a `MS_REMOUNT | MS_BIND | MS_RDONLY` remount; the initial `MS_BIND`
  ignores other flags ([mount(2)](https://man7.org/linux/man-pages/man2/mount.2.html)). In an
  unprivileged mount namespace, `MS_BIND` without `MS_REC` can fail with `EINVAL` when the source
  has submounts that would be exposed
  ([mount(2)](https://man7.org/linux/man-pages/man2/mount.2.html)).
- **Contract fit:** a tmpfs root populated with read-only bind mounts for declared inputs/tools at
  their normal paths, read-write bind mounts (to per-action staging directories) for declared
  outputs, and tmpfs mounts for `/tmp` and `HOME` gives path visibility, read-only inputs, writable
  outputs, and ephemeral scratch space. tmpfs contents reside in virtual memory (swap may be used),
  default to a 50% size limit unless `size=` is set, and are discarded on unmount, so scratch is
  ephemeral but consumes memory ([tmpfs(5)](https://man7.org/linux/man-pages/man5/tmpfs.5.html)).
  The root tmpfs can be remounted read-only after setting up submounts so undeclared writes fail
  rather than landing in an ephemeral root (see the bubblewrap section—bubblewrap does not do this
  automatically).
- **Limits and costs:** mount creation is cheap (no data copy for binds), but each declared path
  normally costs a mount syscall (or a prepared input tree can be bound once). The number of mounts
  in a namespace is bounded by `/proc/sys/fs/mount-max`; exceeding it returns `ENOSPC`
  ([mount(2)](https://man7.org/linux/man-pages/man2/mount.2.html)). Mount namespaces do not isolate
  processes, PIDs, or networking, and do not impose resource limits.

## 3. `pivot_root` and `chroot`

- **`pivot_root(2)`** changes the root mount of the caller's mount namespace and moves the old root
  under the new root. It requires `CAP_SYS_ADMIN` in the user namespace owning the mount namespace;
  `new_root` and `put_old` must be directories, `new_root` must be a mount point, neither may be on
  the same mount as the current root, the current root must be a mount point, and the relevant
  parent mounts must not be `MS_SHARED`. The `pivot_root(".", ".")` idiom followed by
  `umount2(".", MNT_DETACH)` avoids a temporary put_old directory
  ([pivot_root(2)](https://man7.org/linux/man-pages/man2/pivot_root.2.html)). It is usable
  rootlessly inside a user + mount namespace where the caller has `CAP_SYS_ADMIN`; bubblewrap uses
  this exact pattern
  ([bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c)).
- **`chroot(2)`** only changes pathname resolution root; it requires `CAP_SYS_CHROOT` in the user
  namespace and is explicitly **not** a security mechanism. A process can escape via a directory
  moved out of the chroot, by retaining an open file descriptor to outside, or with root via
  `chroot`/`chdir` tricks; `chroot` does not change cwd or close inherited fds
  ([chroot(2)](https://man7.org/linux/man-pages/man2/chroot.2.html)). If used, it should be combined
  with dropped capabilities, closed fds, a mount namespace, and preferably replaced by
  `pivot_root` + unmounting the old root. Note Landlock denies mount/`pivot_root` topology changes
  but does not deny `chroot` ([Landlock docs](https://docs.kernel.org/userspace-api/landlock.html)).

## 4. OverlayFS

OverlayFS merges a writable `upperdir` over one or more `lowerdir`s; lookups and reads come from the
upper layer first and then lower layers, while modifications create/copy objects in the upper layer
([OverlayFS docs](https://docs.kernel.org/filesystems/overlayfs.html)). Relevant properties:

- **Rootless/unprivileged:** mountable in a user namespace since Linux 5.11
  ([user_namespaces(7)](https://man7.org/linux/man-pages/man7/user_namespaces.7.html)). The
  `userxattr` mount option switches overlay metadata xattrs from `trusted.overlay.*` to
  `user.overlay.*` and is specifically useful for unprivileged mounting
  ([OverlayFS docs](https://docs.kernel.org/filesystems/overlayfs.html)); bubblewrap always adds
  `userxattr` for its overlay mounts
  ([bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c)). Kernel support
  requires `CONFIG_OVERLAY_FS`
  ([Kconfig](https://github.com/torvalds/linux/blob/master/fs/overlayfs/Kconfig)).
- **Storage requirements:** lower layers may be read-only and may be shared by multiple overlay
  mounts; upper and work directories must be on the same filesystem and must not be reused by
  concurrent overlay mounts; the upper filesystem must support `trusted.*` or `user.*` xattrs and
  valid `d_type` in readdir (NFS is not suitable); underlying filesystems must not be changed while
  the overlay is mounted, and offline lower changes can violate features such as `metacopy`,
  `index`, `xino`, and `redirect_dir`
  ([OverlayFS docs](https://docs.kernel.org/filesystems/overlayfs.html)).
- **Read-only vs writable:** a lower layer is not modified, but a task writing to a lower path
  triggers copy-up and the write succeeds in the upper layer. Therefore "inputs read-only" is only
  preserved for the underlying input store; the sandbox view is writable unless input paths are
  additionally mounted read-only (for example a read-only bind over the overlay path) or write
  access is denied by a policy (for example Landlock). Likewise, "only declared outputs writable" is
  not enforced by overlay itself: every path in the merged view can copy up; declared outputs must
  be extracted/validated from the upper layer, and undeclared upper entries detected or rejected.
- **Copy-up cost and semantics:** the first modification copies up the file and its parent
  directories; by default OverlayFS calls `fsync` on the upper file before completing data copy-up
  (configurable via `fsync=`, with `volatile` skipping sync at the cost of crash durability).
  Metadata copy-up (`metacopy`) can delay data copy. Renaming a lower/merged directory returns
  `EXDEV` unless `redirect_dir` is enabled; hard links can break on copy-up unless `index` is
  enabled; `st_dev`/ `st_ino` behavior depends on layer filesystems and `xino`; non-POSIX behaviors
  include not updating lower atime, not reflecting subsequent lower changes in `MAP_SHARED`
  read-only mappings, and not enforcing `ETXTBSY` for executing a lower file
  ([OverlayFS docs](https://docs.kernel.org/filesystems/overlayfs.html)).
- **Path mapping limits:** multiple lowerdirs are stacked directory trees merged by relative path;
  overlayfs does not alias individual content-addressed blobs to arbitrary workspace paths. An
  overlay lowerdir must be an already-shaped input tree (potentially built with bind mounts, links,
  or a materialized tree). Within one overlay, a lower directory cannot be an ancestor of another
  ([OverlayFS docs](https://docs.kernel.org/filesystems/overlayfs.html),
  [bwrap(1)](https://github.com/containers/bubblewrap/blob/main/bwrap.xml)).
- **Landlock interaction:** Landlock policies apply to a filesystem hierarchy; an OverlayFS layer
  and the merged hierarchy are standalone hierarchies, so a rule on an overlay layer does not
  restrict the merged view and vice versa
  ([Landlock docs](https://docs.kernel.org/userspace-api/landlock.html)).
- **Performance:** reads of unmodified files come directly from lower layers, but any write pays
  copy-up cost (whole file unless `metacopy` is available), plus upper/work directory creation and
  overlay metadata. Per-action overlay mount is cheap when few/no files are modified; it is
  attractive for tasks that expect a build-in-place source tree and whose writes can be captured as
  a diff, but it is not a zero-copy mechanism once writes occur. bubblewrap's `--tmp-overlay` puts
  the upper layer in an invisible tmpfs (writes are not persisted/capturable from the host);
  `--overlay RWSRC WORKDIR DEST` uses a host directory for writes and a same-filesystem empty
  workdir ([bwrap(1)](https://github.com/containers/bubblewrap/blob/main/bwrap.xml)).

## 5. Landlock

Landlock is a stackable Linux Security Module that lets any process, including unprivileged ones,
irreversibly restrict itself and its future children using filesystem hierarchy rules, optional
network port rules, IPC scoping, and (in current kernels) capability/namespace rules
([Landlock docs](https://docs.kernel.org/userspace-api/landlock.html),
[landlock(7)](https://man7.org/linux/man-pages/man7/landlock.7.html)).

- **Rootless operation:** no user namespace is required. An unprivileged process must set
  `PR_SET_NO_NEW_PRIVS` (or have `CAP_SYS_ADMIN` in its namespace) before `landlock_restrict_self`;
  once enforced, restrictions cannot be removed and are inherited across `clone`/`fork`/`exec`
  ([Landlock docs](https://docs.kernel.org/userspace-api/landlock.html)). Best-effort users query
  the ABI version at runtime and mask unsupported rights.
- **Kernel requirements and ABI skew:** requires `CONFIG_SECURITY_LANDLOCK=y` and Landlock included
  in `CONFIG_LSM` or the `lsm=` boot parameter; enabled status is reported in kernel logs as
  `landlock: Up and running.`
  ([Landlock docs](https://docs.kernel.org/userspace-api/landlock.html)). Landlock was introduced in
  Linux 5.13 (`CONFIG_SECURITY_LANDLOCK`). The `landlock(7)` table maps ABI versions to mainline
  kernels: ABI 1/5.13 (filesystem rights), 2/5.19 (`REFER` rename/link), 3/6.2 (`TRUNCATE`), 4/6.7
  (TCP bind/connect), 5/6.10 (device ioctl), 6/6.12 (scope abstract Unix socket and signal), 7/6.15
  (audit log flags), 8/7.0 (TSYNC across threads), 9/7.1 (pathname Unix socket resolution), 10/7.2
  (UDP bind/connect-send and quiet rules)
  ([landlock(7)](https://man7.org/linux/man-pages/man7/landlock.7.html)). Current kernel 7.4 docs
  additionally document ABI 11 (`LANDLOCK_RESTRICT_SELF_NO_NEW_PRIVS`) and ABI 12 (capability-use
  and namespace-use permission rules)
  ([Landlock docs](https://docs.kernel.org/userspace-api/landlock.html)). Distro kernels may
  backport features independently of version; query ABI rather than kernel version. Mainstream LTS
  6.18 therefore has filesystem, TCP, signal/abstract-socket scoping, and audit flags (up to ABI 7),
  but not UDP, TSYNC, pathname-Unix, capability, or namespace controls.
- **Filesystem rules:** rules are added with `O_PATH` fds (`LANDLOCK_RULE_PATH_BENEATH`) and allow
  selected access rights beneath a hierarchy; rights not granted are denied for handled actions. A
  ruleset handles a chosen set of rights
  (read/write/execute/read-dir/make/remove/rename/link/truncate/ ioctl-dev/resolve-unix).
  `LANDLOCK_ACCESS_FS_REFER` is always initially denied. Rights are checked when opening files or
  performing directory mutations; rights such as `TRUNCATE` and `IOCTL_DEV` are attached to the
  opened file descriptor. Files opened before enforcement are not restricted
  ([Landlock docs](https://docs.kernel.org/userspace-api/landlock.html),
  [landlock(7)](https://man7.org/linux/man-pages/man7/landlock.7.html)).
- **What it does not do:** Landlock is an access-control layer, not a namespace or path-hiding
  mechanism. It does not create mounts or make content-addressed content appear at workspace paths;
  undeclared paths still exist and metadata operations such as `stat`/`getattr` are not mediated
  (the kernel's `security/landlock/fs.c` hook list has `file_open`, `path_*`, `file_truncate`,
  `file_ioctl`, etc., but no inode-getattr/stat hook, and its `hook_file_open` comment notes that
  `O_PATH` opens request no access and are left to future evolution)
  ([security/landlock/fs.c](https://github.com/torvalds/linux/blob/master/security/landlock/fs.c)).
  It denies mount/pivot_root filesystem topology changes after enforcement, but not `chroot`;
  special filesystems such as pipes, sockets, `/proc/<pid>/fd/*`, and nsfs are not explicitly
  restrictable (ptrace restrictions still apply). Ruleset layers are limited to 16 stacked layers,
  and kernel memory for rulesets is accounted
  ([Landlock docs](https://docs.kernel.org/userspace-api/landlock.html)).
- **Network:** ABI 4+ supports TCP bind/connect port rules; ABI 10+ adds UDP bind/connect-send port
  rules. By handling those rights and granting no port rules, TCP/UDP can be denied. Other protocols
  (for example ICMP/raw sockets) are not covered by these rules; there is no network namespace or
  full socket protocol isolation
  ([Landlock docs](https://docs.kernel.org/userspace-api/landlock.html),
  [landlock(7)](https://man7.org/linux/man-pages/man7/landlock.7.html)). ABI 6 can scope signal
  delivery and abstract Unix sockets to the same/nested Landlock domain; ABI 9 adds pathname Unix
  socket resolution control.
- **Threads:** enforcement is per-thread unless `LANDLOCK_RESTRICT_SELF_TSYNC` is used, which is
  only available in ABI 8+ (Linux 7.0+); on older kernels the enforcing process must be
  single-threaded (or only the enforcing thread and its children are restricted)
  ([Landlock docs](https://docs.kernel.org/userspace-api/landlock.html)).
- **Contract fit and cost:** Landlock can cheaply enforce read-only inputs, writable outputs, and
  executable tools when those paths already exist on the host and the task runs with normal host
  paths (no path remapping needed). It cannot synthesize the CAS workspace view, cannot hide
  undeclared files' metadata, and its network support is partial and kernel-version dependent. It
  provides no PID/process-tree cleanup, timeout, resource limits, or output capture. Its performance
  impact is per-open LSM checks with negligible data movement, and ruleset setup scales with the
  number of allowed path hierarchies. It is a natural defense-in-depth layer inside a mount
  namespace, but must be applied after mount/pivot_root setup because it denies those topology
  changes, and on OverlayFS rules must target the merged hierarchy.

## 6. seccomp

Seccomp BPF filters restrict the system calls and arguments a thread may make. The kernel
documentation is explicit that "system call filtering isn't a sandbox" and should be combined with
other hardening/LSM mechanisms
([seccomp_filter docs](https://docs.kernel.org/userspace-api/seccomp_filter.html)).

- **Rootless operation:** installing a `SECCOMP_MODE_FILTER` requires either `CAP_SYS_ADMIN` in the
  caller's user namespace or `no_new_privs` set via `PR_SET_NO_NEW_PRIVS`; the filter is inherited
  across `fork`/`clone` (if allowed) and `execve`, and cannot be removed
  ([seccomp(2)](https://man7.org/linux/man-pages/man2/seccomp.2.html)).
- **Kernel requirements:** `CONFIG_SECCOMP` and `CONFIG_SECCOMP_FILTER` (and architecture support
  for filter mode). Invalid or oversized programs fail; layered filters increase evaluation time.
- **Limits:** the BPF program sees syscall number, argument registers, architecture, instruction
  pointer, and flags, but **cannot dereference pointers**, so it cannot implement pathname- or
  content-based filesystem policy; it is TOCTOU-free but only argument-level/coarse
  ([seccomp_filter docs](https://docs.kernel.org/userspace-api/seccomp_filter.html),
  [seccomp(2)](https://man7.org/linux/man-pages/man2/seccomp.2.html)). Filters apply per thread;
  `SECCOMP_FILTER_FLAG_TSYNC` synchronizes other threads but fails if another thread has a divergent
  filter tree or is in strict mode
  ([seccomp(2)](https://man7.org/linux/man-pages/man2/seccomp.2.html)). Filters are evaluated on
  syscall entry; `SECCOMP_RET_TRACE` must not allow `ptrace` of a sandboxed process without extreme
  care because a tracer can skip/rewrite the syscall
  ([seccomp_filter docs](https://docs.kernel.org/userspace-api/seccomp_filter.html)). User
  notification (`SECCOMP_RET_USER_NOTIF`, Linux 5.0+) can delegate a syscall to a supervisor, but
  adds a supervisor protocol and TOCTOU/signal complications documented by the kernel
  ([seccomp_filter docs](https://docs.kernel.org/userspace-api/seccomp_filter.html)).
- **Contract fit:** seccomp cannot enforce filesystem visibility, read-only inputs, writable output
  paths, or process-tree cleanup. It can complement them by blocking syscalls such as
  `mount`/`unshare`/`ptrace`/`bpf`/`keyctl` and by filtering socket creation arguments for network
  denial, but argument-level network filters are weaker than a network namespace. It can also block
  namespace creation flags to prevent escaping the sandbox topology. It has no
  timeout/output/resource functionality. Overhead is per-syscall BPF evaluation, small for typical
  filters; a precompiled filter can be installed per action cheaply. In Go, filters are easiest to
  install in a small single-threaded helper before `execve` (or with `TSYNC`).

## 7. cgroups

cgroup v2 is a unified, hierarchical resource-control interface; it is not a filesystem, network, or
process-ID isolation mechanism
([cgroup-v2 docs](https://docs.kernel.org/admin-guide/cgroup-v2.html)).

- **Capabilities:** controllers include `cpu`, `cpuset`, `io`, `memory`, and `pids`; useful controls
  include `memory.max`, `cpu.max`, `pids.max`, `io.max`. A cgroup contains its descendants' resource
  usage, and `pids.max` hard-limits task count
  ([cgroup-v2 docs](https://docs.kernel.org/admin-guide/cgroup-v2.html)). `cgroup.kill` (write-only
  `1` in non-root cgroups) SIGKILLs the cgroup and all descendants, handling concurrent forks and
  migrations ([cgroup-v2 docs](https://docs.kernel.org/admin-guide/cgroup-v2.html)). `cgroup.events`
  exposes `populated` state. There is no kernel network isolation controller; the systemd
  `Delegate=` list includes optional bpf firewall/device/socket-bind controllers, but those are
  systemd/BPF integrations, not core cgroup networking
  ([systemd.resource-control(5)](https://www.freedesktop.org/software/systemd/man/latest/systemd.resource-control.html)).
- **Rootless requirements:** creating and populating cgroups requires write access to the cgroup
  hierarchy. cgroup v2 supports delegation: an admin grants write access to a subtree and its
  `cgroup.procs`/`cgroup.threads`/`cgroup.subtree_control` files, or a cgroup namespace with
  `nsdelegate` acts as a delegation boundary
  ([cgroup-v2 docs](https://docs.kernel.org/admin-guide/cgroup-v2.html)). On systemd systems the
  user manager `user@.service` has `Delegate=yes`; rootless runtimes such as rootless runc use the
  systemd cgroup driver (via D-Bus/systemd user session) to get a delegated scope. Typically only
  `memory` and `pids` are delegated to non-root users by default; other controllers require a
  `Delegate=cpu cpuset io memory pids` drop-in for `user@.service`, and `dbus-user-session`/D-Bus
  must be running
  ([runc cgroup v2 docs](https://github.com/opencontainers/runc/blob/main/docs/cgroup-v2.md),
  [systemd CGROUP_DELEGATION](https://github.com/systemd/systemd/blob/main/docs/CGROUP_DELEGATION.md)).
  Without systemd or an administrator-delegated subtree, an unprivileged user cannot use cgroups. A
  cgroup namespace alone only virtualizes the `/proc/<pid>/cgroup` and cgroup mount view; it does
  not grant permission to control external cgroups and processes can move into/out of the namespace
  root if they have access to external cgroups
  ([cgroup-v2 docs](https://docs.kernel.org/admin-guide/cgroup-v2.html)).
- **Delegation containment caveat:** delegation containment prevents a delegatee from moving
  processes into or out of the whole delegated subtree, but within a delegated subtree the delegatee
  may migrate processes freely
  ([cgroup-v2 docs](https://docs.kernel.org/admin-guide/cgroup-v2.html)). If the task runs with the
  same UID as Monarch and can see/write the per-action cgroup's parent, it may be able to move
  itself among sibling cgroups; cgroup-based cleanup/limits are strongest when the task is also
  denied cgroupfs access (for example hidden by the mount namespace) or when each action is a
  separately managed systemd scope.
- **Process cleanup/cost:** cgroups automatically capture all descendants and `cgroup.kill` is a
  robust tree kill without relying on PID namespaces; cgroup migration is documented as "a
  relatively expensive operation and stateful resources such as memory are not moved together with
  the process" ([cgroup-v2 docs](https://docs.kernel.org/admin-guide/cgroup-v2.html)). Creating
  per-action cgroups is feasible in a delegated subtree (directory creation + writing PIDs), while
  going through systemd transient scopes adds D-Bus/unit overhead. cgroups provide no stdout/stderr
  capture or signal/timeout semantics beyond killing and accounting (memory.events/oom_kill,
  pids.events) and no filesystem path policy.
- **Kernel/distro requirements:** `CONFIG_CGROUPS`, cgroup v2 mounted (distributions such as Debian
  11+, Ubuntu 21.10+, Fedora 31+, Arch since 2021, RHEL 9+ use v2 by default); legacy v1 delegation
  is not safe/permitted for unprivileged services in systemd
  ([runc cgroup v2 docs](https://github.com/opencontainers/runc/blob/main/docs/cgroup-v2.md),
  [systemd.resource-control(5)](https://www.freedesktop.org/software/systemd/man/latest/systemd.resource-control.html)).

## 8. PID, network, and other namespaces

### PID namespaces

A new PID namespace gives the first child PID 1 (namespace init); if init terminates, the kernel
kills all remaining processes in the namespace via SIGKILL, and no new processes can be created in
it. Init adopts orphaned children; processes in the namespace cannot see or signal ancestors, while
processes in an ancestor namespace can signal init only for signals init has a handler for, except
SIGKILL/SIGSTOP which are forcibly delivered. Mounting a new procfs inside the PID namespace shows
only processes visible in that namespace
([pid_namespaces(7)](https://man7.org/linux/man-pages/man7/pid_namespaces.7.html)).

- Requires `CONFIG_PID_NS`; creation requires `CAP_SYS_ADMIN` in the owning user namespace (so
  rootless composition starts with a user namespace)
  ([pid_namespaces(7)](https://man7.org/linux/man-pages/man7/pid_namespaces.7.html),
  [unshare(2)](https://man7.org/linux/man-pages/man2/unshare.2.html)).
- Gives process-tree containment, PID hiding, and a kernel-enforced cleanup trigger when init exits;
  it does not limit memory/CPU/PIDs and does not capture output. A reaper must run as init (avoiding
  zombies). For graceful timeout, note that init only receives non-SIGKILL signals from an ancestor
  if it handled them; SIGKILL is always delivered and triggers namespace cleanup. Timeout logic and
  status interpretation remain the caller's responsibility.

### Network namespaces

Network namespaces isolate network devices, IPv4/IPv6 stacks, routing tables, firewall rules,
sockets/ports, `/proc/net`, `/sys/class/net`, and abstract Unix socket names; a new namespace has
only its own loopback device (bubblewrap brings loopback up). Physical devices belong to one
namespace and return to the initial namespace when the namespace is freed
([network_namespaces(7)](https://man7.org/linux/man-pages/man7/network_namespaces.7.html),
[bubblewrap README](https://github.com/containers/bubblewrap/blob/main/README.md),
[bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c)).

- Requires `CONFIG_NET_NS`; creation requires `CAP_SYS_ADMIN` in the owning user namespace, so it is
  rootless when composed with a user namespace. The new netns has no route to the host/external
  network unless the host explicitly wires one in; pathname Unix sockets are filesystem objects and
  are only reachable if their filesystem paths are visible, while abstract Unix sockets are isolated
  by the netns
  ([network_namespaces(7)](https://man7.org/linux/man-pages/man7/network_namespaces.7.html)).
- This is the strongest low-complexity network denial: no external interfaces, no TCP/UDP/ICMP
  connectivity, and loopback can be used for local tests/daemons. Inherited network fds from the
  launcher must be closed. It does not affect filesystem/process visibility by itself.

### IPC, UTS, cgroup, time namespaces

These provide narrower isolation (System V/POSIX IPC, hostname/domain, cgroup path view, and
boot/monotonic clock offsets respectively) and are candidates for defense-in-depth/determinism, not
substitutes for the filesystem/network/PID mechanisms above
([namespaces(7)](https://man7.org/linux/man-pages/man7/namespaces.7.html)). The cgroup namespace
only virtualizes cgroup paths and is distinct from cgroup resource control
([cgroup-v2 docs](https://docs.kernel.org/admin-guide/cgroup-v2.html)).

## 9. Bubblewrap (`bwrap`)

Bubblewrap is a low-level unprivileged sandbox tool used by Flatpak and others. It creates a fresh
mount namespace with a tmpfs root, optionally new user, IPC, PID, network, UTS, and cgroup
namespaces, and builds a filesystem view through ro/rw bind mounts, tmpfs, proc/dev mounts, and
overlay mounts ([bwrap(1)](https://github.com/containers/bubblewrap/blob/main/bwrap.xml),
[bubblewrap README](https://github.com/containers/bubblewrap/blob/main/README.md)).

- **Unprivileged operation:** bubblewrap uses user namespaces and removed its historical setuid
  mode; any non-root user requires unprivileged user namespace creation. If non-root, it
  automatically requests a user namespace; distro policies described in section 1 (Debian sysctl,
  Ubuntu AppArmor userns restriction) directly affect `bwrap`
  ([bubblewrap README](https://github.com/containers/bubblewrap/blob/main/README.md),
  [bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c)).
- **Implementation properties:** creates mount namespace always; `--unshare-all` adds user-try, IPC,
  PID, network, UTS, and cgroup-try (network can be retained with `--share-net`). It marks the old
  root slave, mounts a tmpfs, uses `pivot_root`, mounts the requested paths in command-line order,
  sets old root private, and lazy-unmounts it. It sets `PR_SET_NO_NEW_PRIVS` unconditionally; drops
  capabilities by default (`--cap-add`/`--cap-drop` for root); supports `--clearenv`/`--setenv`,
  `--chdir`, `--umask`, `--hostname`, `--new-session` (setsid, avoids terminal injection),
  `--die-with-parent` (PDEATHSIG SIGKILL), `--disable-userns`, and loading caller-compiled seccomp
  BPF via `--seccomp`/`--add-seccomp-fd`
  ([bwrap(1)](https://github.com/containers/bubblewrap/blob/main/bwrap.xml),
  [bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c),
  [bubblewrap README](https://github.com/containers/bubblewrap/blob/main/README.md)).
- **Filesystem contract fit:** `--ro-bind` for declared inputs/tools, `--bind` (or `--bind-data`) to
  per-action output staging directories/files for declared outputs, `--tmpfs` for `/tmp` and `HOME`,
  `--overlay`/`--tmp-overlay` where a mutable tree is desired, and `--proc`/`--dev` as needed.
  Missing parent directories are created automatically by bwrap options
  ([bwrap(1)](https://github.com/containers/bubblewrap/blob/main/bwrap.xml)). Caveat: the tmpfs root
  itself is mounted writable (bwrap mounts it with only `MS_NODEV | MS_NOSUID`), so undeclared paths
  can be written inside the ephemeral root unless the caller remounts it read-only (for example
  `--remount-ro /` after setting up writable submounts, since `--remount-ro` works only on the named
  mount point and not recursively beneath it)
  ([bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c),
  [bwrap(1)](https://github.com/containers/bubblewrap/blob/main/bwrap.xml)). Environment is
  inherited unless `--clearenv` is specified.
- **Network:** `--unshare-net` gives a network namespace with only loopback; bubblewrap configures
  loopback ([bubblewrap README](https://github.com/containers/bubblewrap/blob/main/README.md),
  [bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c)).
- **Process tree, signals, timeout:** with `--unshare-pid` bwrap runs a minimal PID 1 reaper; it
  detects when the initial application (PID 2) exits, reports its exit status to the outer monitor,
  and PID 1 exits when no sandbox processes remain
  ([bwrap(1)](https://github.com/containers/bubblewrap/blob/main/bwrap.xml),
  [bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c)).
  `--die-with-parent` sets `PR_SET_PDEATHSIG=SIGKILL` on the monitor and init so the sandbox dies if
  bwrap or its parent dies
  ([bwrap(1)](https://github.com/containers/bubblewrap/blob/main/bwrap.xml),
  [bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c)). Without
  `--die-with-parent`, killing the outer bwrap does not by itself kill namespace init/remaining
  children; a caller must kill the namespace init PID, use a cgroup, or pass `--die-with-parent`.
  Bubblewrap's monitor exits when the initial command exits, while PID 1 waits for remaining
  children; `--die-with-parent` also causes PID 1 to be killed when bwrap exits, cleaning up
  background children
  ([bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c)). bwrap itself
  has no timeout option or cgroup resource-limit options (it has `--unshare-cgroup` for the cgroup
  namespace view only); timeouts must be enforced by the parent. Its exit status follows shell
  convention: normal exit code `n`, or `128+n` if the child dies by signal `n`, so
  signal-vs-exit-code `128+n` is not distinguished in the exit code; `--json-status-fd` reports
  `child-pid` and the same shell-encoded `exit-code`
  ([bwrap(1)](https://github.com/containers/bubblewrap/blob/main/bwrap.xml),
  [bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c)).
- **Output capture:** bwrap inherits stdio from the caller, so a Go parent can attach pipes for
  stdout/stderr; it does not implement log capture itself. Output files are captured either by
  writable bind mounts to host staging paths or by harvesting writes from an overlay upper layer if
  configured on the host; tmpfs-only upper/output paths disappear with the sandbox.
- **Performance and per-action cost:** setup is one `clone`/user+mount namespace creation, one tmpfs
  mount, `pivot_root`, and one mount per declared path (plus optional overlay mount), with no data
  copies for bind mounts. This is designed as a low-level per-invocation tool with a small monitor
  process; per-action creation is cheap relative to copying trees, but many declared paths mean many
  mount syscalls and mount-table entries and concurrency is bounded by namespace/mount limits
  ([bwrap(1)](https://github.com/containers/bubblewrap/blob/main/bwrap.xml),
  [bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c),
  [namespaces(7)](https://man7.org/linux/man-pages/man7/namespaces.7.html),
  [mount(2)](https://man7.org/linux/man-pages/man2/mount.2.html)). Overlay writes pay copy-up costs
  as described above.
- **Limitations called out by bubblewrap:** it is not itself a complete security policy; the caller
  chooses all arguments. `--new-session` or a `TIOCSTI` seccomp block is needed to avoid terminal
  injection; mounting host sockets/services into the sandbox can create escapes; and nested
  user-namespace creation can let the sandbox rearrange its own namespaces unless
  `--disable-userns`/seccomp/Landlock restricts it
  ([bubblewrap README](https://github.com/containers/bubblewrap/blob/main/README.md),
  [bwrap(1)](https://github.com/containers/bubblewrap/blob/main/bwrap.xml)).

## 10. Other sandbox tools

- **nsjail:** Linux process isolation using namespaces (UTS/mount/PID/IPC/NET/USER/CGROUP/TIME),
  chroot/`pivot_root`, read-only/rw bind mounts, tmpfs, resource limits/rlimits, cgroup v1/v2
  integration (memory, PID, CPU), seccomp-bpf via Kafel, network naming/pasta, and a default
  wall-clock `--time_limit` in one-shot mode. It requires user namespaces or root
  (`--disable_clone_newuser` requires root) and is an external binary with its own policy/config
  format ([nsjail README](https://github.com/google/nsjail/blob/master/README.md)).
- **runc/crun (OCI):** full OCI container runtimes with rootless cgroup support via systemd
  delegation; they manage bundles/rootfs/container lifecycle and need systemd user D-Bus for
  delegated cgroups. They can express namespace/mount/cgroup policy but are heavier than a
  single-purpose per-action launcher and typically expect an OCI bundle/rootfs rather than Monarch's
  content-addressed path mounts
  ([runc cgroup v2 docs](https://github.com/opencontainers/runc/blob/main/docs/cgroup-v2.md)).
- **gVisor (`runsc`):** implements a user-space application kernel and provides an OCI runtime; it
  is explicitly not a seccomp-bpf syscall filter or a wrapper over runc. It offers a stronger
  kernel-isolation boundary for untrusted workloads but has a heavier runtime architecture and is
  not a lightweight single-purpose filesystem/namespace plumbing layer
  ([gVisor README](https://github.com/google/gvisor/blob/master/README.md)).
- **Firejail:** a setuid-root sandbox program using namespaces, seccomp-bpf, and desktop-oriented
  profiles; the SUID design and profile complexity are called out in bubblewrap's comparison
  ([Firejail README](https://github.com/netblue30/firejail/blob/master/README.md),
  [bubblewrap README](https://github.com/containers/bubblewrap/blob/main/README.md)).

## 11. Evaluation matrix

Legend: yes/partial/no refer to what the mechanism itself provides; combinations are discussed
below. "Partial" means only under specific kernels/configuration or with caveats.

| Mechanism               | Rootless                                                    | Declared-path view + ro inputs/writable outputs                                                                     | Network denial                                                      | Process tree isolation/cleanup                                                       | Timeout/signals                                        | Output capture                                       | FS performance                                        | Per-action cost                                                         |
| ----------------------- | ----------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------- | ------------------------------------------------------------------------------------ | ------------------------------------------------------ | ---------------------------------------------------- | ----------------------------------------------------- | ----------------------------------------------------------------------- |
| User namespaces         | Yes if enabled and allowed by distro policy                 | No (enables other namespaces)                                                                                       | No (enables netns); gates API surface                               | No                                                                                   | No                                                     | No                                                   | N/A                                                   | Syscall-scale; subject to per-user limits                               |
| Mount namespaces        | Yes via userns                                              | Yes (bind ro/rw, tmpfs; root ro needs explicit remount)                                                             | No                                                                  | No                                                                                   | No                                                     | Output files only (bind/overlay)                     | No data copy for binds; many paths = many mounts      | Cheap; bounded by mount-max                                             |
| `pivot_root` / `chroot` | `pivot_root` yes via userns; chroot yes with CAP_SYS_CHROOT | Implements root isolation; paths must be mounted/present                                                            | No                                                                  | No                                                                                   | No                                                     | No                                                   | Metadata-only                                         | Cheap; must unmount old root; chroot alone unsafe                       |
| OverlayFS               | Yes via userns (5.11+) + `userxattr`                        | Partial: layers present files, lower not modified, but writes to lower paths copy up and outputs are not restricted | No                                                                  | No                                                                                   | No                                                     | Filesystem diff in upper; tmpfs upper not persistent | Copy-up on first write, default fsync, metadata merge | Cheap when few writes; copy-up cost proportional to written lower files |
| Landlock                | Yes (no userns needed)                                      | Partial: allowlist path rules when paths already exist; no path hiding or CAS mapping; ro/write rules work          | Partial: TCP (6.7+) and UDP (7.2+) port rules; no ICMP/raw or netns | No                                                                                   | No                                                     | No                                                   | Per-open LSM checks; no data copy                     | Cheap; rules scale with allowed paths; 16-layer limit                   |
| seccomp                 | Yes with `no_new_privs`                                     | No (no pathname policy; pointer args unreadable)                                                                    | Partial: argument filters; weaker than netns                        | No                                                                                   | No                                                     | No                                                   | Per-syscall BPF check                                 | Cheap precompiled filter; per-thread/TSYNC caveats                      |
| cgroups v2              | Only with delegation (systemd user manager or admin)        | No                                                                                                                  | No core controller                                                  | Yes for resource/descendant grouping; `cgroup.kill` tree kill                        | Tree kill only; no graceful signal protocol            | No (accounting only)                                 | No FS policy; migration has cost                      | Delegation + process migration cost; systemd scopes heavier             |
| PID namespace           | Yes via userns                                              | No                                                                                                                  | No                                                                  | Yes: hidden PIDs, init reaps, kernel kills all on init exit                          | Parent must send signals; SIGKILL to init always works | No                                                   | N/A                                                   | Cheap                                                                   |
| Network namespace       | Yes via userns                                              | No                                                                                                                  | Yes: isolated stack/devices, only loopback; abstract Unix isolated  | No                                                                                   | No                                                     | No                                                   | N/A                                                   | Cheap                                                                   |
| bubblewrap              | Yes via unprivileged userns only (no setuid mode)           | Yes via bind/tmpfs/overlay flags; root tmpfs writable unless remounted ro; env clear opt-in                         | Yes with `--unshare-net`                                            | Yes with `--unshare-pid` reaper; cleanup reliable with `--die-with-parent`/kill init | No timeout; `--die-with-parent`; signals encoded 128+n | Stdio inherited; files via mounts/overlay            | Bind/tmpfs fast; overlay copy-up                      | Small helper process(es); cheap setup, many paths = many mounts         |
| nsjail                  | Yes via userns or root                                      | Yes via chroot/binds/tmpfs                                                                                          | Yes via netns (or pasta)                                            | Yes via pidns/cgroups                                                                | Built-in wall `time_limit`                             | Inherited stdio                                      | Similar namespace/bind costs; cgroups optional        | External binary; similar setup cost                                     |

## 12. Combination patterns and trade-offs (not a decision)

### Pattern A: Namespace-first with bind mounts (bubblewrap or a custom helper)

`userns + mount ns + PID ns + network ns (+ IPC/UTS)`, tmpfs root, `pivot_root`, read-only bind
mounts for declared inputs/tools at their normal paths, read-write bind mounts to per-action output
staging directories, tmpfs for `/tmp` and `HOME`, read-only root after setup, cleared environment,
no_new_privs, dropped capabilities, optionally seccomp and Landlock, and host-side timeout/stdio
capture.

- Directly addresses the path isolation, read-only inputs, writable declared outputs, ephemeral
  scratch, network denial, and PID-tree cleanup requirements.
- Trade-off: depends on unprivileged user namespace creation (distro sysctl/AppArmor/host container
  policy) and on a launcher binary/helper. If the launcher is a Go daemon, setup belongs in a
  dedicated single-threaded helper/re-exec, not `unshare` in the multithreaded daemon.
- Output capture is stdio via inherited pipes plus output staging directories; timeout is enforced
  by the parent and cleanup should send SIGKILL to the namespace init or use `--die-with-parent`
  (bwrap has no timeout option). `cgroups` are needed only if resource limits or cgroup-based kill
  are required, and may be unavailable rootless without systemd delegation.
- `bwrap` implements most of this with an external dependency; a custom helper can implement the
  same namespace/mount/pivot/pid1 logic and add Landlock/status details but must reimplement the
  reaping, exit-status, and mount-order edge cases bubblewrap handles.

### Pattern B: Overlay workspace inside a namespace

Same isolation namespace as Pattern A, but the workspace path is an OverlayFS mount whose lower
layer is the declared input tree and whose upper/work directories are per-action (tmpfs or staging
on disk).

- Useful when a task expects to build in place and write arbitrary files across the source tree,
  then outputs are harvested from the upper layer (or copied out from a controlled upper).
- Trade-off: overlay does not make inputs read-only in the view seen by the task (writes copy up),
  does not enforce "only declared outputs writable", and cannot map arbitrary CAS blob paths without
  an already-shaped input tree. Strict contract enforcement needs additional read-only mounts or
  write-denial policy, plus post-run filtering/validation of upper writes. Copy-up and default fsync
  can be expensive for large modified inputs; `metacopy`/`fsync`/`volatile` tuning trade durability
  and compatibility. Landlock rules must target the merged hierarchy, not the lower layers.

### Pattern C: Host paths + Landlock (+ seccomp)

Run tasks directly on host paths with Landlock allowlisting declared read-only inputs/tools and
writable outputs, and seccomp blocking dangerous syscalls.

- Cheapest and needs no userns; useful as a fallback where unprivileged user namespaces are blocked
  or as defense-in-depth inside another sandbox.
- Trade-off: does not hide undeclared paths or metadata (`stat`/O_PATH gaps); requires inputs/tools
  to already exist at the normal paths (cannot synthesize the CAS workspace view); network control
  is only TCP/UDP port-level on newer kernels; no PID/process cleanup, timeout, resource limits, or
  output capture; features depend on Landlock ABI (many distro kernels lack UDP, TSYNC, capability,
  and namespace rules). It must be applied after mounts if mounted paths are used, and cannot be
  applied in a multithreaded Go process on pre-ABI-8 kernels without limiting to the calling
  thread/children.

### Pattern D: cgroups as an orthogonal resource/cleanup layer

If resource limits (`pids.max`, `memory.max`, `cpu.max`) or cgroup-wide `cgroup.kill` are required,
attach each action to a delegated cgroup subtree.

- Trade-off: not universally available rootless (requires systemd user session/D-Bus delegation or
  admin setup; default delegation usually only memory/pids), per-action systemd scopes add overhead,
  process migration has documented cost, and cgroups provide no filesystem/network isolation. If
  tasks share the launcher UID and can see cgroupfs, keep them from migrating out of their
  per-action cgroup by hiding cgroupfs or using managed scopes.

### Pattern E: seccomp as syscall hardening

Load a precompiled filter (via bwrap `--seccomp` or a custom helper) to block excess syscalls and
namespace/mount escapes.

- Trade-off: cannot express path-based filesystem policy and cannot replace namespaces/Landlock;
  must be architecture-aware, must not allow tracing escapes, and needs per-thread/TSYNC handling in
  Go. Best treated as additive hardening.

## 13. Key facts to weigh for Monarch

- The strict "see only declared paths at normal workspace paths, inputs read-only, only declared
  outputs writable" contract is most directly implemented by mount namespaces + `pivot_root` +
  read-only/writable bind mounts + tmpfs scratch, with a network namespace for network denial and a
  PID namespace for process-tree cleanup. Bubblewrap packages these primitives; a custom helper
  would provide more control but must handle reaping/mount edge cases itself.
- Unprivileged user namespaces are the gating dependency for that namespace-first approach; Debian
  sysctl, Ubuntu AppArmor userns restrictions, and container/CI policies can deny it. Plan for
  distro/host policy or fallback; rootless Landlock/seccomp do not provide path visibility, network
  namespace, or PID namespace isolation.
- OverlayFS is useful for mutable-tree tasks and per-action output diffs but is not a read-only or
  output-whitelist enforcement mechanism, adds copy-up/fsync cost on writes, and requires a shaped
  lower tree. It complements rather than replaces bind mounts for the strict contract.
- Landlock is an unprivileged, low-overhead allowlist with irreversible inheritance and some
  network/IPC scoping on recent kernels, but it does not hide filesystem metadata or create CAS path
  views; feature availability varies widely by kernel/ABI (LTS 6.18 is ABI 7; ABI 12 features are
  current 7.4 mainline).
- seccomp is a syscall filter, not a sandbox: useful to harden/block syscalls and name space
  escapes, but it cannot implement path-based access control and needs helper/thread care in Go.
- cgroups are the only mechanism here for tree-wide CPU/memory/PID limits and atomic `cgroup.kill`,
  but are not a security isolation mechanism and require delegated cgroup access rootless; PID
  namespaces already provide kernel-enforced process-tree cleanup. cgroup cost is mainly delegation
  and process migration, not filesystem throughput.
- Timeout, graceful signal handling, and stdout/stderr capture are not solved by any kernel
  primitive alone: the launcher owns pipes, timers, and cleanup; bubblewrap returns shell-encoded
  statuses and has no timeout, while PID 1 cannot be sent non-SIGKILL signals from an ancestor
  unless it handles them. `--die-with-parent` or explicit SIGKILL to namespace init/cgroup.kill is
  the reliable forced-cleanup path.
- `bwrap`'s tmpfs root is writable by default; remount it read-only after setting up submounts (or
  enforce with policy) if undeclared writes must fail rather than land in an ephemeral root.
  `--clearenv` is opt-in, and no cgroup/resource/timeout management is built in.

## Primary sources

- Kernel documentation:
  [Landlock: unprivileged access control](https://docs.kernel.org/userspace-api/landlock.html),
  [Landlock: system-wide management](https://docs.kernel.org/admin-guide/LSM/landlock.html),
  [seccomp BPF](https://docs.kernel.org/userspace-api/seccomp_filter.html),
  [Overlay Filesystem](https://docs.kernel.org/filesystems/overlayfs.html),
  [Control Group v2](https://docs.kernel.org/admin-guide/cgroup-v2.html),
  [Linux kernel threat model](https://docs.kernel.org/process/threat-model.html),
  [init/Kconfig](https://github.com/torvalds/linux/blob/master/init/Kconfig),
  [fs/overlayfs/Kconfig](https://github.com/torvalds/linux/blob/master/fs/overlayfs/Kconfig),
  [security/landlock/fs.c](https://github.com/torvalds/linux/blob/master/security/landlock/fs.c).
- Linux man-pages 6.20:
  [user_namespaces(7)](https://man7.org/linux/man-pages/man7/user_namespaces.7.html),
  [namespaces(7)](https://man7.org/linux/man-pages/man7/namespaces.7.html),
  [mount_namespaces(7)](https://man7.org/linux/man-pages/man7/mount_namespaces.7.html),
  [pid_namespaces(7)](https://man7.org/linux/man-pages/man7/pid_namespaces.7.html),
  [network_namespaces(7)](https://man7.org/linux/man-pages/man7/network_namespaces.7.html),
  [unshare(2)](https://man7.org/linux/man-pages/man2/unshare.2.html),
  [mount(2)](https://man7.org/linux/man-pages/man2/mount.2.html),
  [pivot_root(2)](https://man7.org/linux/man-pages/man2/pivot_root.2.html),
  [chroot(2)](https://man7.org/linux/man-pages/man2/chroot.2.html),
  [seccomp(2)](https://man7.org/linux/man-pages/man2/seccomp.2.html),
  [landlock(7)](https://man7.org/linux/man-pages/man7/landlock.7.html),
  [cgroups(7)](https://man7.org/linux/man-pages/man7/cgroups.7.html),
  [tmpfs(5)](https://man7.org/linux/man-pages/man5/tmpfs.5.html).
- bubblewrap: [README](https://github.com/containers/bubblewrap/blob/main/README.md),
  [bwrap(1) source](https://github.com/containers/bubblewrap/blob/main/bwrap.xml),
  [bubblewrap.c](https://github.com/containers/bubblewrap/blob/main/bubblewrap.c).
- Distro/user-namespace policy:
  [AppArmor unprivileged user namespace restriction wiki](https://gitlab.com/apparmor/apparmor/-/wikis/unprivileged_userns_restriction),
  [Ubuntu AppArmor security documentation](https://documentation.ubuntu.com/security/security-features/privilege-restriction/apparmor/).
- cgroup delegation/systemd/runc:
  [systemd CGROUP_DELEGATION](https://github.com/systemd/systemd/blob/main/docs/CGROUP_DELEGATION.md),
  [systemd.resource-control(5)](https://www.freedesktop.org/software/systemd/man/latest/systemd.resource-control.html),
  [runc cgroup v2 docs](https://github.com/opencontainers/runc/blob/main/docs/cgroup-v2.md).
- Other tools: [nsjail README](https://github.com/google/nsjail/blob/master/README.md),
  [gVisor README](https://github.com/google/gvisor/blob/master/README.md),
  [Firejail README](https://github.com/netblue30/firejail/blob/master/README.md).
