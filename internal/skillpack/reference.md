# JEKYO: writing and operating jekyo.yaml apps

JEKYO deploys apps described by a single `jekyo.yaml` to a k3s cluster.
This reference is complete: keys not listed here do not exist. Do not
invent keys; unknown keys are hard errors.

## File shape

```yaml
app: myapp              # required; lowercase alphanumeric/dashes; namespace becomes jekyo-<name>
description: One-liner  # optional metadata (catalogs, dashboards)
icon: https://.../logo.svg   # optional metadata

services:               # required, at least one
  <name>:
    # exactly one of:
    image: registry/repo:tag
    build:
      context: .              # build context dir (relative to jekyo.yaml)
      dockerfile: Dockerfile  # path, OR:
      inline: |               # literal Dockerfile contents
        FROM alpine
      args:                   # build args
        KEY: value
      ssh: true               # forward the SSH agent (--mount=type=ssh), for
                              # private git dependencies during build
      secrets:                # build-time credentials via BuildKit, NEVER
        npmrc: ./.npmrc       # build args (args land in image history).
        netrc:                # a bare value is a local path, like files:;
          from: ${NETRC}      # from: is interpolated content. Consume it in
                              # the Dockerfile with
                              # RUN --mount=type=secret,id=netrc ...

    command: ["binary"]       # container entrypoint override
    args: ["--flag"]          # container args
    env:
      KEY: value
      SECRET: ${VAR}          # interpolated from environment / --env-file; unset = error
      LITERAL: costs $$5      # $$ escapes a literal $
    port: 8080                # main port (sugar for one-element ports:)
    ports: [8080, 9090]       # several ports
    http:                     # publish on a domain via ingress
      domain: api.example.com # required inside http (or domains:); ${VAR}
                              # interpolates here, so one manifest serves
                              # several servers (quote it inside a [] list)
      domains: [example.com, api.example.com]
                              # several hosts, one service; exclusive with
                              # domain:. Every other http field applies to
                              # each host, and each host gets its own cert
      path: /                 # default /
      tls: true               # default true; automatic certificate
      force-https: true       # answer cleartext with a 301 to https instead
                              # of serving it; needs tls. Off by default: the
                              # redirect covers the whole host, including the
                              # HTTP-01 path used to issue the certificate
      redirect: example.com   # domain-level redirect answered by the ingress;
                              # a redirect service defines NOTHING else (no
                              # image/build/port), it runs no container
      websocket: true         # opt the route into WebSocket upgrades (Contour
                              # 403s them otherwise); true = route path, or a
                              # list of paths e.g. ["/ws", "/viewer"]
      timeout: 5m             # ingress response timeout (default 15s, then
                              # 504); duration or infinity, every host
    expose:                   # raw TCP/UDP on the node
      - port: 5432
        node: 30432           # NodePort 30000-32767, OR:
        host: 1080            # any conventional host port (not 80/443/6443)
        protocol: tcp         # tcp|udp
    resources:
      cpu: 500m               # guaranteed (requests)
      memory: 512Mi
      cpu-max: "1"            # hard caps (limits); unset = uncapped
      memory-max: 1Gi
    replicas: 2               # default 1; >1 with volumes needs every one
                              # of them to set per-replica: true
    stateful: true            # force StatefulSet; implied by volumes:
    health:
      path: /healthz          # HTTP probe, OR:
      command: ["mysqladmin", "ping"]   # exec probe (mutually exclusive with path)
      port: 8080              # default: main port
      grace: 300              # startup budget seconds before liveness applies (default 60)
      timeout: 5              # seconds one probe may take (default 1). Raise it
                              # for an app that answers slowly under load:
                              # three slow answers in a row restart it
    secrets:                  # like env, but delivered via a Kubernetes Secret
      ADMIN_PW: ${ADMIN_PW}   # (secretKeyRef, redacted in jekyo render)
    files:                    # operator-supplied files, no image rebuild
      /etc/app/conf.yaml: ./conf.yaml   # local file -> ConfigMap
      /etc/app/key.pem:
        from: ${TLS_KEY}      # interpolated content -> Secret, mode 0600
    init:                     # run-to-completion before the service starts
      migrate:
        command: ["app", "migrate"]     # inherits env/secrets/volumes; image: overrides
        caps: [NET_ADMIN]               # per-container caps/security override the
        security: {run-as: 0}           # service's: privileged setup exits, the workload stays unprivileged
    sidecars:                 # extra containers in the same pod
      exporter:
        image: prom/exporter  # or build: (same block services accept)
        port: 9100
        volumes: {data: /data}          # same claim, same pod
        caps: [NET_RAW]                 # sidecars carry their own caps/security too
    stop-grace: 120           # terminationGracePeriodSeconds
    shm: 1Gi                  # size /dev/shm (browser workloads)
    caps: [NET_ADMIN]         # extra Linux capabilities
    security:
      run-as: 1000
      read-only-root: true
      no-new-privileges: true
      apparmor: unconfined    # runtime-default | unconfined |
                              # localhost/<profile>. An escape hatch for a
                              # broken host profile; jekyo already fixes the
                              # containerd default at install, so reach for
                              # this only when a specific image needs it
    network:
      host: true              # host networking (excludes egress policy)
      egress: restricted      # or internal; enforced NetworkPolicy presets
      allow: [10.0.5.0/24]    # CIDR exceptions
    placement:
      selector: {kubernetes.io/hostname: node1}
      tolerate: [{key: dedicated, value: gpu, effect: NoSchedule}]
    metrics:
      path: /metrics          # prometheus scrape annotations
      port: 9100
    gpu: 1                    # request N GPUs as nvidia.com/gpu, so the
                              # scheduler accounts for them and two services
                              # never land on one card. Needs the device
                              # plugin (installed when a GPU is detected);
                              # without it the pod stays Pending.
                              # {count: 1, devices: "0,2"} pins cards instead
                              # and bypasses scheduling entirely: nothing
                              # accounts for pinned cards
    schedule: "0 3 * * *"     # makes this a CronJob; excludes http/replicas/
                              # expose. volumes: ARE allowed (a cursor or
                              # scratch space): the job mounts a standalone
                              # claim and runs never overlap
    volumes:
      data: /var/lib/data     # volume name -> mount path, OR share one volume:
      shared:
        path: /var/lib/app
        subpath: app          # several services share one volume via subpaths

volumes:                # required for every volume mounted above
  data:
    size: 10Gi          # required
    class: local-path   # optional storage class
    access: rwo         # or rwx (ReadWriteMany; storage class must support it)
    per-replica: true   # give each replica its own claim; required for
                        # replicas > 1 on a service with volumes. Each
                        # replica also gets its own backup and repository
    backup:             # optional scheduled backups (restic to S3)
      schedule: "0 3 * * *"   # cron; jekyo init also accepts 15m/hourly/daily
      keep: 7                 # snapshots retained

inputs:                 # TEMPLATES ONLY; resolved and stripped by jekyo init
  DOMAIN:
    kind: domain        # domain | secret | string | size
    prompt: Your domain
```

