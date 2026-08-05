# Current packet: multiple processes, per-process readiness, worker cutover

**Status:** IN PROGRESS. Packet authored 2026-08-05 after packet 2 closed
green and pushed (a9c010a). Increment 1 (ExecutionSpec reshape) is the
deliberate opener, per the design review's highest-leverage finding.

**Cause:** Missing behaviour — one App runs exactly one process today —
preceded by one deliberate shape change: the Version record hardens a
singular Process that slice 3 would immediately have to convert around.
The reshape happens first, while the surface is small, so no
singular/plural converter ever exists and the spec digest can never omit
an execution input.

**Exit test:** `./integration/multi-process.sh` passes against the
disposable Ship proof server: a three-process fixture (routed `web` at
`/`, routed `api` at `/api`, non-routed `worker` with a command
healthcheck) deploys from one image with per-process limits visible in
podman; both routes serve their own process's marker on the production
host; a second deploy proves single-consumer cutover in the worker's logs
(the old worker stops before the new one starts); an unhealthy `api`
candidate leaves `current`, all routes and both served responses
unchanged; and `ship rollback` restores routed traffic to the parent
before recreating its worker, reporting a worker-degraded state honestly
if the worker cannot be gated — while both existing exit tests stay green.

## Scope

SPEC §18 slice 3 exactly: multiple processes, per-process limits and
readiness (HTTP, command, stability), explicit `[routes]` with path
prefixes, and §10/§11 worker cutover and rollback semantics. The fixture
uses path-based routes on the existing production hostname, so no DNS
changes. Resources, secrets, bindings, identity, Version URLs and
`version start/stop/run` stay out.

## Plan (supervisor)

1. **ExecutionSpec reshape** — Version records carry a name-sorted
   `processes` list inside one hashed execution spec (processes, routes,
   vars; bindings and secret names join in slice 4). The manifest still
   emits one process; runtime selects a process by name from the plural
   record; every consumer (workflow, gateway, protocol, cli, client)
   moves to the plural shape. No compatibility path: the singular format
   never shipped. Gate: both existing exit tests pass unchanged.
2. **Manifest grammar** — N named processes with per-process command,
   port, limits, `healthcheck.http` OR `healthcheck.command`, and the
   resolved preview default (routed true, non-routed false); explicit
   `[routes]` targeting one process each, hosts limited to the box-domain
   auto-grant, path prefixes with the existing ordering rules; the
   default-route rule survives for manifests without `[routes]`.
3. **Multi-process deploy** — the candidate set is every routed process:
   create, observe, gate each (command healthchecks exec in the
   container; no-healthcheck processes use the bounded stability rule);
   any routed candidate failure removes only the attempt's containers.
   After the commit point: stop the parent's production-only processes,
   activate the multi-route projection once, then start and gate the
   target's production-only processes; a worker failure reports
   selected-but-degraded and never rolls back routed traffic. Sibling
   failure independence per SPEC §6.1 stays intact.
4. **Rollback and reconcile plural** — rollback restores warm routed
   parents first, then recreates and gates parent workers,
   worker-degraded on failure, never split-Version production; reconcile
   ensures every process of the committed Version per App with the same
   broken-execution and repair rules.
5. **Exit harness** — `integration/multi-process.sh` on lib.sh; the two
   existing scripts run unchanged as regressions.

Waves split only on disjoint file ownership; up to three codex agents;
supervisor identifies, luna implements, sol reviews at close.

## Work

- [ ] ExecutionSpec reshape across records, protocol, manifest output,
  runtime, version, workflow, gateway, cli, client; both existing exit
  tests green afterward.
- [ ] Manifest: N processes, mutually-exclusive healthcheck forms,
  preview defaults, explicit `[routes]` with prefix rules and named
  refusals for everything still out of scope.
- [ ] Runtime: command healthcheck execution, per-process limits argv,
  stability rule for healthcheck-less processes.
- [ ] Workflow: routed candidate set gating, §10 ordering with
  production-only stop-before-start, selected-but-degraded reporting,
  rollback's §11 worker semantics, plural reconcile.
- [ ] Gateway/protocol/cli: plural projections in version and app
  inspection and typed results.
- [ ] integration/multi-process.sh: fixture with web/api/worker, cutover
  proof via worker logs, unhealthy-api invariance, rollback
  worker-degraded path, bounded probes, named failures.
- [ ] Run the checks, classify findings, sol design review at close,
  update Status/NEXT, commit at the first green gate.

## Checks

```sh
gofmt -l cmd internal
go test -race ./...
./integration/vertical-slice.sh
./integration/rollback-reconcile.sh
./integration/multi-process.sh
git diff --check
```

## Explicitly out of scope

- Resources, secrets, bindings, idmapped mounts (slice 4)
- Members/Credentials beyond the bootstrap identity (slice 5)
- `version start/stop/run`, logs/ps/export, `restart`
- Version URLs, wildcard TLS, custom domains, redirects
- `box setup`; the harness remains the box provisioner
- automatic rollback on serves-error beyond the explicit verb
- gradual traffic, release hooks, statics

## NEXT

Carried, none blocking: streaming operation envelope (authorize on header
before body); runtime ObserveExact/EnsureExecution consolidation; strict
decoder and podman adapter dedup (~-100 mechanical); one WaitProbe loop;
SPEC amendments to decide (fixed /var/lib/ship, warm-parent restart
demotion at cutover); `_bootstrap`/explicit flags as identity stand-ins;
P8 git-ref power-cut proof first if the git-native engine returns.
