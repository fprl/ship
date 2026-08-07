# Ship specification

Status: canonical target contract for v0. Product code does not exist yet.

`docs/ARCHITECTURE.html` explains why this shape exists. `proofs/README.md`
and its evidence establish that the Linux mechanisms work. This file says what
the product must do. When prose elsewhere conflicts with this file, this file
wins or is deliberately amended first.

The words MUST, MUST NOT, SHOULD and MAY are normative.

## 1. Product boundary

Ship deploys applications to one powerful Linux box for a small group of
humans and their delegated agents. The design does not prevent a future
multi-box coordinator, but v0 makes every decision locally on one box.

The repository contract is one Dockerfile plus `app.toml`. Ship builds one OCI
image, retains immutable Versions of that image and resolved configuration,
selects one Version through an immutable Deployment, and binds independently
lived Resources into fresh containers.

Ship owns safe activation. It does not make application migrations reversible,
queue consumers idempotent, schemas compatible or Resource writes transactional
with a deploy.

The product adds no resident control daemon. Existing system software retains
its own responsibilities:

| Concern | Authority |
|---|---|
| Durable product intent | strict files under `/var/lib/ship` |
| Container execution and status | rootful Podman |
| Active HTTP routing and TLS | Caddy |
| Logs | journald |
| Long operation lifetime and boot ordering | systemd |
| Mutual exclusion | `flock(2)` |
| Remote entry and transport | OpenSSH |

## 2. The four nouns

### App

An App is durable identity and policy. It owns Version and Deployment history
and exactly one mutable `current` reference. An App is created explicitly; an
upload or typo MUST NOT create one as a side effect.

### Version

A Version is an immutable, box-replayable execution recipe. It captures one OCI
image digest, the fully resolved App manifest, plain variables, a secret
snapshot, binding names, creator and source provenance. Creating a Version does
not change production.

A retained Version remains startable from the box while its image, secret
snapshot, Resource grants and referenced dependencies remain retained. Missing
dependencies cause a named refusal; Ship MUST NOT substitute newer secrets,
Resources, tags, ports or configuration.

### Deployment

A Deployment is an immutable decision selecting one Version for production. It
records its parent Deployment, actor, sponsor, time and reason. It has no mutable
lifecycle. Rollback creates another Deployment; it never rewrites history.

### Resource

A Resource is an independently lived durable capability. Volume and SQLite are
v0 kinds. A deploy, rollback, Version deletion or candidate cleanup MUST NOT
snapshot, rewind or delete Resource bytes.

An unselected Version is alternative code for the same App, not a separate
environment. It normally reaches the same Resources. Isolated staging is a
separate App with separate or deliberately forked Resources.

## 3. Names, IDs and time

- User names for Apps, Resources, Members, Credentials, processes and Routes
  MUST be lowercase slugs matching `[a-z][a-z0-9-]{0,62}`.
- Environment, binding and secret names MUST match
  `[A-Z_][A-Z0-9_]*`.
- App IDs are `a_<slug>`; Resource IDs are `r_<slug>`; Member IDs are
  `m_<slug>`; Credential IDs are `c_<slug>`.
- Version IDs are monotonically allocated per App as `v_<integer>` while the
  App lock is held. Deployment IDs follow the same rule as `d_<integer>`.
  Deleted IDs are never reused.
- Operation IDs are collision-resistant `op_<lowercase-base32>` values and are
  safe as filenames and systemd unit suffixes.
- Durable timestamps are UTC RFC 3339 with fractional seconds.
- Hostnames are stored as lower-case ASCII without a trailing dot. The box
  refuses invalid or non-normalizable hostnames.

## 4. Human-authored configuration

Humans author TOML. The box authors strict JSON records. JSON5 is not used.

### 4.1 `app.toml`

```toml
app = "shop"
box = "box.example.com"
webhook = "https://hooks.example.com/app-events"

[version_urls]
access = "protected" # protected (default) | public | off

[processes]
web = { limits = { memory = "512m", cpu = 0.5 }, healthcheck = { http = "/up" } }
api = { command = "bun api.ts", port = 3001, healthcheck = { http = "/healthz" } }
worker = { command = "bun worker.ts", healthcheck = { command = "bun worker-health.ts" } }

[routes.web]
process = "web"
hosts = ["shop.example.com", "www.shop.example.com"]
paths = ["/"]

[routes.api]
process = "api"
hosts = ["api.example.com"]
paths = ["/"]

[bindings]
DB = "shop-db"
FILES = "shop-files"

[vars]
LOG_LEVEL = "info"
STRIPE_KEY = "@secret"
```

The parser MUST reject unknown fields, duplicate semantic names, invalid types
and conflicting environment names. It MUST report every independently
detectable manifest error in one validation pass.

`app` names an already-created App. `box` names the explicitly registered and
host-pinned target. There is no ambient current box. `webhook` receives App
events and is separate from the box webhook.

#### Processes

Absent `[processes]` declares one process named `web` using the image's default
command.

Each process accepts:

- `command`: absent, a shell-form string, or an exec-form string array. Absent
  preserves the image ENTRYPOINT/CMD. A declared string replaces the image
  command with `/bin/sh -c <string>`; a declared array replaces it with that
  exact argv. Shell form therefore requires `/bin/sh` in the image.
- `port`: an integer from 1 through 65535. If absent, the image's single
  `EXPOSE` value is used. Zero exposed ports or more than one is a refusal that
  names both valid fixes: declare `port`, or expose exactly one port.
- `limits.memory`: a positive OCI memory value.
- `limits.cpu`: a positive CPU count.
- `preview`: boolean. When absent, a process targeted by at least one Route is
  `true`; a non-routed process is `false`.
- `healthcheck.http`: an absolute path beginning with `/`.
- `healthcheck.command`: shell-form string or exec-form array.

