# Ship

Deployment for one powerful Linux box, designed for 1–3 humans and many
delegated agents. Four product nouns—App, Version, Deployment and Resource—are
implemented with a daemonless procedural engine over OpenSSH, systemd, Podman,
Caddy, journald, `flock` and strict files.

## Read first

1. `docs/SPEC.md` — canonical product and implementation contract. When
   anything conflicts with it, the spec wins or is deliberately amended first.
2. `TASKS.md` — the current finite work packet, cause and single exit test.
3. `docs/ARCHITECTURE.html` — explanatory product story and design reasoning;
   useful context, never higher authority than the spec.
4. `proofs/README.md` — frozen real-box mechanism evidence. Reuse conclusions,
   not disposable fixture structure.

## Status

Slices 1 through 3 are complete: `./integration/vertical-slice.sh`,
`./integration/rollback-reconcile.sh` and `./integration/multi-process.sh`
all pass against the disposable proof server, covering the deploy path
over production HTTPS, warm-parent rollback, hard power-cycle
convergence, retention under policy, multi-process deploys with worker
cutover, and §10's post-commit edge recovery. Production Go is ~6,300
lines; the budget conversation for slices 4-5 is queued in `TASKS.md`
NEXT. The current packet is the P8 proof (SQLite under idmapped mounts),
which gates slice 4.

## Repository boundary

- Work only in this repository.
- Never modify sibling legacy repositories `../push` or `../ship-legacy`.
- Never copy implementation code or stale rules from them. Read-only comparison
  is allowed when the current packet explicitly needs historical evidence.
- Never commit credentials, private keys, secret values or machine tokens,
  including in fixtures, docs and command examples.

## Contract discipline

- Architecture changes and rejected approaches belong in `docs/SPEC.md`
  §19 Decisions with their cause and replacement invariant.
- Do not restate a decision in operational files. Point at the spec so one rule
  has one authority.
- Humans author `app.toml` and `/etc/ship/box.toml`; the box writes strict JSON.
- Keep durable intent separate from observed Podman, Caddy, systemd and journal
  state.
- Keep the deferred wildcard gate explicit: Version URLs remain disabled until
  P3's DNS-01 path or an operator wildcard passes.

## Implementation shape

- One `ship` executable: native client behavior plus Linux box/internal entry
  points.
- Expected top-level directories as code appears: `cmd/ship`, focused
  `internal/` packages, `integration/`, and `dist/`.
- Prefer about eight cohesive production packages; create them only when real
  code requires their owned capability.
- The v0 production-code budget is 5–7k Go lines. Crossing it is a model review,
  not permission to add another layer.
- No worktrees. All agents share this checkout.

## Autonomous execution

When `TASKS.md` holds a packet, the primary agent is the supervisor and runs
this loop until the exit test passes or a stop rule fires.

1. Read `AGENTS.md`, `docs/SPEC.md`, `TASKS.md`, and `git status`.
2. Fill in **Cause** before writing implementation. It answers two things in one
   sentence: what actually causes the task, and which kind it is—**missing
   behaviour**, or **a state model that permits a bad state**. If it is the
   model: STOP, report the permitted bad state and proposed shape, and do not
   implement around it. Never fix a modelling defect at the failure-handling
   layer.
3. A packet is not startable without one **Exit test**: a single observable
   condition. Write it before Work.
4. Pick the next unchecked Work item. Split only for genuinely disjoint file
   ownership.
5. Spawn up to three fresh-context `implementer` agents with compact prompts and
   explicit ownership. They read this repository for context.
6. Every agent works in this checkout. Parallel agents never edit the same
   files.
7. Subagents must not commit, stash, reset, revert or switch branches. The
   primary agent owns integration and git.
8. Wait for workers, inspect every diff, and run the packet's checks.
9. On failure, hand the failure and current diff to a NEW implementer. Never
   extend a stale worker context.

### Stop rules — any one halts the packet immediately

- **Model defect.** Cause says the state model permits a bad state. Report the
  shape; do not implement around it.
- **Unproven mechanism.** The work depends on a Linux primitive or mechanism
  interaction with no `proofs/` evidence and real failure consequences.
  Stop and propose a P-proof to the supervisor or Franco before writing
  product code on the assumption. Proofs are cheaper than converters.
- **The fix is outgrowing the thing it fixes.** Either is sufficient: a third
  variant of the same construct (error type, recovery path, or branch over the
  same fields), or hand-written recovery repeated at more than two call sites.
  A packet that handles every failure combination has usually mis-modelled the
  transition.
- **Commit gate.** Green checks plus a dirty worktree means commit now, before
  further review. Never carry unsaved green work into another pass.
- **Two-pass limit.** At most two `reviewer` passes. A third is forbidden;
  remaining findings become NEXT entries.
- **Recurrence rule.** The same defect class found twice means the model is
  wrong. A third occurrence stops the packet and requires a proposed change to
  `docs/SPEC.md` §19.
- **Severity gate.** Only data-loss and serves-error findings block. Findings
  must be classified; unclassified concerns do not block.

When a stop rule fires: commit any green coherent work, update the Status and
NEXT queue in `TASKS.md`, and report. Reporting a partial packet with named open
findings is success. Only the primary agent edits `TASKS.md`.

`TASKS.md` is the state machine, test commands are the gates, and stop rules are
the exit. A loop without an exit is not autonomy.
