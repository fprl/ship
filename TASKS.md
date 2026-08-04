# Current packet: one App, one process, one Route

**Status:** DONE. `./integration/vertical-slice.sh` prints `VERTICAL SLICE
PASS` against the disposable proof server (ID 133872969). All five increments
are committed: walking skeleton (b53400b), App path (60e1a57), Version path
(b0ddbf7, 93d0751), Deployment path (6b447e6, f20b567), failure proof
(a8c2f4c). Production Go is 4,652 lines plus 2,425 test lines, inside the
5–7k budget. Findings are classified in NEXT; none block.

**Cause:** Ship has a proven architecture and no product executable; this is
missing behaviour, not a state model that permits a known bad state.

**Exit test:** `./integration/vertical-slice.sh` passes against the explicitly
resolved disposable Ship Hetzner server: from a dirty fixture repository, the
client enters through a forced product key, creates one immutable Version,
health-gates one container, commits one Deployment/current ref, atomically
projects one Caddy Route, and the production URL returns the successful
fixture marker captured by that Version; a second unhealthy candidate leaves
both the original `current` ref and served response unchanged, while
`app inspect --json` agrees with strict files, Podman and Caddy.

## Scope

This packet implements one end-to-end path, not one layer at a time. It may add
only the code required by the exit test and its focused unit tests.

The real-box fixture uses:

- the disposable server whose exact Hetzner ID is resolved and verified before
  any rebuild or cleanup;
- the existing pinned SSH host key;
- one disposable forced-command product key and bootstrap Member identity;
- `slice.push.romanolosada.com` as an ordinary production hostname with
  per-name Caddy automatic HTTPS—not a Version URL and not wildcard TLS.

## Plan (supervisor)

Execution runs as five increments, each ending in observable behavior — never
one layer at a time. Waves split only on disjoint file ownership.

1. **Walking skeleton** — Go module, `cmd/ship`, typed results and the one
   error envelope, protocol-v1 framing, thin Kong CLI, integration harness
   that runs and fails.
2. **App path** — `app create` and `app inspect --json` end-to-end through the
   forced gateway: strict App record, atomic publication, bootstrap identity.
3. **Version path** — strict `app.toml` parse, exact dirty/untracked context
   capture, incremental object transfer, isolated Podman build, immutable
   Version, `version create` and `operation inspect`.
4. **Deployment path** — fresh container from the Version record, observed
   loopback port, bounded health gate, Deployment record, atomic `current`,
   compiled routes, one scoped Caddy replacement, `deploy`.
5. **Failure proof** — an unhealthy candidate leaves `current`, Caddy and the
   served response unchanged; the Hetzner exit test goes green.

Dependencies for this packet — allowed: `github.com/alecthomas/kong`,
`github.com/pelletier/go-toml/v2`, `golang.org/x/sys/unix` (flock), the
standard library, and external OpenSSH/Git/Podman/`systemd-run` as processes.
Not in this packet: Cobra/Viper, go-git, Go SSH implementations,
Podman/systemd/Caddy SDKs, TUI/styling libraries, testify. `golang.org/x/term`
waits for secret input, which is out of this slice. Proven choices are
promoted to SPEC §Decisions when the packet closes.

Package boundaries are planned, but a directory is created only when a wave
needs it: `cli`, `client`, `protocol`, `manifest`, `gateway`, `records`,
`version`, `runtime`, `edge`, `workflow` under `internal/`. Import rules,
enforced at every integration review:

- `client` never imports workflow, records, runtime or edge; box packages
  never import `cli` or `client`; only `protocol` and `manifest` are shared,
  and they stay pure (no filesystem effects, no authority decisions).
- `workflow` coordinates effect-owning packages; effect-owning packages never
  call back into `workflow`.
- CLI commands are thin adapters: human output and `--json` render the same
  typed result; no `map[string]any` across the protocol; error codes are
  added only as this slice needs them.
- If this one slice fills all ten planned packages, stop and report the
  boundary smell — the package budget for all of v0 is about eight.