The two healthcheck forms are mutually exclusive. HTTP readiness calls the
observed loopback port and accepts status 200–399. Command readiness executes in
the container and accepts exit zero. With no healthcheck, readiness means the
container remains running for a bounded stability interval. Every readiness
attempt has a fixed overall deadline; it never waits forever. Timing constants
are internal v0 policy, not extra App manifest options.

Box-side App ceilings and box defaults are applied before container creation.
The repository may narrow a ceiling but MUST NOT widen it.

#### Routes

A Route is a named set of host and path-prefix matchers targeting one process.
The target process MUST exist and have a resolved port. Hosts declared by the
repository remain inert until the box has granted them to the App. Subdomains of
the configured box domain are auto-granted because the box owns that namespace.

Absent `[routes]` creates one production Route for `web` at
`https://<app>.<box-domain>/`. This default requires the `web` process to exist.

Paths begin with `/` and mean prefixes. The compiler orders longer prefixes
before shorter prefixes, then uses Route name as a stable tie-breaker. The
manifest is rejected if two Routes for the same host and prefix would be
indistinguishable.

#### Variables, secrets and bindings

Plain `[vars]` values are captured in the Version. The exact string `"@secret"`
is reserved and requires a same-named App secret at Version creation. Secret
values never enter the manifest or `version.json`.

`[bindings]` maps an environment name to an existing Resource name. Variable
and binding names share one environment namespace and may not collide.

#### Version URLs

`version_urls.access` is App-wide and defaults to `protected`. `public` is an
explicit disclosure; `off` creates no Version routes. Box policy may narrow the
repository request but never widen it.

Version URLs use one label below the box domain:

```text
v-<version>--<route>--<app>.<box-domain>
```

Each eligible Route receives its own URL. A Route whose process is excluded
from the running preview set is unavailable and MUST NOT fall through to the
production Deployment.

Version URLs remain disabled in v0 until the wildcard DNS-01 integration gate
recorded by P3 passes or the operator supplies a wildcard certificate. Custom
production domains and default App production hosts continue with ordinary
per-name automatic HTTPS.

### 4.2 `/etc/ship/box.toml`

```toml
storage_root = "/var/lib/ship"
webhook = "https://hooks.example.com/box-events"

[default_limits]
memory = "512m"
cpu = 1

[retention]
versions = 10
parents_for = "24h"

[edge]
admin_socket = "/run/caddy/admin.sock"

[backup]
destination = "r2-main"
```

`box.toml` contains policy and defaults only. It MUST NOT contain current
Version, health, container, port, PID, secret or other observed state.

`box config set` and `unset` may atomically rewrite this file only if comments
can be preserved. Otherwise v0 exposes show and validate and requires manual
editing; it MUST NOT silently discard human text.

## 5. Durable state

The default layout is:

```text
/etc/ship/
  box.toml
  authorized_keys

/var/lib/ship/
  apps/a_shop/
    app.json
    current
    access
    secrets/STRIPE_KEY
    versions/v_92/
      version.json
      image
      secrets/STRIPE_KEY
    deployments/d_40.json
  domains/shop.example.com.json
  resources/r_shop_db/
    resource.json
    data/database.sqlite
  members/m_franco.json
  credentials/c_agent_7.json
  operations/op_.../
    request.json
    result.json
  source/
    repos/a_shop.git/
    builds/
  locks/
```

`source/repos/<app-id>.git` is one bare repository per App, created with
`core.fsync` per §19's P9 rule. It is transport state: only Ship's forced
command reaches it, its upload refs belong to retention, and deleting an App
deletes its repository.

Root-owned state directories are mode `0700`; secret/value files and records are
mode `0600`. Files that must be traversed by a dedicated system account receive
only the minimum explicit group permission. App containers never receive
control directories or admin sockets.

### 5.1 Strict record rules

Every JSON record contains `schema: 1`, its typed ID, and only documented
fields. Readers reject unknown fields, malformed IDs, duplicate JSON keys,
trailing input and references to the wrong noun kind. Writers use deterministic
struct encoding; maps used in a digest are sorted first.

Immutable records and directories are written to a sibling temporary path,
fsynced recursively, renamed into place without replacement, and followed by a
parent-directory fsync. Existing immutable paths are never edited.

Mutable refs and product-managed configuration use write–fsync–rename–directory
fsync. A `current` file contains exactly one Deployment ID plus `\n`.

### 5.2 App record

`app.json` contains:

- schema, App ID and name;
- creation time, creator and sponsor;
- optional App-side limit ceilings and retention overrides;
- App webhook policy.

It does not contain domains, Resource grants, credentials, live processes or
current selection. Those relationships live with their grantor or authority.

### 5.3 Version directory and record

`version.json` contains:

- schema, Version ID and App ID;
- creation time, actor, sponsor and optional message;
- source commit SHA, the source request ID its upload ref is keyed by, and
  client provenance;
- immutable OCI digest, never an image tag;
- the resolved process, Route, variable and binding definitions;
- secret names and safe fingerprints, never values;
- a deterministic execution-spec digest used by container labels.

`image` is a one-line immutable projection of the same OCI digest. Secret values
are individual files under the Version's `secrets/` directory. The directory is
published as one immutable unit, so these projections cannot disagree after
creation.

### 5.4 Deployment record

`d_<n>.json` contains schema, Deployment ID, App ID, target Version ID, optional
parent Deployment ID, actor, sponsor, creation time, reason and trigger
operation ID. It records a decision, not whether every runtime projection is
currently healthy.

### 5.5 Grants and identities

- One `domains/<normalized-host>.json` grants that hostname to exactly one App
  and may describe primary/redirect behavior.
- `resource.json` owns Resource kind, policy and App grants. App records do not
  duplicate them.
