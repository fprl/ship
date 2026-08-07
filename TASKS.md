# Current packet: Resource surface convergence

**Status:** DONE. Full five-script ladder green on the converged surface.
Production Go recounted at 7,506. The recurrence rule fired mid-packet (a
third match-on-error-text: gateway classifying a manifest collision by
message substring) and was answered at the model level: manifest
validation failures now carry typed codes, the gateway matches codes
never text, the two older Contains cases got typed sentinels, and SPEC
§19 records the typed-refusal invariant. §14.3 and §19 record
Franco-approved start-time Resource authorization, closing the grant
TOCTOU as a non-defect. Nothing pushed upstream.

**Cause:** missing behaviour plus duplicate authorities, found by external
review after slice 4 closed (verified against the code). `resource
inspect` is broken in normal output: the gateway wraps the result as
`{"resource": ...}` while the CLI expects the record directly, the unit
test fabricates the CLI's expected shape instead of the gateway's real
one, and the integration script never exercises `list` or `inspect`, so
no gate could catch it. Alongside: `resource grant --app` demands the
internal `a_` ID instead of the public App name, records-level
grant/revoke helpers have no callers outside tests, and the gateway
parses `app.toml` through a second reduced manifest model
(`bindingManifest`) instead of the canonical parser.

**Exit test:** a new integration step runs all six Resource verbs through
the real CLI against the box, in both normal and `--json` output,
including `resource grant <name> --app <public-name>`, and every one
succeeds with correct rendering.

## Work

- [x] One canonical Resource result shape across protocol, gateway and
  CLI (list and inspect included); unit tests assert the gateway's REAL
  wire shape, never a fabricated one.
- [x] Public App names at the Resource boundary: `--app shop` accepted,
  `a_shop` derived on the box; internal IDs never required of humans.
- [x] Delete the records-level grant/revoke helpers (test-only callers);
  workflow keeps the single authority.
- [x] Replace the gateway's reduced `bindingManifest` re-parse with the
  canonical manifest parser for the bound commit's `app.toml`.
- [x] Integration: extend `resources.sh` with the six-verb CLI step per
  the exit test.
- [x] NOT in this packet: the grant TOCTOU linearization — that is a
  model decision; the supervisor proposes the single validation/locking
  point to Franco before any implementation.
- [x] Recount production LOC and itemize a slice-5 estimate for the
  ceiling decision.

## Checks

```sh
go test ./...
./integration/vertical-slice.sh
./integration/rollback-reconcile.sh
./integration/multi-process.sh
./integration/resources.sh
git diff --check
```

---

# Closed packet: slice 4 — Resources (§14) on the P8 shape

**Status:** DONE. All five integration scripts pass on the proof server
after every fix wave, ending with the post-deletion run. Four commits:
b622e84 (Resources end to end), c231ec9 (pass-1 blockers: remove refused
under running projections, kind bound into the execution digest), 6f44826
(pass-2 blockers: fail-closed container states, Resource locks held
across create+start), plus the deletion pass. Both reviewer passes ran
(the limit); every blocking finding was fixed and re-proven on the box.
Nothing pushed upstream: Franco's approval required.

**Budget: production Go is 7,487 — ABOVE the 7k ceiling.** Slice 4 cost
~1,070 production lines net of its deletion pass. Per §19 and AGENTS.md
this triggers Franco's model review; no deeper cut was taken silently.

**Cause:** missing behaviour. SPEC §2 and §14 define Resources as v0's
durable-capability noun and §16 gives them a command surface, but no
resource code exists at all: an App cannot own state that survives
deploys, which is the point of a deploy tool. P8 proved the mechanism
(WAL-mode SQLite on receiver-specific idmapped mounts under
`--userns=auto`: cross-grantee locking, SIGKILL recovery, power-cut
durability), so this is implementation on proven ground, not exploration.

