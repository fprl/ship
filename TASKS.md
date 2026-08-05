# Current packet: commit-only transport implementation

**Status:** NOT STARTED. Prerequisites are closed: P9 PASS plus the P9b
addendum PASS (`proofs/evidence/P9/`, `proofs/evidence/P9b/`), and the SPEC
amendment landed (§5 layout and Version fields, §7 commit transport, §8
forced-command allowlist and body rule, §13 ref reaping, §19 the P9/P9b
decision block). P9b was opened in review because P9 proved the verb
boundary and assumed the ref boundary; it also retracted P9's byte figures,
which had parsed git's transfer rate instead of a size. Authoritative
incrementality: 16,793,278-byte first import, 775-byte one-line follow-up.

**Cause:** Missing behaviour. The proven mechanism is not implemented: the
product still snapshots working trees into hand-rolled Git-object
negotiation, whose defects §19's P9 block records (object-count ceiling,
buffer-before-authorize against §15, user `.git` pollution, ungarbage-collected
box-wide store). This is a delete-heavy replacement, not a new layer.

**Exit test:** `./integration/vertical-slice.sh` passes against the proof
server with its replay assertion keyed on commit SHA instead of
`source_tree`, plus `./integration/rollback-reconcile.sh` and
`./integration/multi-process.sh` still green, and `go test ./...` clean.

## Work

- [ ] Client: refuse dirty, shallow and SHA-256 repositories with named
  causes; resolve `HEAD`; push to `refs/ship/upload/<request-id>` over the
  pinned SSH path; then bodyless `version.create {app, commit, request_id}`.
- [ ] Box: per-App bare repository creation with `core.fsync=objects,derived-metadata,reference`,
  `core.fsyncMethod=fsync`, `receive.denyDeletes`, `receive.denyNonFastForwards`,
  `receive.maxInputSize`, `receive.fsckObjects`, and the stateless
  `pre-receive` ref-policy validator (exactly one creation of
  `refs/ship/upload/<request-id>`; it never builds); forced-command
  allowlist dispatch (`git-receive-pack '<app>'` for authorized Apps only,
  `git-upload-pack` denied).
- [ ] Box: `version.create` binds request ID to commit — the upload ref must
  exist and point at exactly the claimed commit before an operation exists.
- [ ] Box: check out the commit into an isolated build directory; Podman
  applies `.dockerignore` natively; record the commit SHA in the Version.
- [ ] Records: Version carries the source commit SHA and the source request
  ID its upload ref is keyed by (replacing `source_tree`).
- [ ] Retention: delete every upload ref no retained Version or live
  operation names, then run git maintenance.
- [ ] Delete: `internal/source` snapshot engine and `.dockerignore` engine,
  `source.negotiate` (protocol, client, gateway, tests), pack create/consume,
  the body staging/buffer path, both `ensureObjectStore` copies, and every
  40-hex `source_tree` fixture. Records carry a commit SHA instead.
- [ ] Post-green deletion pass, then commit.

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

- Slice-4 planning inputs, in reading order:
  - P8 PASS: SQLite Resources proceed on the proven idmapped-mount shape.
  - Budget: production Go ~6,300 of the 5-7k ceiling; this packet is
    delete-positive (~800 deleted, ~200 added) and buys headroom back.
    Sol's cut order for Franco's decision if still needed: defer Resource
    fork/restore/backup-integrity; defer `secret set --from .env`; fixed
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