- `member.json` owns human identity, role and registered public-key
  fingerprints.
- `credential.json` owns agent sponsor, public-key fingerprint, expiry, App
  scope, capabilities and revocation state.

Reverse views are computed by scanning these small record sets. There is no
control database in v0.

### 5.6 Operation records

A long command writes immutable `request.json` before launching its transient
unit. Before the unit exits it atomically writes one terminal `result.json`
containing operation ID, action, actor, start/end time, final stage, success or
structured failure, and the production Deployment observed at completion.

An active unit plus its journal is live operation authority. A terminal result
is durable completion authority. Reusing an active operation ID is refused.
Operation records are operational history, not a fifth product noun.

## 6. Runtime projection

### 6.1 Containers

One Version has one image digest. Every process is a separate container created
from that digest. Each therefore has its own PID 1, cgroup, logs, exit status,
limits and Podman restart lifecycle.

Managed containers carry identity labels only:

```text
ship.managed=true
ship.app=a_shop
ship.version=v_92
ship.process=web
ship.spec=<execution-spec-digest>
```

Labels MUST NOT contain secrets, manifest bodies, Resource credentials or the
mutable production selection. Container names derive deterministically from
App, Version and process IDs; correctness never depends on parsing a name.

Every container uses `--userns=auto`. Private App paths are mounted only into
that App. A granted host-backed Resource uses a receiver-specific idmapped mount
as proven by P2. Container IPs, PIDs and host ports are observed facts and are
never persisted in a Version or Deployment.

Starting a retained Version creates fresh containers from its record. A running
container may be reused only if all identity labels and the execution-spec
digest match exactly. Otherwise it is removed and recreated.

Long-running managed containers use Podman's `always` restart policy; one-shot
`version run` containers use none. The fixed boot barrier removes stale
executions before `podman-restart.service` may start `always` containers.
Ordinary process failure therefore restarts only that process container. A
failure in one process MUST NOT restart sibling processes. Explicit product
stop/remove operations must leave the execution stopped until Ship deliberately
creates or starts it again.

### 6.2 Ports

Each routed container publishes its guest port to a random
`127.0.0.1` host port. Ship reads the actual mapping from Podman immediately
before readiness and route compilation. It has no allocator and never persists
the mapping.

### 6.3 Readiness

Readiness gates participation in a transition; it is not continuous product
supervision. A failed readiness deadline returns a structured unhealthy result.
Candidate containers created before production selection are cleaned up on
failure. Current production containers are reported degraded rather than
silently replaced by a different Version.

## 7. Source transfer and Version creation

Ship deploys a commit. The client sends the committed source of `HEAD`; a
dirty working tree is refused with a message naming the offending paths.
The branch is not authority — it selects the commit and nothing else.

1. Verify a Git work tree whose `HEAD` is clean, non-shallow and SHA-1. Each
   refusal names its cause; none is silently degraded (a warning that
   deploys stale code is forbidden).
2. Push `HEAD` over pinned SSH to the App's bare repository as one immutable
   upload ref keyed by the request ID. This is standard `git send-pack` /
   `git receive-pack`: the pack streams, objects stay quarantined until
   validation passes, `receive.maxInputSize` bounds the input, and the
   §19 ref-policy validator admits exactly one new upload ref per push.
3. Request the build with a bodyless `version.create` naming App, commit and
   request ID. The box requires the request's upload ref to point at exactly
   that commit. Repeating the request is idempotent: one request ID yields
   one operation.
4. Check out the commit into an isolated box build directory.
5. Build rootfully with Podman/Buildah on the target box and resolve the
   immutable OCI digest. `.dockerignore` applies during that build exactly
   as it would locally; Ship never re-implements its semantics.
6. Resolve manifest defaults, ports, limits, grants, bindings and required
   secrets on the box.
7. Publish the immutable Version directory recording the commit SHA, then
   optionally start its preview process set.

A ref means *source uploaded*. `version.create` means *build requested*.
Durability begins when `version.create` is accepted and systemd owns the
unit. An upload ref with no operation is inert. Retention deletes the upload
ref named by each Version it prunes, then runs ordinary Git maintenance. A ref
that no Version has ever named survives deliberately so pruning cannot break
an in-flight push; reclaiming such true orphans is deferred to the `ship gc`
design in §19.

A first push carries the commit's full reachable history; repeat pushes send
only what changed (P9b measured 16,793,278 bytes for a first import and 775
bytes for a one-line follow-up).
Ship owns no snapshot, ignore or negotiation engine. Git LFS and implicit
submodule content are out of v0: the box refuses both at `version.create`,
against the bound commit and before any operation exists. The named fallback,
if standard push proves unworkable, is a `git archive HEAD` tar of the same
commit through the envelope body — still commit-only.

Version creation holds the App lock for ID allocation and publication, but the
expensive source upload and image build SHOULD occur outside that lock when the
result can be safely adopted under a final locked validation. An implementation
must not introduce duplicate IDs or publish a Version against stale App policy.

## 8. SSH gateway and request protocol

The client invokes the box over strict host-key-pinned SSH. Host-key mismatch is
a hard failure; only `box repin` after human verification changes a pin.

Product keys live in `/etc/ship/authorized_keys`. Every line uses:

```text
restrict,command="ship _gateway <identity-id>" <public-key>
```

The forced command is the only entry point, and it dispatches on
`SSH_ORIGINAL_COMMAND` against a closed allowlist: the gateway protocol
below, or `git-receive-pack '<app>'` for an App the identity is authorized
for, which execs `git receive-pack` on that App's bare repository path
chosen by the box. Everything else is denied, `git-upload-pack` included —
serving it would grant any credential read access to every deployed
commit. Authorization completes before a single pack byte is read (P6, P9).