**Scope per the §19 cut decision:** the §16 verbs `resource create
<volume|sqlite>`, `list`, `inspect`, `grant --app`, `revoke`, `remove`;
`[bindings]` validation at Version creation; idmapped mount plus binding
environment projection; grant revalidation at start. Fork and restore are
deferred by §19 and get no stubs. Backup is NOT in this packet: §16 has no
backup verb, so it needs a one-line §16 amendment (Franco's call) and its
own packet.

**Exit test:** `./integration/resources.sh` passes on the proof server: a
SQLite Resource is created and granted, an App writes rows through
production HTTPS, a redeploy plus rollback leaves those rows readable
(deploys never touch Resource bytes, §2), an ungranted App's
`version.create` naming the binding is refused, `resource remove` is
refused while the grant exists and succeeds after revoke.

## Work

- [x] Wave 1 — foundations: `resource.json` record (kind, App grants,
  §5.5: App records never duplicate grants) with strict decode and name
  rules in `internal/records`; protocol actions for the six verbs in
  `internal/protocol`; Version record carries validated bindings.
- [x] Wave 2a — box: gateway dispatch plus workflow procedures for the six
  verbs under the Resource lock (§9); `version.create` binding validation
  (Resource exists, grants the App, env/binding namespace collision
  refused, §4.1); `resource remove` refusal while granted (§14.3).
- [x] Wave 2b — client: `ship resource` verbs in `internal/cli` and
  `internal/client`, request-only, box does the validation.
- [x] Wave 3 — runtime: receiver-specific idmapped mounts at
  `/resources/<BINDING>` with kind-specific env materialization (§14.1,
  §14.2); grant revalidation when starting a retained Version (§14.3);
  deploy/rollback provably leave `data/` untouched.
- [x] Wave 4 — `integration/resources.sh` per the exit test, following
  `integration/lib.sh` conventions.
- [x] Post-green deletion pass, then commit (net -11 production lines).

## Checks

```sh
go test ./...
./integration/vertical-slice.sh
./integration/rollback-reconcile.sh
./integration/multi-process.sh
./integration/resources.sh
git diff --check
```

---

# Closed packet: content refusal moves to the box

**Status:** DONE. `go test ./...`, `go vet ./...` and all three integration
scripts pass on the proof server, including the new
`run_slice_box_content_refusal_gitlink_bypass` case that implements the
exit test: a gitlink commit pushed directly to its upload ref (no client)
is refused by `version.create` with the named cause and path, a retry is
refused identically, and box operations and Versions are byte-identical
before and after. Nothing pushed upstream: Franco's explicit approval is
required.

**Cause:** state model. The truthfulness packet put LFS/submodule refusal
in the client, which makes the check advisory: a credential can invoke
`git-receive-pack` and `version.create` directly (Ship is designed for
delegated agents), and the box cannot attest that any client precheck ran,
so the model still permits a Version built from an empty submodule
directory or LFS pointer text. Reported; Franco chose server-only
enforcement. The correct split: the client validates local-only facts the
box can never see (dirty tree, shallow, object format); the box validates
the content of the bound commit before an operation exists. One authority,
one implementation — the client-side content inspection is removed, not
duplicated.

**Exit test:** on the proof server, a commit containing a gitlink pushed
directly to its upload ref (bypassing `ship deploy`) is refused by
`version.create` with a named cause, and no operation or Version exists
afterwards.

## Work

- [x] Box: after binding the upload ref to the exact commit and before
  persisting an operation, inspect that commit in the per-App bare repo:
  refuse mode-160000 gitlinks and tracked paths whose `filter` attribute
  resolves to `lfs` for that commit, with named paths, bounded reporting
  and clear causes. No operation or Version may exist after refusal.
- [x] Client: remove the content inspection added in 6059943 (`ErrSubmodule`,
  `ErrLFS`, their helpers and tests); keep dirty, shallow and object-format
  checks.
- [x] SPEC: §7/§16 state the split (client = local facts, box = bound-commit
  content); §19 records the rejected client-only alternative with cause.
- [x] Tests: unit tests against a real bare repo for both refusals and a
  clean pass; integration case that bypasses the client per the exit test.
- [x] Gates plus ladder rerun, then commit.

## Checks

```sh
go test ./...
./integration/vertical-slice.sh
./integration/rollback-reconcile.sh
./integration/multi-process.sh
git diff --check
```

---

# Closed packet: transport truthfulness corrections

**Status:** DONE (commit 6059943; its client-side content checks are
superseded by the packet above). `go test ./...`, `go vet ./...` and all three integration
scripts pass on the proof server after the changes (`vertical-slice.sh`,
`rollback-reconcile.sh`, `multi-process.sh`). SPEC's P9b byte figures were
verified against the frozen evidence, not transcribed from memory. Nothing
pushed upstream: Franco's explicit approval is required.

**Cause:** missing behaviour. SPEC §16 promises the client pre-checks all
four refused repository shapes, but `internal/source` implements only
shallow, SHA-256 and dirtiness: a committed submodule checks out as an
empty directory and an LFS-filtered file stays pointer text, so a build
can succeed and serve incomplete content (external review, verified
against the code). Alongside it, three record drifts from the review
fixes: SPEC §7 still cites the P9 byte figures that proofs/README.md
records as retracted, SPEC §7/§16 claim orphan upload refs are pruned when
retention deliberately keeps them (see NEXT), and the
`SourceRequestPattern` comment still describes the request-keys-the-
operation coupling pass one removed.

Box-side enforcement of LFS/submodule refusal stays out: SPEC scopes
those two as client pre-checks (server enforcement is promised for
SHA-256 only), every push goes through the official client on this
single-tenant tool, and widening the promise is a §19 decision if that
assumption ever changes.

**Exit test:** `go test ./...` green with `Inspect` refusing a repository
containing a committed submodule and one containing an LFS-filtered
tracked file, each with a named cause; SPEC and code comments state only
implemented behavior.

## Work

- [x] Client inspection (`internal/source`): refuse committed gitlinks
  (mode 160000) and tracked files whose git `filter` attribute is `lfs`,
  each with a named sentinel error and bounded path reporting, matching
  the existing refusal style.
- [x] Records: SPEC §7 byte figures corrected to P9b's re-measurement or
  dropped (never invented); SPEC §7 and §16 orphan-ref wording matched to
  implemented retention (refs of pruned Versions only; true orphans
  deferred to `ship gc`); `version_operation.go` identity comment matched
  to box-allocated operation IDs.
- [x] Gates plus ladder rerun (deploy path touched), then commit.

## Checks

```sh
go test ./...
./integration/vertical-slice.sh
./integration/rollback-reconcile.sh
./integration/multi-process.sh
git diff --check
```

---

# Closed packet: commit-only transport implementation

**Status:** DONE. `go test ./...` clean and all three integration scripts
pass on the proof server over the new transport (`vertical-slice.sh`,
`rollback-reconcile.sh`, `multi-process.sh`), re-run after every fix that
touched the accept or publish path. Seven commits: b1214d9 (P9 + SPEC),
217c9ff (P9b), 5d25933 (transport), 563db00 (ladder), ec6dc30 (deletion
pass), 95d8147 and 919879e (review fixes). Nothing pushed upstream:
Franco's explicit approval is required.

Net shape, measured (production `.go` only, excluding tests): **+775 / -744
= +31 lines**. Production LOC 6,245 -> 6,276. This packet did NOT reduce
production code and did NOT buy budget headroom; an earlier estimate of
-600 was wrong and is retracted. It predated P9b (whose ref-policy
validator and request-to-commit binding are most of `gateway/git.go`) and
costed the box side at zero, when per-App repository creation, durability
configuration, hook installation, atomic publication and ref lifecycle are
197 lines in `version/repo.go` alone. Tests are +208, integration +29.

What the packet bought is correctness, not size: the ~1,516-object
negotiation ceiling is gone (a ~1,500-file App could not deploy at all),
authorization no longer follows a 512 MiB in-memory read (the gateway reads
one bounded header line), client `.git` pollution and the never-collected
box-wide object store are gone, per-App isolation and ref policy exist for
the first time, and hand-rolled negotiation is replaced by proven git
mechanics. Gone with the old transport: the working-tree snapshot engine,
Ship's `.dockerignore` reimplementation, `source.negotiate`, pack
create/consume, the shared object store, and the in-memory body path.

Budget consequence for slice 4: production sits at 6,276 of the 5-7k
ceiling with slices 4-5 unbuilt. The cut list below is NOT relieved by this
packet and should be decided as if this packet had never run.

Two reviewer passes ran (the limit). Pass one found that deriving the
operation ID from the client-chosen source request let a client name a
server operation and receive success for a build that never ran; identity
is now box-allocated and idempotency is a lookup on matching App, action,
source request and commit, with a resultless operation relaunched on retry.
Pass two found a retry that string-matched systemd output and a repository
publish missing its parent fsync — the same durability class P9 found one
layer down. Both fixed. Remaining findings are queued below.

## Work

- [x] Client: refuse dirty, shallow and SHA-256 repositories with named
  causes; resolve `HEAD`; push to `refs/ship/upload/<request-id>` over the
  pinned SSH path; then bodyless `version.create {app, commit, request_id}`.
- [x] Box: per-App bare repository creation with `core.fsync=objects,derived-metadata,reference`,
  `core.fsyncMethod=fsync`, `receive.denyDeletes`, `receive.denyNonFastForwards`,
  `receive.maxInputSize`, `receive.fsckObjects`, and the stateless
  `pre-receive` ref-policy validator (exactly one creation of
  `refs/ship/upload/<request-id>`; it never builds); forced-command
  allowlist dispatch (`git-receive-pack '<app>'` for authorized Apps only,
  `git-upload-pack` denied).
- [x] Box: `version.create` binds request ID to commit — the upload ref must
  exist and point at exactly the claimed commit before an operation exists.
- [x] Box: check out the commit into an isolated build directory; Podman
  applies `.dockerignore` natively; record the commit SHA in the Version.
- [x] Records: Version carries the source commit SHA and the source request
  ID its upload ref is keyed by (replacing `source_tree`).
- [x] Retention: delete every upload ref no retained Version or live
  operation names, then run git maintenance.
- [x] Delete: `internal/source` snapshot engine and `.dockerignore` engine,
  `source.negotiate` (protocol, client, gateway, tests), pack create/consume,
  the body staging/buffer path, both `ensureObjectStore` copies, and every
  40-hex `source_tree` fixture. Records carry a commit SHA instead.
- [x] Post-green deletion pass, then commit.

## Checks

```sh
go test ./...
./integration/vertical-slice.sh
./integration/rollback-reconcile.sh
./integration/multi-process.sh
git diff --check
```

## Explicitly out of scope

- Git LFS, submodule content, SHA-256 repositories, shallow clones: refused
  with clear messages per §19.
- A streamed body receiver: it returns with the first body-bearing Resource
  action, per §8's rule, not here.
- Provider-pull as a CI trigger (future, feeds this same pipeline).

## NEXT

- Slice-5 itemized estimate (production Go, from §16 minus §19 cuts,
  measured against what the gateway actually dispatches today):
  - Operations surface (restart, version start/stop/run, ps, logs,
    operation logs, export --json): ~550-750 (start/stop ride existing
    runtime machinery)
  - Secrets core (set via stdin, list, remove; Version capture; container
    injection, §14.4): ~250-350
  - Credentials (add/list/revoke plus §15 capability classes in gateway
    authorization): ~300-450 (the risky one; touches the trust boundary)
  - App surface completion (list, limits, guarded remove): ~150-200
  - Box surface (config show/validate/set/unset, repin/forget/list,
    domain set): ~200-300
  - Total: ~1,450-2,050 on top of 7,506 -> v0-complete lands ~8,950-9,550.
  Version URLs/access stay behind the wildcard gate (P3) and are not
  counted. Ceiling decision is Franco's with these numbers.

From slice 4 (non-blocking, deferred with cause):

- **version.create grant TOCTOU.** Binding grants are validated under
  short-lived Resource locks released before the operation persists and
  the Version publishes; a revoke in between leaves a retained Version
  whose grant was gone at publication. Runtime revalidation refuses the
  start later, so no wrong serve; belongs with a lock-scope design pass.
- **resource list is not one locked snapshot.** Unlocked read then locked
  reread; a concurrent remove between them can fail the list.
- **Gateway resourceError still string-matches two error texts** (no typed
  sentinels exist for them). Second sighting of the match-on-text class
  (first: the systemd message match in the transport packet). A third
  occurrence triggers the recurrence rule: propose a typed gateway error
  taxonomy in SPEC §19.
- **Backup packet.** §16 has no backup verb; needs Franco's one-line §16
  amendment, then its own packet on P8's proven VACUUM INTO.
- **BUDGET MODEL REVIEW (Franco).** Production 7,487 > 7k ceiling with
  slice 5 unbuilt; §19's cut decision already prescribes review, not
  deeper cuts.


Open findings from this packet, both non-blocking and both deferred with
cause rather than fixed here:

- **Operation convergence after a crash between publishing a Version and
  writing its result.** A retry reruns the operation and creates a second
  Version instead of converging. Pre-existing operation-rerun semantics, not
  introduced by this transport; the fix belongs with a durable
  operation-completion rule, not with source transfer.
- **Orphan upload refs.** A push whose build request never arrives (client
  died, or the build failed) leaves a ref no Version names, and retention
  deliberately does not prune it: deleting a ref that an in-flight push still
  needs would break a concurrent deploy. Same accumulation shape as images;
  it belongs to the deferred explicit `ship gc` design in SPEC §19, which
  should reclaim both.

- Slice-4 planning inputs, in reading order:
  - P8 PASS: SQLite Resources proceed on the proven idmapped-mount shape.
  - Budget: production Go 6,418 of the 5-7k ceiling (measured, tests
    excluded). The complete transport series is net +173 from the 6,245
    baseline: +31 transport packet, +142 box content enforcement (the
    client-check detour netted out when 374655f superseded it). It buys NO
    headroom.
  - Cut list DECIDED by Franco 2026-08-06, recorded in SPEC §19: defer
    Resource fork/restore/backup-integrity, `secret set --from .env`,
    Member CRUD (fixed bootstrap owner, credential issuance stays),
    custom-domain CRUD, webhooks; the operations surface is KEPT. Deferred
    means disabled in v0, never deleted; designs stay normative in §§14-16
    and docs/rfd/. Slice 4 (SQLite Resources per §14.2 on the P8 idmapped
    shape) is the next packet.
  - Sol's deferred design findings: persist `preview` and a typed readiness
    union in Version records (delete the command-in-string healthcheck
    encoding); runtime ObserveExact/EnsureExecution consolidation;
    strict-decoder and podman-adapter dedup (~-100); fixed /var/lib/ship
    SPEC amendment (storage_root is parsed but unused).
  - Image-GC deferred design lives in SPEC §19 (design only).
- Carried: `_bootstrap`/explicit flags as identity stand-ins.
