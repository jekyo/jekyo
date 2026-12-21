# Changelog

All notable changes to JEKYO are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/), and JEKYO follows
[Semantic Versioning](https://semver.org/): while pre-1.0, minor versions
may contain breaking changes and patches never do. From 1.0 on, breaking
changes only land in major versions.

## [0.28.0] - 2026-12-21

### Added

- `jekyo alerts`: `enable --webhook <url>` puts a checker on the server
  that reports overdue backups, pods that cannot run, certificates within
  14 days of expiry, disks over 80% full, and a cluster that does not
  answer. It runs every five minutes from a systemd timer, outside the
  cluster it watches. Slack, Discord and Mattermost webhooks work as they
  are. `jekyo alerts check` runs the cluster checks once from your machine
  and exits 1 when something is wrong.
- `jekyo server upgrade` moves k3s forward one Kubernetes minor at a time,
  up to v1.36.7. Every step copies the datastore first, and a step that
  fails restores the previous version and stops.
- `jekyo images prune` deletes registry images that no pod runs and no
  stored release refers to, then frees the disk space. `--dry-run` lists
  them.
- `health.timeout` sets how many seconds a health probe may take. Without
  it the Kubernetes default of 1 second still applies.

### Changed

- New servers get k3s v1.36.7; v1.31 no longer receives security fixes.
- `jekyo server install` keeps the k3s version of a server that already
  runs one, instead of reinstalling its own default. `--k3s-version` may
  move it one minor forward, never back.
- `jekyo status` reports a backup's last success instead of its last run,
  marks overdue ones, and names pods that cannot start with the reason.
- `jekyo backup config` hands the target to deployed apps immediately and
  resumes backups that were suspended for lack of one.

### Fixed

- A scheduled backup that could not start stayed active forever and
  blocked every later run. Runs now end after 12 hours. Existing apps get
  the limit on their next `jekyo up`.
- `jekyo top` and `jekyo ui` flagged healthy weekly backups as overdue
  after two days: any schedule they did not recognise counted as daily.

## [0.27.1] - 2026-11-08

### Fixed

- `jekyo restart` now deletes the pods that are not Ready, instead of only
  bumping the pod template's `jekyo.io/restarted-at` annotation. That
  annotation is enough for a Deployment, but a StatefulSet RollingUpdate
  refuses to replace a pod unless the existing ones are Running and Ready,
  so a crash-looping pod blocked its own restart forever: the command
  printed `Restarted.` and nothing happened. Pods that are already Ready
  are still left to the controller, so a healthy multi-replica StatefulSet
  keeps rolling one pod at a time. Deleting the pod is also what clears a
  `CrashLoopBackOff` delay, which caps at five minutes and otherwise
  outlasts the restart you just asked for. (issue #40)
- `jekyo server preflight` accepts `--fix`, which its own findings have
  been advertising ("fixable with --fix") since those checks were added.
  Until now only `server install --fix` could apply them, and install also
  re-runs the k3s installer — a control-plane restart nobody wants in
  exchange for a one-line node remediation. Preflight's `--fix` applies the
  fixable remediations and re-checks, and does nothing else. (issue #41)

## [0.27.0] - 2026-11-02

### Added

- `build.ssh` and `build.secrets` pass credentials to an image build
  through BuildKit (`--mount=type=ssh`, `--mount=type=secret,id=<key>`),
  so a service whose dependencies live in a private repository can be
  built at all. Previously `build:` took only `context`, `dockerfile`,
  `inline` and `args`, and `args` is the documented wrong place for a
  secret: build args are recorded in image history. Secret values follow
  the `files:` shape — a local path, or `from: ${VAR}` for interpolated
  content — and contribute only their **ids** to the content hash, so
  rotating a credential does not re-tag and redeploy an identical image.
  (issue #34)

- `${VAR}` now interpolates in `http.domain`, `http.domains[]` and
  `http.redirect`, resolved before validation so the DNS check sees the
  real name. The domain is a per-environment value by nature, and until
  now the only field of its kind that could not be supplied from the
  environment; the error also blamed the domain ("is not a valid domain")
  rather than naming the unset variable. One manifest can now serve
  several servers, one `--context` each. It does not give two environments
  on one server: `app:` does not interpolate, so both would claim the same
  `jekyo-<app>` namespace. (issue #38)

- `volumes:` is allowed together with `schedule:`. A CronJob creates a Job,
  which creates a Pod, which can mount a PVC like any other — so an
  incremental batch job can keep a cursor or checkpoint across runs, or
  use scratch space larger than the container filesystem, instead of
  becoming a long-running service with an internal scheduler. The job
  mounts a standalone claim, since a CronJob has no claim template, and
  `concurrencyPolicy: Forbid` (already the default) keeps two runs off one
  RWO volume. `http`, `replicas` and `expose` remain excluded: a CronJob
  has no stable network identity. (issue #35)

- `volumes.<name>.per-replica` gives every replica its own claim, which is
  what lets a service with local state run more than one replica.
  `replicas: > 1` with `volumes:` was rejected outright, capping anything
  with an embedded datastore, a local cache or a shard at one replica. The
  claim template was already per-replica; what was missing was the
  accounting around it, so each replica now also gets its own backup
  CronJob and its own restic repository (`.../<app>/<volume>/r<N>`). A
  single job would have backed up replica 0 and left the rest silently
  unprotected. `jekyo backup now|ls|restore` therefore takes
  `<app>/<volume>/<replica>` for these volumes, and refuses an ambiguous
  target rather than resolving it to replica 0. Volumes without
  `per-replica` keep their existing job name and repository path
  untouched. (issue #36)

- `security.apparmor` selects a container's AppArmor profile
  (`runtime-default`, `unconfined`, or `localhost/<profile>`), mapping 1:1
  onto `securityContext.appArmorProfile`. Left unset, nothing is emitted,
  so a node with a corrected default keeps it. (issue #33)

- `jekyo volume copy <app>/<volume>[/<replica>] --from <ctx> --to <ctx>`
  copies a volume's contents between servers, for moving a stateful app.
  `jekyo backup restore` only works when both clusters share a backup
  target, and a fresh server often has none, which left hand-made helper
  pods or `sudo tar` over SSH. The copy resolves each side's claim through
  the API, refuses to run while any pod still mounts either volume, moves
  data node to node as a tar stream preserving owners and modes, and
  compares a SHA-256 over every file on both sides afterwards. It is not
  resumable; an interrupted copy has to be rerun. (issue #26)

- `jekyo context rename <old> <new>` renames a context in place, keeping
  its kubeconfig, registry logins and VPN details, and following the
  current-context setting. `jekyo server install` names a context after
  the server's IP, and that name was permanent: the only way to change it
  was `context rm` plus `context add`, a destructive operation for a
  cosmetic result that also needed working SSH. Entirely local — nothing
  on the server records the context name. (issue #39)

### Changed

- **Breaking for GPU services.** `gpu: N` now requests `nvidia.com/gpu: N`
  so the Kubernetes scheduler accounts for cards, and jekyo installs the
  NVIDIA device plugin on any server where it detects a GPU. Before this,
  `gpu:` set `NVIDIA_VISIBLE_DEVICES=all` and requested no resource at
  all: every service saw every card, all of them defaulted to device 0,
  and the scheduler saw no contention — so two services each declaring
  `gpu: 1` on a two-GPU node both ran on one card while the other sat
  idle, surfacing as a CUDA out-of-memory failure with no cause visible
  from the manifest. `count` was entirely inert; `gpu: 2` rendered
  identically to `gpu: 1`.

  `gpu: {devices: "0,2"}` still pins cards by hand and now deliberately
  bypasses scheduling: it sets `NVIDIA_VISIBLE_DEVICES` and requests
  nothing, which is the way to share one card between services on
  purpose. Nothing accounts for pinned cards.

  On a cluster without the device plugin a GPU service stays Pending with
  only the scheduler's "Insufficient nvidia.com/gpu" to go on, so
  `jekyo up` warns when no node advertises the resource and names the
  remedy: re-run `jekyo server install` with the same flags. (issue #37)

### Fixed

- `jekyo server install` now repairs containerd's AppArmor profile on
  hosts running AppArmor 4 or newer (Ubuntu 26.04), where no process in
  any container could signal another — not even its own child. containerd
  generates its default profile with signal and ptrace rules bound to the
  bare profile name, but a container's label is the stacked
  `cri-containerd.apparmor.d//&unconfined`, which those peer patterns do
  not match. Single-process images were unaffected; anything that signals
  its own processes was not, including the `postgres` template, which
  could not start on a default install: `gosu` spun without ever exec'ing
  Postgres, `initdb` could not stop its temporary server
  (`pg_ctl: could not send stop signal ... Permission denied`), and
  recovery then failed forever on
  `FATAL: could not signal for checkpoint`. Graceful shutdown in Node,
  Python and others broke the same way.

  jekyo now installs containerd's own profile with the peer patterns
  widened to match the stacked label, and nothing else changed, so signal
  mediation is the only difference. It is applied on every install rather
  than behind `--fix`, since it is a correctness fix and not a policy
  choice; `jekyo server preflight` reports the condition on an existing
  server and `install --fix` repairs it without a full converge.
  (issue #33)

## [0.26.1] - 2026-10-29

### Fixed

- `jekyo server install` now refuses an `--ip` the server does not have
  instead of warning and continuing. The address is passed to k3s as
  `--advertise-address`, which the apiserver has to bind; with a wrong one
  the in-cluster `kubernetes` endpoint points nowhere, so Contour's
  `certgen` Job never writes its secret, `deploy/contour` never becomes
  Available, and the install died minutes later at `waiting for contour`
  with nothing naming the real cause — leaving a server that
  `jekyo server uninstall` cannot clean up, because no context was saved.
  The check already existed as a warning; it is now blocking, so nothing is
  written to the server. A NAT or elastic address is refused too: it cannot
  work today, since `--node-external-ip` receives the same value.

- Re-running `jekyo server install` now recovers a cluster whose Contour
  never came up, instead of failing at `waiting for contour` again. The
  `contour-certgen` Job writes the `contourcert` secret that
  `deploy/contour` mounts, and it has `backoffLimit: 1`, so two failures
  leave it Failed for good — which is what happens when the node IP was
  wrong and its pods could not reach the API. A converge could not repair
  that: the manifests are rewritten with identical content, so k3s skips
  reapplying them, and reapplying would not restart a finished Job anyway.
  Converge now clears a certgen Job that has not succeeded when the secret
  is missing, and applies the manifest so it runs again.

## [0.26.0] - 2026-10-27

### Added

- `http.force-https` answers plain-HTTP requests with a 301 to the https
  URL instead of serving them in the clear. An app with `tls: true` was
  still reachable over port 80, so a login or a signing session could
  travel unencrypted and frameworks that gate the `Secure` cookie flag on
  the app enforcing SSL set their session cookie without it. Compiles to
  Contour's `ingress.kubernetes.io/force-ssl-redirect`.

  Off by default, and not implied by `tls:`. The annotation maps to
  Envoy's `require_tls`, which is scoped to the whole virtual host rather
  than a single route, so it also covers the HTTP-01 challenge path served
  over port 80 while a certificate is issued. Renewals follow the redirect,
  but a first issuance has no certificate for that name yet, so enabling it
  by default would risk the initial order. Rejected with `tls: false` and
  on a redirect service, where it has no effect (#31).

  Re-run `jekyo skill install` to refresh installed agent packs.

## [0.25.3] - 2026-10-26

### Fixed

- `jekyo context add` on a new machine now yields a working VPN: every
  `jekyo vpn` command used to fail with "vpn login failed (status 401)"
  because wg-easy only keeps a hash of the admin password. The server
  now stores the VPN admin password and `jekyo registry login`
  credentials in the `kube-system/jekyo-credentials` Secret, and
  `context add` reads them. Servers installed earlier get the Secret the
  first time the installing machine runs any `jekyo vpn` command,
  `jekyo up` or `jekyo registry login` with this version.
- `jekyo registry login` credentials reach other machines: `jekyo up`
  merges the server's logins into the local context, so images from
  private registries keep their pull secret no matter who deploys.
- `jekyo server install` no longer rotates the registry and VPN
  passwords when re-run from a machine without the context (it reuses
  the server's), and keeps the context's registry logins on re-install.

## [0.25.2] - 2026-10-19

### Changed

- The agent skill pack (`jekyo skill show`, `jekyo skill install`) covers
  the CLI as it is now: `--context` on every command (preferred over
  `context use`), `server preflight` and `server install` with `--fix`
  and `--pids-limit`, `jekyo kubectl`, `context show --show-secrets`,
  and the 0.25 deploy behavior (suspended backups without a target,
  refused cross-app domains, `http.timeout`). Re-run `jekyo skill
  install` after updating to refresh installed packs.

## [0.25.1] - 2026-10-19

### Changed

- `jekyo context show` masks the registry, VPN and registry-login
  passwords (`"********"`); `--show-secrets` prints them. Agents run
  `context show` first, so the passwords used to land in transcripts
  and scrollback unasked. `context export` still carries the real
  values (#29).

## [0.25.0] - 2026-10-18

### Added

- `http.timeout` sets the ingress response timeout (`30s`, `5m`,
  `infinity`). Contour answers requests slower than 15s with a 504 even
  when the service completes them; the timeout applies to every host
  under `domains:` (#25).
- Deploying a domain another app on the server already serves, or one
  the server routes itself such as `registry.<domain>`, is refused before
  anything is applied, naming the owner (#24).
- `jekyo server install --pids-limit N` caps processes per pod through
  the kubelet's `pod-max-pids`. Kubernetes has no per-container limit,
  so the ceiling is cluster-wide (#4).

### Fixed

- `jekyo --context <name> kubectl ...` runs against that context; the
  flag used to be handed to kubectl, which has no such context (#27).
- `jekyo up` exits 0 when a volume has `backup:` but the server has no
  backup target yet. The backup CronJob is created suspended, the
  deploy warns, and `jekyo status` shows why (#28).

## [0.24.1] - 2026-10-17

### Added

- Preflight catches what broke real installs: a `file:` apt source whose
  directory is gone (apt-get update fails, so the GPU toolkit install
  does; `--fix` disables the source), Ubuntu 26.04's `wg-quick` AppArmor
  profile, which also confines the VPN container and crash-loops it
  (`--fix` disables only that profile), an `--ip` that is on no
  interface, and a storage volume far smaller than its volume group
  (reported with the `lvextend -r` command, never applied by `--fix`).
  Ubuntu 26.04 is now tested.

### Fixed

- `jekyo ui` shows every GPU. It kept only the first line of
  `nvidia-smi`, so an 8-GPU server showed one.
- A login user without passwordless sudo gets an error naming the user
  and host with the sudoers fix, instead of `true: sudo: interactive
  authentication is required`.

## [0.24.0] - 2026-10-14

### Added

- `http.domains` lets one service answer on several hosts, so an API
  subdomain or alias no longer needs a proxy service in front of it.
  `path`, `tls`, `auth`, `websocket` and `redirect` apply to every host.
  Each host gets its own certificate, so a host whose DNS isn't pointed
  yet doesn't block the others; the first host keeps `<service>-tls`,
  so switching from `domain:` to `domains:` doesn't re-issue it (#23).

### Fixed

- `http.domain` must be a valid lowercase DNS name. A value like
  `"a.com,b.com"` used to render an invalid Ingress host; it now fails
  validation, as do wildcards (which can't get an HTTP-01 certificate)
  and a domain claimed by two services in the same file (#23).
- `jekyo ui` shows logs for services with a sidecar. The logs API
  rejects a request that names no container on a multi-container pod,
  and the UI dropped that error, so the pane stayed on "waiting for
  logs...". It now streams every container (prefixed), a sidecar row
  streams just that container and stays selected across refreshes, and
  stream errors appear in the pane.

## [0.23.0] - 2026-08-12

### Added

- `http.websocket` opts a route into WebSocket upgrades. Contour rejects
  them with a 403 by default; `websocket: true` annotates the route path,
  and a list of paths scopes it to specific routes. The setting survives
  redeploys, unlike annotating the Ingress by hand (#22).

## [0.22.2] - 2026-08-08

### Changed

- `logs`, `exec` and `attach` help text documents the full target
  grammar: three-segment `app/service/container` targets and the
  `app/sidecar` shorthand.

## [0.22.1] - 2026-08-08

### Fixed

- `jekyo logs app/name`, `exec app/name` and `attach app/name` resolve a
  sidecar by name when no service matches, so the two-segment target
  works the way ps output suggests it should. Ambiguous names list the
  full app/service/container paths, and unknown names list every service
  and sidecar the app has (#21).

## [0.22.0] - 2026-08-07

### Added

- `caps:` and `security:` per init container and per sidecar, overriding
  the service-level values. The Kubernetes pattern this unlocks: do the
  privileged setup (NET_ADMIN as root) in an init container that exits,
  and run the workload unprivileged and non-root. This also sidesteps
  the execve capability drop that makes service-level caps unusable for
  shelled-out commands under a non-root run-as (#20).

## [0.21.0] - 2026-08-07

### Added

- Sidecars accept `build:` exactly like services do; images are tagged
  `<app>/<service>-<sidecar>` through the same content-hash pipeline,
  so `jekyo up` deploys what is in the repo again (#18).
- Sidecars are first-class in the CLI: `app/service/container` targets
  work in `logs`, `exec` and `attach`; multi-container `logs` streams
  every container with a prefix instead of erroring; `jekyo ps` lists
  sidecars indented under their parent; `jekyo top --json` breaks pods
  down per container; the ui tree shows sidecar rows with their own
  cpu, memory and restarts (#19).

## [0.20.1] - 2026-08-07

### Added

- The `jekyo ui` sidebar shows a restart count per service, dim at
  zero, amber when restarting, red past five.

## [0.20.0] - 2026-08-07

Seventeen issues from the tracker, sixteen closed. Thank you for the
best-written bug reports this project has received.

### Added

- `secrets:` on a service delivers env values via a Kubernetes Secret
  and secretKeyRef instead of inline literals, and `jekyo render`
  redacts them (#1).
- `files:` mounts operator-supplied files: a local path becomes a
  ConfigMap entry, interpolated content becomes a Secret mounted 0600,
  both via subPath so directories are not shadowed (#8).
- `init:` run-to-completion containers before the service starts,
  inheriting env, secrets and volumes (#13).
- `sidecars:` extra containers in the service's pod, sharing volumes
  and localhost (#9).
- `network.egress: restricted|internal` renders enforced NetworkPolicy
  presets with CIDR exceptions via `allow:`; SSRF in an app no longer
  reaches the cluster or metadata (#5).
- `network.host: true` and `caps: [NET_ADMIN]` for networking
  workloads (#2).
- `security:` run-as, read-only-root, no-new-privileges, with the
  runtime default seccomp profile (#6).
- `placement:` node selectors and tolerations (#11).
- `expose.host:` publishes raw TCP/UDP on any conventional host port,
  not just the NodePort range (#10).
- `stop-grace:` sets terminationGracePeriodSeconds (#7).
- `shm:` sizes /dev/shm so browser workloads work by default (#3).
- `metrics:` renders Prometheus scrape annotations (#12).
- `volumes.<name>.access: rwx` for ReadWriteMany claims (#14).
- `health.grace:` a startup budget in seconds (default 60).

### Fixed

- Probes are wired correctly: a startupProbe owns the boot budget, the
  readiness probe sheds traffic without killing the pod, and liveness
  restarts only the truly wedged (#16).
- `jekyo render` fails when `build.dockerfile` does not exist instead
  of deferring the error to deploy (#17).
- `jekyo schema` agrees with the validator: `health.command` and the
  `{path, subpath}` volume mount form are accepted (#15).

### Not yet

- Per-service PID limits (#4) have no Kubernetes API; a cluster-wide
  kubelet default is the honest option and is under consideration.

## [0.19.0] - 2026-08-07

### Added

- `jekyo context add <user@host>`: adopt a server that already runs
  JEKYO from any machine. Everything a context needs (IP, domain,
  storage path, registry credentials, kubeconfig) is discovered from
  the server itself; no export blob required. The VPN admin password is
  the one thing that cannot be recovered.
- `jekyo update` refreshes the globally installed agent skill after
  updating, so agents never operate on stale docs.
- The skill tells agents where to file JEKYO bugs and pull requests.

### Fixed

- Completed backup job pods no longer deflate the ready count in
  `jekyo ls`; backup CronJobs keep one successful and two failed jobs
  of history instead of piling up.

## [0.18.1] - 2026-08-01

### Fixed

- Completed job pods (backups, scheduled tasks) no longer appear as
  nameless red services in `jekyo ui` or count against the health
  verdict; failed backups still surface via the freshness line and
  events.

## [0.18.0] - 2026-08-01

### Added

- Local backup target: `jekyo backup config --local` stores restic
  repositories on the server at /var/lib/jekyo/backups, no S3 account
  needed. Mount a dedicated disk there for real durability; snapshots,
  ls, and restore work identically.
- Rolling back from `jekyo ui` opens a revision picker: every recorded
  revision with its age, not just the previous one. Enter confirms.

## [0.17.0] - 2026-08-01

### Added

- `jekyo templates <query>` fuzzy-searches the catalog by name and
  description, ranked, for humans and agents alike.

## [0.16.2] - 2026-08-01

### Fixed

- The per-service metrics strip in `jekyo ui` no longer disappears on
  terminals around 36 rows; the height gate was off by the header's
  growth.

## [0.16.1] - 2026-08-01

### Fixed

- `jekyo down` on an app without volumes removes it completely instead
  of leaving a ghost entry in `jekyo ls`; the closing message now says
  whether volumes were actually kept.

## [0.16.0] - 2026-08-01

### Added

- `jekyo update` verifies downloads against the release's sha256
  checksums before installing.

### Changed

- Dead code removed and internals tidied; the security policy documents
  the registry credential's brief visibility in server process
  arguments during image delivery.

## [0.15.3] - 2026-08-01

### Added

- Below 90x24 the ui shows a friendly "terminal too small" screen with
  the current and required size, btop-style, instead of a cramped
  layout.

## [0.15.2] - 2026-08-01

### Fixed

- `jekyo ui` crashed on terminals narrower than ~130 columns (negative
  meter widths). All gauges and graphs now clamp safely, and the brand
  box steps aside on narrow terminals instead of squeezing the data.

## [0.15.1] - 2026-08-01

### Fixed

- The brand box is typographic now: the motto and version, centered,
  instead of an ASCII wordmark.

## [0.15.0] - 2026-08-01

### Added

- `jekyo update`: self-update to the latest release in place, atomic
  replace of the running binary (suggests sudo when the install
  location needs it).
- A JEKYO brand box opens the `jekyo ui` header: wordmark, version, an
  update-available alert pointing at `jekyo update`, and the motto.

### Fixed

- The context name no longer repeats in the cpu box border when the
  node is named after the context.

## [0.14.0] - 2026-08-01

### Added

- `jekyo server harden`: installs and configures fail2ban (sshd jail,
  1h bans) and unattended security updates on the server. One command,
  idempotent.
- Backup freshness: the `jekyo ui` server box reports whether every
  volume with a `backup:` schedule has a recent successful snapshot,
  red when overdue; `jekyo top --json` gains a `backups` array with
  per-volume age and overdue flags.
- Update awareness: the ui shows when a newer JEKYO release exists.

### Changed

- The security signals moved into their own bordered box under the
  server box.

## [0.13.0] - 2026-08-01

### Added

- Server security signals in the `jekyo ui` server box: pending system
  updates with the security count highlighted, a red reboot-required
  alert after kernel updates, and failed SSH login attempts from the
  auth log. All read over SSH, nothing installed on the server.

## [0.12.0] - 2026-08-01

### Added

- `http.redirect`: a service with only `http: {domain, redirect}` is a
  pure routing rule. The ingress answers with a permanent redirect and
  the domain keeps automatic TLS; no container runs. www-to-apex
  redirects no longer need an inline Caddy image.
- The `jekyo ui` header gains a server box: apps, pods with a health
  verdict, services, hosted domains, cluster domain, Kubernetes and
  JEKYO versions. Vitals (temperature, load, API latency, certificate
  runway) moved to the footer's right side.
- `jekyo top --json` gains `services` and `domains` counts.

### Changed

- Meters render as slim half-height bars; filled gauges no longer merge
  into blocks across adjacent lines.

## [0.11.1] - 2026-08-01

### Fixed

- Breathing room between every box in `jekyo ui`: header columns, the
  metrics strip, and the sidebar no longer share flush borders.

## [0.11.0] - 2026-08-01

### Added

- Platform vitals in the `jekyo ui` header: Kubernetes API latency and
  days until the nearest TLS certificate expires (red under 14 days)
  next to the cpu summary, disk read/write rates in the disks box
  border, and a swap row in the mem box when swap exists.
- `jekyo top --json` gains `apiLatencyMs` and `nearestCertExpiryDays`,
  so agents can watch cluster health and certificate runway.

## [0.10.1] - 2026-08-01

### Fixed

- The net box no longer stretches: a gpu box (live nvidia stats, or
  "no GPU available") shares its column, and the header bottom edge
  stays flush.
- Memory rows where high is healthy (Available, Cached, Free) use a
  calm meter instead of alarm colors; only Used keeps thresholds.

## [0.10.0] - 2026-08-01

### Changed

- `jekyo ui` layout: service metrics are always visible now. A btop
  strip (cpu, mem, traffic with braille history and now/peak) sits
  above the logs pane for whatever is selected; `m` toggles it, `s`
  swaps logs for status. The metrics tab is gone because it no longer
  needs to exist.
- Contrast pass: labels brightened, selection is amber on dark like
  the JEKYO palette, values in near-white.

## [0.9.0] - 2026-08-01

### Changed

- The `jekyo ui` header now mirrors btop faithfully: fused superscript
  box titles, braille density graphs, a mem box built from
  /proc/meminfo (Total, Used, Available, Cached, Free with meters),
  disks in two-line-per-filesystem layout, and net with rates plus
  lifetime totals.

## [0.8.0] - 2026-08-01

### Added

- Full btop-style server header in `jekyo ui`: every CPU core with its
  own gauge in an adaptive grid, package temperature, load average,
  memory with absolutes, each real filesystem with its own usage bar,
  and network rates. Read over SSH from /proc, no agent on the server.

### Changed

- Tab labels are clean again; the footer legend carries every hotkey.

## [0.7.0] - 2026-08-01

### Added

- `jekyo ui` shows the server's load average and uptime, read over SSH
  per context (skipped gracefully when SSH is unavailable).

### Changed

- Calmer header, btop-style: identity (context, node, pods, uptime)
  lives in the box border, the wordmark moved to the splash only, and
  the two content rows group cpu/mem/load and disk/net.
- Hotkey hints are no longer duplicated: tab keys live on the tabs,
  the footer keeps movement and actions.

## [0.6.3] - 2026-08-01

### Fixed

- Sidebar columns are labeled (SERVICE, CPU, MEM) so the numbers read
  at a glance.

## [0.6.2] - 2026-08-01

### Added

- `jekyo ui` opens with the JEKYO logomark splash while the first
  snapshot loads.

### Fixed

- The selected service in the sidebar is unmissable now: a pointer and
  a full-width highlight band instead of a subtle recolor.
- Inactive tabs show their jump key (logs l, metrics m, status s).

## [0.6.1] - 2026-08-01

### Fixed

- `jekyo ui` icons render in every terminal font. The default set is
  now plain Unicode; Nerd Font glyphs (which showed as ? without a
  patched font) moved behind `--nerd` / `JEKYO_NERD=1`.

## [0.6.0] - 2026-08-01

### Added

- `jekyo ui` visual overhaul: the JEKYO wordmark and a boxed server
  strip in the header, Nerd Font icons throughout (pass `--ascii` or
  set `JEKYO_ASCII=1` on terminals without a patched font), a proper
  tab bar, keycap-style footer, full-width row selection, and clearer
  confirm and status banners.

## [0.5.0] - 2026-08-01

### Added

- Traffic and disk everywhere: `jekyo ui` grew btop-style server gauges
  (CPU, memory, disk) with history sparklines, live network rates for
  the whole server, per-service download/upload sparklines in the
  metrics tab, and volume usage bars in the status tab.
- `jekyo top --json` now includes network counters per pod and node,
  node disk usage, and per-volume usage, all from the kubelet stats
  API. Diff two snapshots for rates.

### Changed

- `jekyo top` and `jekyo ui` merged into one dashboard: `top` in a
  terminal opens the UI; piped or with `--json` it prints the snapshot.
- `jekyo --help` is organized into groups (Apps, Observe, Operate,
  Servers & access, Agents & tooling) so the everyday commands stand
  out and plumbing sinks to the bottom.

## [0.4.0] - 2026-08-01

### Added

- `jekyo ui`: an interactive terminal UI in the spirit of lazydocker and
  btop combined. Left pane navigates apps and services with live status
  and resource use; right pane tabs between streaming logs, CPU and
  memory history graphs, and status with recent events; node capacity
  gauges in the header. One key acts: `r` restart (with confirm),
  `b` rollback, `e` exec, `a` attach, `q` quit.

## [0.3.0] - 2026-08-01

### Added

- `jekyo top`: a live btop-style resource dashboard. Per-pod CPU, memory,
  restarts, and status with usage bars against limits, plus node capacity
  gauges. `jekyo top --json` prints one machine-readable snapshot for
  agents and scripts.
- `jekyo attach`: stream a service's main process output live;
  Ctrl+C detaches without stopping anything. `-i` forwards stdin.
- `jekyo logs -t/--timestamps` prefixes each line with its RFC3339
  timestamp.

## [0.2.2] - 2026-08-01

### Changed

- JEKYO's home is jekyo.com: the one-line installer is
  `curl -fsSL https://jekyo.com/install | sh`, and all documentation
  links point there.

## [0.2.1] - 2026-08-01

Fixes found while validating JEKYO on real hardware with a public domain,
migrating a production docker-compose server.

### Fixed

- Pods in app namespaces can now pull images pushed to the private
  registry. containerd matches registry credentials against the endpoint
  host after the mirror rewrite, so auth is keyed by both
  `registry.jekyo.local` and the in-cluster address.
- `jekyo server install` restarts k3s when a converge changes the
  registry configuration; containerd only reads it at startup.
- Automatic TLS certificates are actually issued now. kcert ran with two
  wrong defaults: it looked for itself in the `kcert` namespace (RBAC
  denied) and created ACME challenge ingresses with class `nginx`, which
  Envoy ignores. First real Let's Encrypt issuance verified end to end.

## [0.2.0] - 2026-08-01

### Added

- Volume backups: `backup:` per volume compiles to scheduled restic
  snapshots on any S3-compatible storage; `jekyo backup config`, `now`,
  `ls`, and `restore` (restore stops the app, replaces the volume,
  restarts).
- Template inputs: templates declare domains, secrets, and sizes;
  `jekyo init` prompts for them, `--set`/`--defaults` resolve them
  non-interactively, `jekyo templates inspect -o json` exposes them to
  agents. Secrets land in `.env`, never in jekyo.yaml.
- Template catalog: 300 validated templates at github.com/jekyo/templates,
  browsable on the website and via `jekyo templates`.
- Backup-aware `jekyo init`: offers a schedule (15m, hourly, daily,
  weekly, or cron) for every volume a template ships; `--backup` for
  automation.
- Scheduled jobs: `schedule:` on a service compiles to a CronJob.
- Shared volumes: several services mount one volume via `subpath`.
- Exec health probes: `health.command` alongside HTTP probes.
- External registries: `jekyo registry login` wires pull secrets
  automatically.
- `jekyo context export`/`import` for CI and second machines.
- One-line installer script (`curl -fsSL https://jekyo.com/install | sh`).
- `--internal-domain` install flag for a custom cluster DNS suffix.
- Agent skill v2: complete DSL and CLI surface plus a docker-compose
  migration guide; `jekyo skill install --global` works in every session.

### Changed

- App namespaces are now `jekyo-<app>` (grouped and recognizable in
  kubectl). Apps deployed before 0.2.0 keep working; they adopt the new
  namespace on their next `jekyo up`.
- Command output goes to stdout, so pipes and scripts see it.

### Fixed

- Backup secret provisioning on an app's first deploy.
- `jekyo render` works on apps with `build:` services.

## [0.1.0] - 2026-08-01

Initial release.

- `jekyo server install`: idempotent preflight-gated installer turning an
  Ubuntu server into a k3s cluster with Envoy ingress (Contour), automatic
  TLS (kcert), a private registry, a WireGuard VPN (wg-easy), and NVIDIA
  GPU support.
- The jekyo.yaml DSL compiled to Kubernetes with server-side apply,
  pruning, and release records.
- Content-hashed builds delivered over SSH, targeting the server's
  architecture.
- Day-2 commands: ls, ps, logs, exec, status, restart, history, rollback,
  down.
- AI agent integration: skill packs for Claude Code, Codex, and Cursor.