## Semantics to rely on

- Services reach each other by service name (`db:5432`) within the app.
- `volumes:` on a service implies a StatefulSet; data survives `jekyo down`
  (only `jekyo down --volumes` deletes it).
- `${VAR}` interpolates in `env:`, `secrets:`, `files:`, `build.secrets:`
  and the `http:` hosts (`domain`, `domains`, `redirect`). It does NOT
  interpolate in `app:`, so one manifest serves several servers (one
  `--context` each), not two environments on one server: both would want
  the same `jekyo-<app>` namespace. An unset variable is always an error.
- A GPU is scheduled, not shared: `gpu: N` requests `nvidia.com/gpu`. Pin
  cards with `devices:` only to deliberately share one, and know that
  nothing then accounts for them.
- A volume mounted by several services (via subpath) becomes one shared
  claim with one size.
- `http:` gives the service a TLS URL automatically on clusters installed
  with a domain.
- Built images are tagged by content hash: `jekyo up` skips unchanged builds.
- Backups need a one-time cluster target: `jekyo backup config --endpoint
  ... --bucket ... --access-key ... --secret-key ...` for S3-compatible
  storage, or `jekyo backup config --local` to store repositories on the
  server at /var/lib/jekyo/backups (mount a dedicated disk there). Then
  `jekyo backup now|ls|restore <app>/<volume>`. Restore stops the app,
  replaces the volume, and restarts it.
