# Current packet: P8 — SQLite under idmapped mounts

**Status:** DONE. `proofs/evidence/P8/result.txt` records PASS: all five
scenarios held on the proof server, including three hard power cuts with
acked-commit durability and consistent `VACUUM INTO` under load. Extra
finding, promoted to the proofs record: container stdout is not durable
across reboots, so commit state must never rely on container logs.
Slice 4's SQLite Resource proceeds on the proven idmapped-mount shape,
pending Franco's budget-cut decisions in NEXT.

**Cause:** Slice 4 (Resources) builds SQLite Resources on receiver-specific
idmapped mounts. P2 proved generic file sharing under `--userns=auto`
idmap; SQLite adds POSIX locking, WAL journals and durability semantics
that are unproven on this kernel/podman combination. The new AGENTS.md
stop rule (unproven mechanism) applies: prove before product code.

**Exit test:** `./proofs/fixtures/P8/run-p8.sh` completes on the disposable
Ship proof server (ID 133872969) and records exactly one outcome in
`proofs/evidence/P8/result.txt` — PASS, FALLBACK or MODEL FAILURE — with
environment, commands and redacted output preserved per the proofs
contract.

## Scenarios the proof must cover

1. **Locking across grantees:** one writer container and one reader
   container, different `--userns=auto` mappings, sharing one WAL-mode
   database through receiver-specific idmapped bind mounts; concurrent
   reads during writes behave per SQLite's contract, no wedged locks.
2. **Recreation mid-transaction:** force-remove the writer mid-write
   (SIGKILL path), recreate it, verify lock release, WAL recovery and
   `PRAGMA integrity_check` = ok.
3. **Hard power cut mid-write:** hcloud poweroff during a sustained write
   load, poweron, then: committed marker rows are durable, uncommitted
   ones absent, integrity_check ok, WAL replays. Repeat at least three
   cuts.
4. **Backup under load:** `VACUUM INTO` from a third granted container
   while the writer runs; the produced copy passes integrity_check and
   contains a consistent snapshot.
5. **Durability floor:** fsync semantics through the idmapped mount —
   a transaction acknowledged before the cut exists after boot.

## Outcomes

- **PASS** — SQLite Resources ride idmapped mounts as P2's model assumed;
  slice 4 proceeds on the proven shape.
- **FALLBACK** — named degradation (e.g. journal_mode=DELETE only, or
  single fixed service UID per P2's fallback) that still meets the §14
  Resource contract; record the reduced guarantee and its cause.
- **MODEL FAILURE** — SQLite cannot be made safe on idmapped mounts;
  stop, do not invent recovery machinery; slice 4's SQLite kind gets
  redesigned (volume-only v0 is the candidate).

## Work

- [ ] P8 fixture under `proofs/fixtures/P8/`: image with sqlite3, writer,
  reader and backup scripts, and `run-p8.sh` reusing the refusal-gate
  discipline (server identity pinned, pinned SSH, bounded probes, no
  secrets), scenarios 1-5 in order, evidence capture per the proofs
  contract.
- [ ] Run on the proof server; iterate fixture bugs; STOP on any genuine
  mechanism failure and record it honestly.
- [ ] Freeze evidence, set the P8 row in `proofs/README.md` with the
  resulting decision, update this packet's Status, commit.

## Checks

```sh
/bin/bash -n proofs/fixtures/P8/run-p8.sh
./proofs/fixtures/P8/run-p8.sh
git diff --check
```

## Explicitly out of scope

- Any product Go, any `internal/` change: this packet writes no product
  code whatever the outcome.
- Litestream, replication and backup destinations.
- The slice-4 packet itself: it is planned only after P8's outcome and
  Franco's budget cuts are decided.

## NEXT

Slice-4 planning inputs, in reading order:

- P8's outcome and resulting decision.
- Budget: production Go ~6,300 of the 5-7k ceiling. Sol's cut order for
  Franco's decision: defer Resource fork/restore/backup-integrity; defer
  `secret set --from .env`; fixed bootstrap owner (Credentials yes,
  Member CRUD no); defer custom-domain CRUD and webhooks; last resort,
  defer the operations surface (`version start/stop/run`, `restart`,
  `ps/logs/export`).
- Sol's deferred design findings: streaming header-first authorization
  BEFORE any body-bearing Resource action; persist `preview` and a typed
  readiness union in Version records (delete the command-in-string
  healthcheck encoding); runtime ObserveExact/EnsureExecution
  consolidation; strict-decoder and podman-adapter dedup (~-100);
  fixed /var/lib/ship SPEC amendment (storage_root is parsed but unused).
- Image-GC design deliverable (design only, no implementation): explicit
  `ship gc` mark-and-sweep under a box-wide image lock with a build-grace
  window; Franco confirmed design-not-build on 2026-08-05.
- Carried: `_bootstrap`/explicit flags as identity stand-ins; P8 git-ref
  power-cut proof first if the git-native engine ever returns.