sshd reads that file alongside the human's ordinary authorized-keys file and
permits root login by public key only. Ship atomically rewrites only its own
file. It never edits the human break-glass file. PTY, forwarding, agent socket,
user rc, subsystem and arbitrary shell requests from a product key remain
disabled as proven by P6.

The forced identity argument is authority. A client-supplied identity field is
informational and MUST NOT change authorization.

### 8.1 Envelope

The gateway protocol is versioned even though SSH is the transport. A request
is one UTF-8 strict-JSON object on the first line, followed by exactly
`body_bytes` raw bytes when declared. The header contains:

```json
{
  "protocol": 1,
  "request_id": "collision-resistant-client-id",
  "action": "version.create",
  "app": "shop",
  "args": {},
  "body_kind": "none",
  "body_bytes": 0,
  "body_sha256": "...",
  "client_version": "..."
}
```

Headers are size-bounded, unknown fields are rejected, body length and digest
are verified, and action-specific arguments are decoded into typed structures.
The gateway computes authorization, durable state, capacity and every final
effect on the box. A forged request cannot skip a lock, readiness check, grant
or selection rule.

A response begins with one strict-JSON line containing protocol, request ID,
success, structured result or structured error, and optional following-body
metadata. Human formatting happens in the client. Streaming commands may send
journal bytes after a successful response header.

Short read operations run synchronously. Long operations first persist their
request, then launch a stable `ship-op-<operation-id>.service` transient unit.
The gateway returns the operation ID only after systemd accepted the unit and
may then tail its journal. SSH loss does not kill or duplicate the unit;
reconnect uses `operation inspect` or `operation logs`.

Source no longer travels as a body: §7 pushes it. Any future body-bearing
action (Resource restore) authorizes the forced identity from the header
first, then streams the body to an operation-owned staging file while
hashing, verifies length and digest, fsyncs the file and its directory, and
only then persists the request and launches the unit. The gateway never
holds a whole body in memory, and a crash never leaves a persisted request
whose body is absent or unverified.

## 9. Locks

App-mutating operations take an exclusive lock on `locks/app-<app-id>`.
Different Apps remain concurrent. Resource-destructive operations additionally
take `locks/resource-<resource-id>`. Aggregate Caddy compilation and replacement
take the short global `locks/edge` lock.

Locks are kernel state, not records. Lock order is App, then Resource in sorted
Resource-ID order, then edge. Code MUST NOT acquire them in another order.
Expensive work should occur outside locks when a final locked validation can
prove that its inputs remain current.

## 10. Deployment procedure

Deploy is an imperative workflow with one durable commit point. It is not a
generic desired-state controller.

1. Take the App lock.
2. Load the target Version and verify its image, complete secret snapshot,
   bindings, current Resource grants, domain grants and box limits.
3. Start or exactly reuse the target's preview process set and wait for each
   readiness gate.
4. Write and fsync a new immutable Deployment record. Atomically replace the
   App's `current` ref with its ID. This pointer replacement is the commit point.
5. Stop the parent Version's production-only processes. Do not start their
   target equivalents early.
6. Under the edge lock, read every App's committed `current` ref, observe the
   required loopback ports, compile the complete HTTP projection, and replace
   Caddy's `/config/apps/http` in one request.
7. Start and gate the target's production-only processes.
8. Watch routed serving health for the bounded deployment window.
9. On success, enforce warm-parent and Version retention and remove proven
   orphan executions.

Before the pointer moves, any failure removes executions created by the attempt
and leaves production intent and routes unchanged.

After the pointer moves, the target is authoritative. Recovery either finishes
its projection or writes a new Deployment selecting the parent. It MUST NOT
move `current` backward without an immutable Deployment record and MUST NOT
guess which side won.

A persistent Caddy activation failure after selection leaves the previous
configuration active. When a valid parent exists, the workflow creates a
rollback Deployment to that parent and activates it. Without a valid parent it
reports a named serves-error state for boot/timer reconcile; it does not invent
another selection.

Non-routed production-only readiness failure reports selected-but-degraded. It
does not restart the parent's worker beside target routed code. Automatic
rollback is reserved for a routed serves-error, not every background-process
failure.

`ship deploy` without a Version argument is sugar for Version creation followed
by this exact procedure. It is not a separate state path.

## 11. Worker and preview safety

`version create` and `version start` run only processes whose resolved
`preview` value is true. A non-routed `preview = true` process may mutate shared
state beside production. Human output shows a prominent red warning and JSON
output carries the same structured warning. The reviewed manifest is the
authorization; Ship does not add an interactive prompt.

During normal deploy, old production-only processes stop before target
production-only processes start. A brief processing gap is the intended
trade-off; accidental concurrent consumers are forbidden.

Rollback restores traffic to the warm routed parent first, then recreates and
gates its production-only processes. Instant rollback means instant traffic
restoration, not instant worker resurrection. If a parent worker fails, the App
is routed to the parent and explicitly worker-degraded; Ship MUST NOT restore
the child worker and create split-Version production.

`version run <v> -- <command>` creates one foreground container with that
Version's bindings and secret snapshot, no Route and no restart policy. It
returns the command exit code and logs and always emits the concurrent-side-
effect warning. v0 has no release hook; migrations and seeds use this primitive.

## 12. Caddy projection and TLS

Ship owns the complete Caddy HTTP App projection, not the root Caddy
configuration or admin listener. Every route handler receives a stable `@id`
encoding App, Deployment, Version, Route and process identity.

The edge update is exactly one `POST /config/apps/http` request through the
root-only Unix admin socket. Caddy documents ACID behavior for one `/config/`
request. An invalid update must leave the prior projection serving. Full
`POST /load` is forbidden: P3 showed that replacing a config containing the
admin Unix listener can restart the listener and make the response ambiguous.