- A per-replica volume has one claim, one backup CronJob and one restic
  repository per replica, so `jekyo backup now|ls|restore` needs the
  ordinal: `<app>/<volume>/<replica>`. It is refused without one rather
  than resolved to replica 0.
- A volume with `backup:` on a server without a backup target still
  deploys: its backup CronJob is created suspended and `jekyo up` warns.
  `jekyo backup config` then hands the target to every deployed app and
  resumes the suspended backups; no second `jekyo up` is needed.
- `jekyo status <app>` shows each backup's last SUCCESS and marks it
  `OVERDUE` after two missed runs, and prints a `PROBLEM:` line for every
  pod that cannot start. Read both before calling an app healthy.
- `jekyo server install` never changes the k3s version of a running
  server; only `jekyo server upgrade` does.
- A domain already served by another app on the server (or by the server
  itself, e.g. `registry.<domain>`) is refused before anything is applied;
  the error names the owner.
- `http:` requests slower than 15s get a 504 from the ingress unless the
  service sets `http.timeout`.
- External private registry images need `jekyo registry login <host>` once
  per server; pull secrets are wired automatically. The login is stored
  on the server too, so other machines pick it up on their next `jekyo up`.
- On a second machine, `jekyo context add <user@host>` builds a complete
  context (kubeconfig, registry, VPN admin password, registry logins) from
  the server itself; no export/import needed.

## Migrating from docker-compose

Convert a compose file to jekyo.yaml with these rules:

| compose | jekyo.yaml |
| --- | --- |
| `services.<n>.image` | `services.<n>.image` unchanged |
| `build:` | `build:` (context/dockerfile/args map directly) |
| `environment:` (list or map) | `env:` map; quote all values |
| `ports: ["8080:80"]` | `port: 80` (container port); public access via `http:` instead |
| `volumes: [data:/var/lib/x]` | service `volumes:` + top-level `volumes:` with a size |
| `volumes: [./file.conf:/etc/x]` | `files: {/etc/x/file.conf: ./file.conf}` |
| `depends_on`, `restart`, `container_name`, `networks`, `labels` | drop them; Kubernetes handles these |
| `healthcheck.test: [CMD, x]` | `health.command: [x]` |
| `healthcheck.test: [CMD-SHELL, x]` | `health.command: [sh, -c, x]` |
| exposed web service | add `http: {domain: ...}` to it |
| one service on several hosts (`server_name a b;`, caddy `a, b {}`) | `http: {domains: [a, b]}`; no proxy service needed |
| www/apex redirect rules (nginx/caddy blocks) | a service with only `http: {domain, redirect}` (or `domains:` for several) |
| secrets in env | move values to `.env`, reference as `${VAR}` |

Compact multiple data volumes into one volume with subpaths and one size.
Always run `jekyo render` on the result before `jekyo up`.

Migrating data into a fresh volume: deploy the app, then stream the old
files into the running pod:

```
tar -C /old/data -cf - . | jekyo kubectl -- exec -i -n jekyo-<app> <pod> -- tar -xf - -C /data
jekyo restart <app>/<service>
```

For large or database-backed apps, prefer the application's own dump and
restore tools (pg_dump, mysqldump, redis SAVE) over raw file copies.

## CLI you should use

