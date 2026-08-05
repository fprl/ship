# Current packet: commit-only transport implementation

**Status:** NOT STARTED. Prerequisites are closed: P9 PASS (see
`proofs/evidence/P9/`) and the SPEC amendment landed (§5 layout, §7 rewritten
for commit transport, §8 forced-command allowlist and body rule, §13 ref
reaping, §19 the P9 decision block). This packet replaces the working-tree
snapshot transport with what P9 proved.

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
- [ ] Box: per-App bare repository creation with `core.fsync=objects,derived-metadata,reference`
  and `core.fsyncMethod=fsync`; forced-command allowlist dispatch
  (`git-receive-pack '<app>'` for authorized Apps only, `git-upload-pack`
  denied); `receive.maxInputSize` and `receive.fsckObjects` set.
- [ ] Box: check out the commit into an isolated build directory; Podman
  applies `.dockerignore` natively; record the commit SHA in the Version.
- [ ] Retention: prune upload refs whose Version is gone, then run git
  maintenance.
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