All current refs are read and compiled while holding the edge lock, preventing
two App deploys from overwriting one another. Container discovery or labels
never imply routing; only committed Deployments do.

Production custom domains use Caddy automatic HTTPS. A future enabled Version
URL feature uses one DNS-01 wildcard for the box domain, with a box-scope DNS
provider module and secret. The per-App Version URL credential is a separate
authorization concern.

Protected Version URLs use a per-App shared Basic Auth capability. The plaintext
credential is a root-owned App file; only its bcrypt hash enters Caddy config.
Rotation synchronously replaces the Caddy projection and succeeds only after
the old credential is refused. Revoking an agent does not revoke a password it
copied; rotating the App credential does.

## 13. Recovery, reboot and cleanup

One fixed boot barrier runs before Podman restart and Caddy serving are declared
available. A static systemd drop-in makes `podman-restart.service` require and
follow the barrier; Caddy has the same dependency. There are no generated
per-Version units and no Quadlet forest.

The barrier and periodic timer call the same `_reconcile` workflow:

1. read every App `current` ref;
2. verify its Deployment and Version records;
3. discover managed containers by exact labels;
4. remove stale or spec-mismatched executions;
5. create/start only processes required by committed production;
6. stop stale production-only processes;
7. observe current loopback ports;
8. compile and replace `/config/apps/http` under the edge lock;
9. report missing dependencies and degraded processes;
10. reap only objects proven unreferenced under retention policy — including
    upload refs whose Version is gone, after which ordinary git maintenance
    reclaims their objects.

Reconcile accepts no candidate, warm parent, watch phase or incomplete deploy.
It reads final committed intent and repairs projections. A missing `current`,
Deployment or Version fails closed; it never chooses the newest record.

P4 proved this barrier through eight hard power cuts. Box setup and retained
image/unit state must be durably flushed before they are trusted. Containers
remain disposable; a broken execution is removed and recreated from the
Version record.

## 14. Resources, bindings and secrets

### 14.1 Volume

A volume Resource owns `data/`. A granted binding mounts it idmapped at
`/resources/<BINDING>` and materializes the same path in the binding environment
variable.

### 14.2 SQLite

A SQLite Resource owns `data/database.sqlite`. Its binding mounts the Resource's
`data/` directory at `/resources/<BINDING>` and materializes
`<BINDING>=/resources/<BINDING>/database.sqlite`.

SQLite is distinct from a generic volume because Ship may provide integrity
checks, consistent backup/restore, fork and optional Litestream policy. Those
operations take the Resource lock and never join a Deployment transaction.
Backup produces a consistent snapshot via `VACUUM INTO` under the Resource
lock, integrity-verifies it, and atomically publishes it to the client-side
output path. Restore, fork and automated remote backup policy remain deferred
per §19.

### 14.3 Grants

Version creation requires the Resource to exist and captures its name and kind
into the Version record. Creation MAY check the current grant to refuse early
with a clear cause, but that check is advisory. Every execution start is
authorized against the current grant under the Resource locks held across
container create+start. A revocation between Version creation and start is not
an inconsistency. Revocation affects future executions; existing containers
are observed and reported until an explicit recreate or reconcile enforces the
revoked projection.

`resource remove` refuses while any App grant exists. `app remove` never removes
independently named Resources.

### 14.4 Secrets

Secret values enter through stdin and are stored in root-owned App files.
Version creation copies required values into the immutable Version snapshot.
Container creation injects those values as environment entries.

`secret remove KEY` prevents future Versions from capturing the value. It does
not erase retained snapshots or values already present in Podman container
records. Rotation likewise preserves old values for retained rollback. Root can
read Podman config and process environments; root is the stated security
boundary. Ship never prints secret values back to an operator.

## 15. Identity and authorization

A Member is a human root of trust. A Credential is a sponsored agent key with
its own identity, expiry, App scope and capabilities. Actor and sponsor are
stored separately in every durable action. Revocation prevents future actions
without erasing history.

Default capability classes are:

| Action | Agent rule |
|---|---|
| Inspect, logs, Version create/start/stop | allowed inside App scope |
| `version run` | allowed inside App scope with warning |
| Deploy and rollback | requires explicit production capability |
| Secret write, domain grant, Resource grant | requires the matching narrow capability |
| Resource deletion, final-owner removal, box trust | human-only in v0 |

The box authorizes the forced identity before reading an expensive body or
starting an effect. Expired/revoked credentials fail closed. The final active
owner cannot be removed. v0 has no teams, organizations or approval workflow.

## 16. Command contract

The executable is `ship`. `ship` with no subcommand aliases `ship deploy`.

### Build and activation

- `deploy [v]`: create then deploy when `v` is absent; otherwise deploy the
  retained Version.
- `rollback`: create a Deployment selecting the previous production Version.
  It deliberately accepts no Version argument.
- `restart`: recreate and gate production containers from the current Version;
  do not build or create another Version.

### Versions

- `version create`
- `version list`
- `version inspect <v>`
- `version start <v>`
- `version stop <v>`; refuse for the current production Version
- `version run <v> -- <command>`
- `version access [--rotate]`

### Apps

- `app create <name>`
- `app list`
- `app inspect <name>`
- `app limits <name>`
- `app remove <name>`; guarded, Resources survive

### Resources

- `resource create <volume|sqlite> <name>`
- `resource list`
- `resource inspect <name>`
- `resource backup <name> --output <file>`
- `resource grant <name> --app <app>` and `revoke`
- `resource fork <name> <new-name>` for SQLite
- `resource restore <name>`
- `resource remove <name>`

### Secrets and domains