Every command takes `--context <name>` to target another server without
changing the default (`context use` switches it for every shell on the
machine; prefer `--context`).

```
jekyo render [-f file]         # ALWAYS check generated Kubernetes YAML before deploying
jekyo up [-f file] [--env-file .env]
jekyo ls | ps [app] | status <app>       # -o json on list commands
jekyo logs <app>[/<service>[/<container>]] [-f] [-t] [--since 1h] [--tail N]   # a sidecar name also works as the second segment (app/sidecar); multi-container pods stream all, prefixed
jekyo exec <app>/<service>[/<container>] -- <cmd>
jekyo attach <app>/<service>[/<container>]   # stream the main process output; Ctrl+C detaches
jekyo top [app] --json         # snapshot: per-pod cpu/mem/network/restarts, node cpu/mem/disk, volume usage; ALWAYS pass --json (network counters are cumulative; diff two snapshots for rates)
jekyo ui                       # interactive TUI for humans; agents must NOT run this (use the --json commands)
jekyo restart <app>[/<service>]   # also deletes pods that are not Ready, which a
                               # rolling update will not replace on its own
jekyo history <app> | rollback <app> [rev]
jekyo down [app] [--volumes]

jekyo templates [query] | templates inspect <name> [-o json]   # catalog; query fuzzy-searches name+description
jekyo init <name> [--defaults] [--set NAME=value] [--backup daily]
jekyo backup config|now|ls|restore   # <app>/<volume>[/<replica>]
jekyo volume copy <app>/<volume> --from <ctx> --to <ctx>
                               # move a stateful app between servers: deploy
                               # on the destination, stop both sides, copy
jekyo alerts check [-o json]   # what is wrong on this server right now: overdue
                               # backups, pods that cannot run, expiring
                               # certificates; exits 1 when there is anything
jekyo alerts enable --webhook <url> | status | test | disable
                               # a checker ON the server posts problems every
                               # 5 min (also full disks, cluster down)
jekyo registry login <host>
jekyo images | build [-f file]
jekyo images prune [--dry-run] # delete registry images nothing runs or can
                               # roll back to; asks first. Not during a deploy
jekyo vpn peers | add-peer | rm-peer | config
jekyo server preflight <user@host> [--storage /storage] [--fix]
                               # read-only without --fix; --fix applies the
                               # remediations the report marks fixable and
                               # re-checks, with NO k3s convergence, so it is
                               # the safe way to fix a server running workloads
jekyo server install <user@host> --ip <ip> [--storage /storage] [--domain d --acme-email e]
                 [--fix] [--pids-limit N] [--no-gpu] [--no-vpn] [--remove-docker]
                               # idempotent; re-run with the SAME flags to converge
                               # --ip must be an address the server actually
                               # has: preflight refuses anything else, since
                               # k3s binds it as --advertise-address
jekyo server upgrade           # k3s, one Kubernetes minor at a time; asks first,
                               # restores the old version if a step fails
jekyo server info | harden     # health; fail2ban + automatic security updates
jekyo context add <user@host> [--name n]   # adopt a server installed elsewhere
jekyo context ls | use | rename <old> <new> | show [--show-secrets]
jekyo context export | import
                               # show masks passwords; only pass --show-secrets when a password is needed
jekyo kubectl [-- args]        # escape hatch for inspection; honors --context
jekyo schema                   # JSON Schema for validation
jekyo update                   # self-update the CLI to the latest release
```

Validation is strict: run `jekyo render` after editing jekyo.yaml: parse
or validation errors point at the exact problem. Never hand-edit generated
Kubernetes resources; change jekyo.yaml and re-run `jekyo up`.

If JEKYO itself misbehaves (a bug, a missing capability, wrong docs),
report it at https://github.com/jekyo/jekyo/issues with the command,
the full output, and `jekyo version`. Pull requests are welcome; see
CONTRIBUTING.md in that repository. Template problems go to
https://github.com/jekyo/templates/issues instead.
