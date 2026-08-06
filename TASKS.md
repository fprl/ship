# Current packet: commit-only transport implementation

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
  - Budget: production Go 6,276 of the 5-7k ceiling; this packet was net
    +31 and buys NO headroom.
    Sol's cut order for Franco's decision (still needed — see the retracted
    headroom claim above): defer Resource fork/restore/backup-integrity; defer `secret set --from .env`; fixed
    bootstrap owner (Credentials yes, Member CRUD no); defer custom-domain
    CRUD and webhooks; last resort, defer the operations surface
    (`version start/stop/run`, `restart`, `ps/logs/export`).
  - Sol's deferred design findings: persist `preview` and a typed readiness
    union in Version records (delete the command-in-string healthcheck
    encoding); runtime ObserveExact/EnsureExecution consolidation;
    strict-decoder and podman-adapter dedup (~-100); fixed /var/lib/ship
    SPEC amendment (storage_root is parsed but unused).
  - Image-GC deferred design lives in SPEC §19 (design only).
- Carried: `_bootstrap`/explicit flags as identity stand-ins.