- `secret set KEY` and `secret set --from .env`; values come from stdin
- `secret remove KEY`
- `secret list`; names, timestamps and safe fingerprints only
- `domain add <host> --app <app>`
- `domain remove <host>`; synchronously recompiles routes
- `domain list`

### Observation

- `ps`
- `logs [-f]`, optionally scoped by App, Version and process
- `deployment list`
- `operation inspect <op>`
- `operation logs [-f] <op>`
- `export --json`

### Box and identity

- `box setup <ssh-target>`
- `box add <target>`
- `box config [show|validate|set|unset]`
- `box domain set`
- `box webhook <url>`
- `box repin <box>`
- `box forget <box>`
- `box list`
- `member add|list|remove`
- `credential add|list|revoke`

Every inspect, list and procedural command has stable `--json` output. Human
output is a projection of the same typed result. Warnings and degraded states
exist in JSON as data, not only colored prose. Errors have a stable symbolic
code, a safe message and optional typed details. Secrets never enter command
arguments, logs, error details or output.

## 17. Box setup and uninstall boundary

`box setup` is an idempotent ordered installer, not runtime convergence. It
installs or verifies the box binary, Podman/Buildah, Git, Caddy, state
directories, the forced-command key file, one sshd fragment, the Caddy Unix
admin socket, the fixed boot/reconcile units and the Podman/Caddy ordering
drop-ins. It records and verifies the exact supported versions and filesystem
assumptions.

Setup MUST validate effective sshd configuration before reload and retain the
human break-glass key. It MUST durably flush installed units, image storage and
policy before declaring success.

Removing the Ship binary does not remove OCI images, containers, Resource bytes
or Caddy itself. Containers with restart policy may continue across ordinary
process failure, but without Ship the boot barrier, route recompilation,
reconcile, retention and managed operations no longer occur. The product must
state that boundary honestly rather than promising daemon-like survival it does
not own.

## 18. Implementation sequence and budgets

Build only one observable vertical slice at a time:

1. one App, one process, one Version, one Deployment, one Route;
2. retained Versions, rollback, reboot reconcile and cleanup;
3. multiple processes, per-process limits/readiness and worker cutover;
4. Resources and secrets;
5. Members and delegated Credentials.

The v0 production-code budget is 5–7k Go lines, excluding tests and generated or
vendored code. This is a stop signal, not an estimate. If the implementation
clearly exceeds it, identify which boundary leaked before adding another layer.

Prefer about eight cohesive packages—records, manifest, runtime, edge,
resources, identity, transport and workflows—but create a package only when
code exists for its owned capability. There is one implementation path per
effect: one container builder, Caddy compiler, atomic writer, authorization gate
and final-state reconcile workflow.

The deferred wildcard proof is not a blocker for the first production Route.
It is a hard gate before Version URLs are enabled.

## 19. Decisions

These rules are non-negotiable unless this section is deliberately amended with
the cause and replacement invariant.

### DO

- DO keep App, Version, Deployment and Resource as separate lifecycles.
- DO keep Versions immutable and replayable from box-side records.
- DO make one atomic App `current` ref the only production intent.
- DO use an ordered deploy workflow around that commit point.
- DO make one container per process from the same immutable image.
- DO default routed preview on and non-routed preview off.
- DO prefer a worker processing gap over accidental overlap.
- DO use direct rootful Podman calls, random loopback ports and observed state.
- DO replace Caddy `/config/apps/http` once under the global edge lock.
- DO use one fixed boot barrier and final-state reconcile workflow.
- DO use receiver-specific idmapped mounts for granted host Resources.
- DO use forced SSH commands, pinned hosts and sponsored agent credentials.
- DO keep human TOML and machine strict JSON separate.
- DO run every integration gate on the disposable Hetzner proof server;
  local `go test -race` covers pure logic only.
- DO keep every destructive command honest about which bytes and snapshots it
  affects.

### Decided by the first vertical slice (packet 1, 2026-08-04)

- Dependencies proven sufficient for the client/box executable:
  `github.com/alecthomas/kong`, `github.com/pelletier/go-toml/v2`,
  `golang.org/x/sys/unix`, the standard library, and external
  OpenSSH/Git/Podman/systemd-run as processes. Cobra/Viper, go-git, Go SSH
  implementations and service SDKs stay out.
- `box.toml` carries the box domain (`domain = "..."`); the default
  production Route host `<app>.<box-domain>` and the subdomain auto-grant
  hang off it. §4.2's example predates this field.
- On a local-only box the podman image ID (`sha256:<hex>`) is the immutable
  OCI digest a Version records; registry digests arrive only if a registry
  ever does.
- Caddy route identity is `@id = ship/<app>/<deployment>/<version>/<route>/<process>`.
- EVERY Ship unit that can create a container launches with
  `KillMode=process` — operation units, the boot barrier, ship-routes and
  the reconcile timer's service alike. A container's conmon supervisor
  lives in the launching unit's cgroup and default stop cleanup kills it,
  destroying serving ~90s after the unit exits (observed twice; second
  occurrence generalized the rule). Ship units are launchers, never
  container supervisors.
- Records and protocol share one canonical timestamp encoding (fixed
  9-digit fractional UTC); two encodings of one instant is a proven flake
  source.

### Decided by the rollback/reconcile slice (packet 2, 2026-08-04)

- Reconcile repairs projections and never reaps: no image removal and no
  Version pruning during repair, because reference sets are transiently
  incomplete mid-repair (observed deleting the current Version's image at
  boot). Deploy step 9, with current and parent live and just validated,
  is the only pruning site.
- Automatic OCI image removal leaves v0 entirely. Per-App reference proofs
  against box-wide image storage are a data-loss shape when Apps share
  digests; image bytes accumulate until a deliberate future GC design with
  a box-wide reference scan. Retention prunes executions and Version
  directories only.
