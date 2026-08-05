# Current packet: P9 — commit-only source transfer over receive-pack

**Status:** OPEN. Decision made 2026-08-05 (Franco confirmed commit-only):
`ship deploy` deploys clean HEAD, a dirty tree is refused, the commit SHA
becomes Version source identity. Transport is standard `git push` into a
per-App bare repository behind the forced command, conditional on this
proof. Research evidence and the option comparison lived in a working
brief, now deleted; the durable conclusions are in this packet, the P9
section of `proofs/README.md`, and — after PASS — the SPEC amendment.

**Cause:** The current git-object transport is a mis-modelled state, not a
missing behaviour: the negotiation header caps a context at ~1,516 objects
(a ~1,500-file App cannot deploy at all), the gateway buffers up to 512 MiB
in memory before authorization in violation of §15, every deploy writes
permanent loose objects into the user's `.git`, and the box-wide shared
object store grows forever with no GC and pins every pack with never-deleted
`.keep` files. Fixing each by hand re-derives what `git receive-pack`
already provides (streaming, quarantine, size caps, fsck, auth-before-bytes
via the forced command, atomic ref receipt). The replacement mechanism is
unproven on the real box, so the unproven-mechanism stop rule applies:
prove before product code.

**Exit test:** `./proofs/fixtures/P9/run-p9.sh` completes on the disposable
Ship proof server and records exactly one outcome in
`proofs/evidence/P9/result.txt` — PASS, FALLBACK or MODEL FAILURE — with
environment, commands and redacted output preserved per the proofs
contract. Scenarios and the fallback are specified in the P9 section of
`proofs/README.md`.

## Decision record to fold into SPEC on PASS

§7 rewritten for commit transport; §8 gains the verb allowlist
(`git-receive-pack` only; `git-upload-pack` denied — it is read access to
deployed source); §19 gains the decision with rejected alternatives and
causes:

- Fix the hand-rolled negotiation (rejected: keeps an unowned GC problem
  and re-derives git's own machinery without its resume or receipts).
- Synthetic commits over receive-pack (rejected: orphan commits resend
  everything; chaining machinery is complexity without commit identity).
- Working-tree tar (rejected as default; the recorded fallback if
  dirty-tree deploy ever becomes a hard requirement — it is the only
  option where dirty trees cost nothing).
- Local build + registry, and box-pulls-from-provider (rejected: new
  infrastructure or external dependency; provider pull may return later as
  a CI trigger feeding the same pipeline).

Durability vocabulary, verbatim: a git ref means *source uploaded*;
`version.create` means *build requested*; durability begins when
`version.create` is accepted and systemd owns the unit; an uploaded ref
without an operation is inert and expires via retention. v0 edges: SHA-1
repositories only, non-shallow clones only, no implicit LFS or submodules,
first push carries HEAD's full history (accepted one-time cost, measured
by this proof). Restore-shaped envelope bodies return later per §16; the
current buffering implementation is deleted with the old transport.

## Work

- [ ] P9 fixture under `proofs/fixtures/P9/`: aged fixture repo generator,
  per-App bare repo + forced-command allowlist wiring, `run-p9.sh` reusing
  the refusal-gate discipline (server identity pinned, pinned SSH, bounded
  probes, no secrets), all scenarios from the P9 section of
  `proofs/README.md` in order, evidence capture per the proofs contract.
- [ ] Run on the proof server; iterate fixture bugs; STOP into the named
  fallback the moment the fixture grows hooks, recovery branches or ref
  state machines.
- [ ] Freeze evidence, set the P9 row in `proofs/README.md`, update this
  packet's Status, commit.

## Checks

```sh
/bin/bash -n proofs/fixtures/P9/run-p9.sh
./proofs/fixtures/P9/run-p9.sh
git diff --check
```

## Explicitly out of scope

- Any product Go, any `internal/` change: this packet writes no product
  code whatever the outcome.
- The SPEC amendment itself (next packet, on PASS or FALLBACK).
- The implementation packet (delete-heavy: snapshot engine, ignore engine,
  negotiation, pack plumbing, body buffering go; verb routing, per-App
  repo management, ref retention arrive).

## NEXT

- SPEC §7/§8/§19 amendment packet from P9's outcome, then the transport
  implementation packet gated on the full integration ladder (the
  vertical-slice replay assertion moves from `source_tree` to commit SHA).
- Slice-4 planning inputs, in reading order:
  - P8's outcome and resulting decision (PASS; SQLite Resources proceed).
  - Budget: production Go ~6,300 of the 5-7k ceiling. Sol's cut order for
    Franco's decision: defer Resource fork/restore/backup-integrity; defer
    `secret set --from .env`; fixed bootstrap owner (Credentials yes,
    Member CRUD no); defer custom-domain CRUD and webhooks; last resort,
    defer the operations surface (`version start/stop/run`, `restart`,
    `ps/logs/export`). Note: the transport implementation packet is
    delete-positive and buys budget headroom.
  - Sol's deferred design findings: persist `preview` and a typed
    readiness union in Version records (delete the command-in-string
    healthcheck encoding); runtime ObserveExact/EnsureExecution
    consolidation; strict-decoder and podman-adapter dedup (~-100);
    fixed /var/lib/ship SPEC amendment (storage_root is parsed but
    unused). (Streaming header-first authorization is subsumed: the
    body-bearing deploy path is deleted by the new transport; a streamed
    receiver returns only with restore-shaped actions.)
  - Image-GC deferred design now lives in SPEC §19 (design only; Franco
    confirmed design-not-build 2026-08-05).
- Carried: `_bootstrap`/explicit flags as identity stand-ins. (The old
  "git-ref power-cut proof if the git-native engine returns" item is
  subsumed by P9's power-cut scenarios.)
