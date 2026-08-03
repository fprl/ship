# Current packet: one App, one process, one Route

**Status:** READY. This packet is written but implementation has not started.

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

## NEXT

Empty. Findings enter here only after classification. The next product packet is
not planned until this slice passes or a stop rule reports why it cannot.