- One image-reference form everywhere: `sha256:<64 hex>`, normalized at
  every podman touchpoint; untruncated listings when comparing. Split
  reference forms produced both a phantom-unreferenced reaper and a
  reconcile-only create failure.
- A Version build durably flushes container storage before the immutable
  record publishes (§13's trust rule): a record's existence implies its
  image survived the flush.
- The boot barrier skips edge activation when Caddy's admin socket is not
  yet available; ship-routes runs the same reconcile again after Caddy
  starts. One workflow, two ordered invocations.
- A managed container whose inspect fails is a broken execution: removed
  and recreated from the record; the warm-parent exemption does not
  protect what cannot be inspected.

### Decided by the multi-process slice (packet 3, 2026-08-05)

- The Version's execution spec is one hashed plural value (name-sorted
  processes, routes, vars); it landed before any multi-process behavior
  existed so no singular/plural converter was ever written.
- Route-host grants are a box decision: the pure client-side parser
  validates hostname syntax only; the box-side resolve stage enforces the
  box-domain auto-grant boundary.
- Indistinguishable routes are rejected in the manifest's single
  validation pass AND by strict Version validation; an invalid recipe
  cannot reach the commit point before its conflict surfaces.
- §10's post-commit edge recovery is implemented as written: activation
  failure with a valid parent writes an immutable rollback Deployment and
  reactivates the warm parent; intent and routing never split.
- The post-activation watch probes every unique route host and path pair.
- No distro maintenance job may prune images retained Versions reference:
  box provisioning masks podman-auto-update (its image prune -f raced
  boot reconcile's remove-and-recreate window and deleted current
  images). This is a box-setup requirement, not merely a fixture choice.
- Command overrides pass IMAGE then argv to podman with no separator
  token.

### Decided by the source-transfer packet (P9, 2026-08-05)

- **Ship deploys commits, not working trees.** `ship deploy` sends clean
  `HEAD`; a dirty tree is refused. The commit SHA is the Version's source
  identity. Cause: the working-tree snapshot forced Ship to own a parity
  problem (its own `.dockerignore` engine, temp-index plumbing and an
  object-negotiation protocol) whose header ceiling capped a context at
  ~1,516 objects, buffered up to 512 MiB before authorization against §15,
  wrote permanent loose objects into the user's own `.git`, and grew a
  box-wide object store with no GC. Committed transport deletes all four
  as a class: Podman applies `.dockerignore` to the checkout natively.
- **Transport is standard `receive-pack` into per-App bare repositories**,
  reached through the §8 forced-command allowlist. Per-App repositories,
  never Git namespaces: git's own documentation states namespaces are not a
  read-access boundary.
- **Per-App repositories are created with `core.fsync=objects,derived-metadata,reference`
  and `core.fsyncMethod=fsync`.** P9's first run lost object *content*
  across a power cut after an ACKED push — empty loose object files and an
  unresolvable commit while the ref survived. Without this config a git ref
  is not a durable receipt. Like masking podman-auto-update, this is a
  box-setup requirement, not a fixture preference.
- **Two steps, and the build never runs in a hook.** Push lands an
  immutable upload ref keyed by request ID; a bodyless `version.create`
  then creates the operation and systemd unit. Git hooks die with the SSH
  session (Dokku and Piku both carry this scar), so a hook may never build.
  Client death between the steps leaves an inert ref, and retry is
  idempotent by request ID.
- **Upload refs are immutable in the mechanism, not by convention** (P9b).
  A stateless `pre-receive` validator, with `receive.denyDeletes` and
  `receive.denyNonFastForwards`, permits exactly one *creation* of
  `refs/ship/upload/<request-id>` per push. Foreign namespaces, tags,
  updates, force-updates, deletions, malformed or nested request IDs and
  multi-ref pushes are refused; quarantine means a refusal leaves nothing
  behind. The hook validates and returns — it never builds and owns no
  lifecycle. Authorizing a repository is not authorizing a ref update.
- **`version.create` binds request ID to commit.** It requires
  `refs/ship/upload/<request-id>` to exist and to point at exactly the
  claimed commit. That an object exists in the repository is not authority
  to build it (P9b).
- **Upload refs are transport state, never product state.** Retention owns
  their lifecycle through one mapping — a Version records the source request
  ID its ref is keyed by — so pruning deletes the upload refs named by the
  Versions it prunes, then runs ordinary git maintenance. A ref no Version
  has ever named survives deliberately so pruning cannot break an in-flight
  push; reclaiming such true orphans is deferred to the `ship gc` design in
  §19. Refs never appear in UX; a ref that becomes a second source of truth is
  a defect.
- v0 accepts a full-history first push, and refuses SHA-256 repositories,
  shallow clones, Git LFS and implicit submodule content. SHA-256 rejection
  is enforced at receive and pre-checked by the client; shallow clones are
  refused by the client because git's shallow-push behavior remains unproven;
  Git LFS and implicit submodule content are enforced by the box against the
  bound commit at `version.create`. The box never trusts a client precheck it
  cannot attest.
- **Client-only content validation is rejected, with cause:** a credential can
  invoke `git-receive-pack` and `version.create` directly because Ship serves
  delegated agents, and the box cannot attest that any client ran. Replacement
  invariant: no operation is created for a commit containing gitlinks or
  LFS-filtered paths; the box enforces this server-side against the bound
  commit. Client checks are limited to local-only facts.
- Rejected, with cause: fixing the hand-rolled negotiation (keeps an
  unowned GC problem and re-derives git's machinery without its resume or
  receipts); synthetic commits over push (orphans resend everything, and
  chaining is complexity without commit identity); working-tree tar (the
  recorded fallback only if dirty-tree deploy ever becomes a hard product
  requirement — the one shape where dirty trees cost nothing); local build
  plus registry, and box-pulls-from-provider (new infrastructure or an
  external dependency; provider pull may return later as a CI trigger
  feeding this same pipeline).

