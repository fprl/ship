# Current packet: rollback, reboot reconcile, retention

**Status:** DONE. Both exit tests pass on the proof server:
`./integration/vertical-slice.sh` (regression) and
`./integration/rollback-reconcile.sh` print their PASS lines, verified
against box state (current d_6, versions pruned to policy, warm parent and
current running, production serving the rolled-to marker). Two review
passes ran: a supervisor-identified deletion pass (5722 to 5616 lines) and
a sol design review whose two blocking findings (vars never injected;
cross-App image deletion) are fixed; production Go closed at 5,540 lines.
Non-blocking review findings are in NEXT.

**Cause:** Missing behaviour. Deployment history, immutable Versions and the
atomic `current` ref already exist on disk with the shapes SPEC requires;
the verbs and guarantees over them (rollback, boot convergence, retention)
do not exist yet. The state model permits no bad state here.

**Exit test:** `./integration/rollback-reconcile.sh` passes against the
disposable Ship proof server (ID 133872969): after two healthy deploys,
`ship rollback` restores the previous Version's response on the production
URL using the warm parent; a subsequent hard power cycle of the server
converges the box to exactly the committed rollback Deployment (routes serve
its marker, no stale or spec-mismatched managed containers run); a further
deploy then prunes Versions beyond the retention policy together with their
orphan executions while `app inspect --json` agrees with strict files,
Podman and Caddy throughout.

## Scope

SPEC §18 slice 2 exactly: retained-Version verbs, rollback, the fixed boot
barrier plus `_reconcile`, and retention/cleanup. Single-process Apps only;
everything multi-process, Resources, secrets, Members beyond the bootstrap
identity, and Version URLs stay out. The proof fixture reuses the slice-1
harness facts (server, pinned host key, forced key bootstrap,
slice.push.romanolosada.com).

## Plan (supervisor)

1. **History surface** — strict read verbs `version list`, `version inspect`,
   `deployment list` as synchronous gateway actions; box.toml `[retention]`
   parsing (versions count, parents_for duration) with SPEC §4.2 defaults.
2. **Rollback** — `ship rollback` (no Version argument, SPEC §16): resolves
   the current Deployment's parent Version, refuses without one, then runs
   the existing deploy procedure with reason "rollback"; the serving watch
   follows the routed target (slice-1 NEXT finding). Warm parent makes
   traffic restoration immediate; a missing parent execution is recreated
   and gated.
3. **Retention** — deploy step 9 (SPEC §10): after a successful commit,
   remove managed executions of Versions that are neither current nor the
   immediate parent, and prune Version directories beyond
   `retention.versions` (never current or its parent), removing image
   digests no retained Version references. Reconcile reaps the same way.
4. **Reconcile and boot** — one `_reconcile` workflow (SPEC §13): read every
   App's `current`, fail closed on missing records, remove stale or
   spec-mismatched executions, create/start required production containers,
   observe ports, recompile and replace the Caddy projection under the edge
   lock. A fixed `ship-boot-barrier.service` plus drop-ins ordering
   `podman-restart.service` and `caddy.service` after it, and a periodic
   timer calling the same workflow; units installed by the harness as
   disposable artifacts. Hard power cycles via hcloud are fixture actions
   against the disposable server only.

Waves split only on disjoint file ownership; up to three codex agents.
Dependencies unchanged from slice 1; no new Go dependencies.

## Work

- [ ] Parse `[retention]` in box.toml (versions, parents_for) with defaults;
  named refusals stay for still-unsupported fields.
- [ ] records: list Versions and Deployments for an App; resolve a
  Deployment's parent chain; helpers stay scan-based, no new state.
- [ ] Gateway sync actions version.list, version.inspect, deployment.list
  with typed results; CLI verbs rendering human and --json from one result.
- [ ] rollback action end to end: parent resolution, named refusal without a
  parent, deploy procedure reuse with reason recorded, watch following the
  routed target.
- [ ] Retention enforcement after successful deploy plus orphan-execution
  removal; identical reaping inside reconcile.
- [ ] `_reconcile` workflow and internal entry; boot barrier and timer
  units plus ordering drop-ins, harness-installed.
- [ ] Harness: factor shared preflight/probe helpers into integration/lib.sh
  keeping vertical-slice.sh green; build rollback-reconcile.sh covering
  rollback, power-cycle convergence and retention with bounded probes and
  named failures.
- [ ] Run the checks, classify findings, update Status/NEXT, commit at the
  first green gate.

## Checks

```sh
gofmt -l cmd internal
go test -race ./...
./integration/vertical-slice.sh
./integration/rollback-reconcile.sh
git diff --check
```

## Explicitly out of scope

- multiple processes, worker cutover, command healthchecks
- `restart`, `version start/stop/run`, logs/ps/export
- Resources, secrets, bindings, idmapped mounts
- Members/Credentials beyond the bootstrap identity; box registry
- domain management, Version URLs, wildcard TLS
- `box setup`; the harness remains the box provisioner
- automatic rollback on serves-error (§10) beyond the explicit verb

## NEXT

Design-review findings deferred under the two-pass rule, none blocking.
The slice-3 planner reads these first:

- Reshape Version around one plural ExecutionSpec (sorted []Process,
  routes, env, future bindings/secrets) BEFORE multi-process lands;
  hashing the whole spec value prevents future fields escaping the digest.
  Sol estimates +25-40 now against 100-160 of converters later.
- One authenticated operation envelope: authorize on the bounded header
  before reading any body, stream body_bytes once through a hashing writer
  into staging; drops per-action request fields.
- runtime owns ObserveExact/EnsureExecution; workflows stop scanning
  labels themselves (three near-copies today).
- Merge the duplicate strict-JSON decoder (records/protocol) and the
  duplicate podman subprocess adapters (runtime/version/retention): about
  -100 lines, mechanical.
- One bounded WaitProbe loop for readiness, stability, serving watch and
  slice-3 command health.
- SPEC amendments to decide: fixed /var/lib/ship (storage_root is parsed
  but ignored today); demote warm-parent restart policy at cutover so boot
  runs only committed production.
- Carried: `_bootstrap` and explicit client flags are stand-ins for member
  add and the box registry; fixture PID 1 ignores SIGTERM (slow stops);
  P8 git-ref power-cut proof goes first if the git-native engine returns.