## Work

- [ ] Create the minimal Go module and one `cmd/ship` executable. Add only
  packages needed by this slice; no empty future scaffolding.
- [ ] Implement strict `app.toml` parsing for one default or explicitly named
  routed process, HTTP readiness, App/box identity, plain vars, and the default
  production Route. Refuse every out-of-slice manifest feature with a named
  unsupported error rather than silently ignoring it.
- [ ] Implement strict schema-1 App, Version and Deployment records, immutable
  directory publication, atomic `current`, deterministic IDs/spec digest and
  per-App/edge `flock` primitives.
- [ ] Implement protocol-v1 request/response framing, pinned SSH client entry,
  the root forced gateway, bootstrap identity authorization and stable
  transient-operation/result handling. The client never supplies authority.
- [ ] Implement the proven exact source path: `.dockerignore`-filtered dirty and
  untracked working tree, mandatory build-control files, temporary Git index,
  incremental object transfer, remote `checkout-index`, isolated rootful
  Podman build and immutable digest capture.
- [ ] Implement fresh single-process container creation from the Version record:
  identity labels, `--userns=auto`, limits, random loopback publication,
  observed port and bounded HTTP readiness. Candidate failure removes only its
  own execution.
- [ ] Implement the one-process deploy procedure through its commit point:
  validate Version, write Deployment, atomically select `current`, compile all
  committed App routes, and replace Caddy `/config/apps/http` once under the
  edge lock. Full `POST /load` is forbidden.
- [ ] Implement only the user surface exercised by the slice: `app create`,
  `deploy`, `version create`, `app inspect --json`, `operation inspect`, and
  human output projected from the same typed results.
- [ ] Build `integration/vertical-slice.sh`. It installs disposable artifacts,
  configures the dedicated proof key without touching the human break-glass
  key, exercises success and unhealthy-candidate invariants, captures safe
  diagnostics on failure, and cleans only state it can prove it created.
- [ ] Run the checks, classify findings, update this packet's Status/NEXT, and
  commit at the first green gate.

## Checks

```sh
gofmt -w <changed-go-files>
go test -race ./...
./integration/vertical-slice.sh
git diff --check
```

The integration script MUST refuse to run unless the resolved server ID, name
and labels identify the disposable Ship proof server. It MUST never print or
persist private keys, bearer tokens or secret values.

## Explicitly out of scope

- Version URLs, Basic Auth and wildcard DNS-01
- multiple processes, worker cutover and command healthchecks
- retained-parent rollback, reboot reconcile, retention and orphan reaping
- Resources, idmapped mounts, secrets, backup and restore
- Member/Credential management beyond one bootstrapped proof identity
- domain-management commands, redirects and multiple Routes
- `box setup`, configuration editing, uninstall and upgrade
- logs/ps/export and the rest of the final command language
- statics, release hooks, App bindings, gradual traffic and multi-box behavior

If the exit test appears to require one of these, stop and report the leaked
boundary instead of pulling the feature into this packet.

## Work — all items completed

Every Work item above shipped; the exit test is the evidence. (Checkboxes left
as authored; this line records completion.)

## NEXT

Classified findings from the passing slice. None are data-loss or
serves-error; none block.

- Warm parent containers accumulate across deploys (retention and orphan
  reaping are deliberately the recovery packet's scope, SPEC §18 slice 2).
- The post-activation serving watch accepts any 200–399 from local Caddy on
  :80; strengthen to follow the routed target when rollback arrives.
- The protocol response carries one merged result struct, so unrelated
  zero-valued fields appear in JSON output; split into per-action results in
  a later packet.
- `_bootstrap` and the client's explicit --target/--known-hosts/--identity
  flags are documented slice stand-ins for `member add` and the box registry.
- The fixture app's PID 1 ignores SIGTERM, so every container stop waits the
  10s kill timeout; harmless, but slows harness runs.
- The git-native state-engine alternative was assessed and its document
  removed (57bc116); if it ever returns, the narrow P8 git-ref power-cut
  proof goes first.