### Deferred design: image GC (2026-08-05, design only, not implemented)

v0 accumulates images (packet-2 decision above). When disk pressure
justifies a packet, the implemented shape is: one explicit `ship gc`
operator command (a timer unit is operator opt-in later), never part of
deploy and never part of reconcile — repair never reaps, deploy stays
fast. It takes one new box-wide leaf lock, `locks/images`; Version
publication takes the same lock only around its final adopt-and-record
step, so the App → edge lock order is preserved and no Version can
publish against an image the sweep is deciding about. Mark: every App's
retained Versions' digests, every digest referenced by any container in
any state, and every image younger than a grace window (default 1h — a
crash between build and publication leaves an image whose Version is
about to exist). Sweep: one `podman rmi` per unmarked digest, tolerating
disappearance races by report; a partial failure removes what it proved
and reports the rest, never retrying destructively. Registry interaction
and cross-box are out. Estimated 100–150 lines, one lock file, no new
records.

### Decided by the v0 scope cut (2026-08-06, Franco)

- **Deferred in cut order against the measured budget:** Resource
  fork/restore/automated remote backup policy (basic SQLite Resource
  create/attach/backup remains in slice 4); `secret set --from .env`; Member
  CRUD (v0 keeps a fixed bootstrap owner; credential issuance stays);
  custom-domain CRUD; webhooks. Cause: production Go is 6,418 lines against
  the 5–7k ceiling with slices 4–5 unbuilt; the transport series bought
  correctness, not headroom. The operations surface (`version start/stop/run`,
  `restart`, `ps`, `logs`, `export`) is explicitly kept: a deploy tool without
  inspection and restart is not usable, so it is cut only as a last resort,
  and that resort was not taken. Replacement invariant: deferred means
  disabled in v0, never deleted; the designs remain normative in §§14–16 and
  `docs/rfd/`, and each deferred item returns as its own packet with its
  section as the contract. If slice 4 lands above 7k, trigger the model review
  prescribed by `AGENTS.md`, not a silent deeper cut.

### Decided by the authorization and refusal-cause review (2026-08-07, Franco)

- **Start-time Resource authorization.** Creation-time-only validation is
  rejected because grants are revocable at any moment, so a birth-valid
  Version record proves nothing at start; linearizing at creation would add
  lock ordering across validation-to-publication while still requiring the
  start check. Replacement invariant: execution authority is checked at start
  under the Resource locks; creation checks are advisory UX.
- **Typed refusal causes.** Matching on human error-message text is rejected
  after three occurrences of the class (a systemd message match in the
  transport packet, two `Contains` cases in the gateway's Resource error
  mapping, and a manifest validation message match in binding validation; the
  recurrence rule fired). Replacement invariant: refusal causes within Ship's
  own protocol are typed end to end, and Ship never matches its own human text.
  Classifying foreign text (third-party libraries, remote command output) is
  permitted only where no typed form exists, confined to named helpers; new
  code paths that need to distinguish a Ship cause add a typed code, never a
  substring check.

### Decided by the v0 backup decision (2026-08-07, Franco)

- **Basic SQLite backup.** Kept in v0 because a durable-data product without
  any backup path fails its own doctrine. Restore, fork and automated remote
  backup policy remain deferred. The surface is the `resource backup <name>
  --output <file>` verb in §16.

### DON'T

- DON'T add a resident Ship daemon for an imagined dashboard.
- DON'T encode deploy candidates, warm parents, watch state and rollback state
  in a universal convergence graph.
- DON'T add Compose, a per-Version Quadlet forest or proxy label discovery.
- DON'T treat a container, image tag, PID, IP, port or health value as durable
  intent.
- DON'T mutate or rewind Resources during deploy, rollback or Version cleanup.
- DON'T start non-routed processes for an unselected Version without explicit
  `preview = true`.
- DON'T use full Caddy `POST /load` for route activation.
- DON'T duplicate grants or reverse relationships in App records.
- DON'T add a control database in v0.
- DON'T add a release hook, statics, App-to-App binding, gradual traffic or
  multi-box syntax in v0.
- DON'T enable Version URLs until wildcard DNS-01 or an operator wildcard has
  passed its integration gate.
- DON'T add a local VM integration harness. Push needed Lima only because no
  real box existed; Ship has one, and `server rebuild` is the clean-slate
  mechanism — never accumulated cleanup code.

## 20. Required test properties

Each implementation packet adds focused tests plus one real-box exit test.

Two test environments exist, deliberately: `go test -race ./...` runs
anywhere and covers pure logic — parsing, records, digests, framing, fuzz.
Every integration gate runs on the disposable Hetzner proof server. Failure
runs capture their own diagnostics (unit journals, container inspect, active
Caddy config); a dirty server is repaired by rebuild, not by cleanup code.
Soak and power-cycle batteries arrive with the recovery packet, not before.

At minimum, the completed v0 must continuously establish:

- immutable writers never replace an existing record;
- a failed candidate cannot change `current` or production routing;
- every `current` ref names an existing Deployment and Version;
- Caddy's active Ship projection identifies exactly committed Deployments;
- no stale production-only process runs after boot reconcile;
- sibling processes have independent failure/restart lifecycles;
- an ungranted App cannot receive another App's private paths or Resources;
- retained Versions use their captured secret values, not current values;
- gateway escape attempts remain denied and break-glass remains independent;
- exact dirty/untracked build context parity remains incremental;
- logs and JSON inspection distinguish durable intent from observed state.

The proofs under `proofs/` are frozen mechanism evidence. Production code may
reuse their conclusions, not copy disposable fixture structure by inertia.
