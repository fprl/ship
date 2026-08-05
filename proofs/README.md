# Ship foundation proofs

These are disposable experiments, not an early implementation. They answer whether the Linux primitives underneath Ship work before any product Go code makes them expensive to change.

This directory is the only narrative record for the suite. Put reusable fixtures beside this file and raw, non-secret evidence under `proofs/evidence/P1/` through `P7/`.

## Machine and authority

- The local machine has an authenticated Hetzner CLI and working SSH keys.
- Create or rebuild a disposable server specifically for Ship. Give it an unmistakable name and label.
- Resolve and verify its exact ID before rebuilding, power-cycling or deleting it. Never touch unrelated Hetzner resources.
- Start from a clean supported Linux image. Record the image, architecture, kernel, filesystem, systemd, sshd, Podman and Caddy versions.
- P3's wildcard half additionally requires a test domain and DNS API credential. Never write the credential to evidence or Git.
- Keep provider-console or other break-glass access available during P6.

Shell scripts, Containerfiles, Caddy configuration, systemd units, Python fixtures and Git plumbing are allowed. Product Go code is not.

## Evidence and outcomes

For each proof, preserve enough material for another agent to reproduce it:

```text
proofs/evidence/P1/
  environment.txt   # relevant versions and host facts
  commands.sh        # exact reproducible commands, no credentials
  output.log         # raw output with secrets removed
  result.txt         # PASS, FALLBACK or MODEL FAILURE, plus the reason
```

Use exactly one outcome:

- `PASS` — the proposed mechanism met the exit condition.
- `FALLBACK` — the proposal failed, but the documented fallback met the same product requirement.
- `MODEL FAILURE` — neither mechanism preserves the architecture's invariant. Stop; do not invent recovery machinery.

| Proof | Status | Evidence | Resulting decision |
|---|---|---|---|
| P1 · fan-out | PASS | [evidence/P1](evidence/P1/) | One immutable digest can run independent web and worker containers; only the worker's failure restart counter changes. |
| P2 · idmap | PASS | [evidence/P2](evidence/P2/) | `--userns=auto` plus receiver-specific `idmap` bind mounts shared one Resource across four containers, while unrelated App data stayed unreachable; retain idmap and require subuid/subgid ranges. |
| P3 · edge | FALLBACK (routing PASS; wildcard deferred) | [P3 evidence](evidence/P3/) | Replace Caddy's complete HTTP projection with one ACID `POST /config/apps/http` under the edge lock; random loopback targets switch without route loss. Until DNS-01 or an operator wildcard is proven, Version URLs remain disabled while production domains continue normally. |
| P4 · boot | PASS | [evidence/P4](evidence/P4/) | One fixed barrier reads durable `current`, removes stale executions, starts/recreates only the selected Version, regenerates routes, and is a required predecessor of Podman restart and Caddy; missing authority fails closed. |
| P5 · job | PASS | [`evidence/P5/`](evidence/P5/) | Launch by stable operation/unit ID; persist one terminal result before exit; reconnect reads that result and the surviving journal. |
| P6 · gateway | PASS | [evidence/P6](evidence/P6/) | A root-owned `restrict,command=` product key reaches only the gateway: PTY, rc, subsystems and forwarding fail closed; atomic key rotation leaves the human break-glass key untouched. |
| P7 · transfer | PASS | [evidence/P7](evidence/P7/) | Derive the root `.dockerignore`-filtered list before build, add the mandatory Dockerfile/control files, transfer through a temporary Git index, and reconstruct with `checkout-index`; the remote build equals the local builder oracle and repeat packs are incremental. |
| P8 · sqlite-idmap | PASS | [evidence/P8](evidence/P8/) | WAL-mode SQLite is safe on receiver-specific idmapped mounts under `--userns=auto`: cross-grantee locking, SIGKILL-recreation recovery, three hard power cuts with acked-commit durability, and consistent `VACUUM INTO` under load all held. Corollary: container stdout is not durable across reboots; commit state must never rely on container logs. Slice 4's SQLite Resource proceeds on this shape. |
| P9 · receive-pack | PASS | [evidence/P9](evidence/P9/) | Commit-only source transfer rides forced-command `git receive-pack` into per-App bare repos: the allowlist denies `git-upload-pack`, shell, foreign Apps and traversal; a landed ref stays inert until an explicit build request, whose retry is idempotent and whose detached unit publishes a terminal result after the client is gone; a 300-commit/45 MB first push cost 11 MB and 6 s, the next 322 KB; mid-push SIGKILL and a mid-push power cut left no ref and no quarantine residue; concurrent pushes and `receive.maxInputSize` behaved. **Required box config:** per-App repos set `core.fsync=objects,derived-metadata,reference` and `core.fsyncMethod=fsync` — with git 2.43 defaults a power cut after an ACKED push left empty loose objects and an unresolvable commit while the ref survived, so a ref alone is not a durable receipt. Shallow-push behaviour remains unproven (see the caveat in `result.txt`): the client refuses shallow repositories itself. The published byte figures were retracted in review (they parsed git's transfer rate); P9b re-measured them. |
| P9b · ref policy | PASS | [evidence/P9b](evidence/P9b/) | Closes what P9 left unproven. A stateless ~20-line `pre-receive` validator plus `receive.denyDeletes` / `denyNonFastForwards` permits exactly one CREATE of `refs/ship/upload/<request-id>`: foreign namespaces, tags, update, force-update, delete, malformed and nested IDs, and multi-ref pushes are all denied with refs unchanged and no quarantine residue, so upload refs are immutable in the mechanism rather than by convention. The build request binds request ID to commit — an unknown ID and an existing-but-unbound commit are both refused, because object existence is not authority. Retention needs one mapping (Version → source request ID): pruning unreferenced upload refs then `git gc --prune=now` left the retained ref and commit intact and reclaimed orphan objects. Incrementality measured server-side in bytes with `receive.unpackLimit=1`: **16,793,278-byte first import, 775-byte one-line follow-up (0.005%)**. |

## P1 · One image, independent processes

**Question:** Can one immutable image digest run a web process and a worker as independent containers using direct Podman calls?

Build one tiny image. Start `web` with the image command and `worker` from the same digest with an overridden command. Give each its own restart policy and logs. Record image digests, container IDs, PID 1, cgroups and log streams. Cause the worker's PID 1 to exit non-zero from inside the container; do not use a normal operator stop.

**Exit:** Only the worker restarts. The web container, route target and logs are uninterrupted; the two containers still report the same image digest.

**Fallback:** None. This is required OCI behavior. Failure means the test or the process model is wrong.

## P2 · Shared Resources under user namespaces

**Question:** Can containers with different `--userns=auto` mappings safely share one host-backed Resource through idmapped mounts?

Create separate containers for web and worker, then containers representing two different Apps. Grant them one shared Resource through receiver-specific idmapped mounts. Exercise create, read, append, rename and delete from every granted container. Restart them and repeat. Mount unrelated App data separately and attempt access from every ungranted container. Record host and container UID/GID views before and after restart.

**Exit:** Every granted process reads and writes the intended paths, no ungranted process reaches unrelated App data, and ownership remains usable after recreation.

**Fallback:** Use one fixed service UID/GID and record the reduced filesystem-isolation guarantee.

## P3 · Loopback routing and wildcard TLS

**Question:** Can host Caddy safely route to observed loopback ports, atomically switch production, preserve other Apps' routes, and serve Version URLs from one DNS-01 wildcard?

Run multiple HTTP fixtures behind Podman-published random `127.0.0.1` ports and discover those ports from Podman rather than persisting assumptions. Generate complete aggregate Caddy JSON from fixture records. Repeatedly load valid and invalid candidate configurations while independently changing another App. Serialize the short aggregate load with one edge lock. Verify responses identify the selected target throughout.

Using a delegated test subdomain and the correct Caddy DNS provider module, issue and renew one wildcard covering the box domain. Create several Version URLs and verify they do not trigger per-name issuance.

**Exit:** A failed candidate or invalid load never receives production traffic; a successful switch is atomic from the client's view; no concurrent App route disappears; wildcard issuance and renewal work without Version-specific certificates.

**Fallback:** Use explicit host ports from a box-managed range for routing. For TLS, use an operator-supplied wildcard; without either wildcard path, Version URLs remain unavailable while production custom domains continue to work.

## P4 · Boot barrier and power cuts

**Question:** Can one fixed boot barrier prevent stale workers from starting and reconcile the machine to the single committed Deployment?

Model the deploy as a small shell procedure with immutable Version records, one atomic `current` ref and disposable containers. Insert externally observable gates before and after each step. From the local machine, hard-power-cycle the server at every gate. On boot, run the proposed fixed barrier and shell reconciler. Test the chosen interaction with `podman-restart.service`, including a selected worker, stopped parent worker, routed parent and inert failed candidate.

**Exit:** Every power cut boots to exactly the Version named by `current`, or to one explicitly named degraded state. No stale worker consumes and no failed candidate becomes routable.

**Fallback:** Disable automatic Podman restart. The boot reconciler creates only the containers required by the committed Deployment.

## P5 · Deploy survival after SSH loss

**Question:** Does a transient systemd deploy job survive the initiating SSH session and remain observable?

From SSH, launch a transient unit that writes phase markers, waits long enough to disconnect, and records a durable result. Drop the connection abruptly. Reconnect independently, follow the journal and inspect the result. Repeat across success, command failure and client reconnection during the job.

**Exit:** SSH loss never kills or duplicates the job. Reconnection shows the complete journal and exactly one durable terminal result.

**Fallback:** A tiny spool runner may execute queued operations, but it must remain non-resident between operations.

## P6 · Forced-command privilege boundary

**Question:** Does the exact effective sshd configuration restrict product keys to the root-owned Ship gateway without weakening human break-glass access?

Use a dedicated proof key in `/etc/ship/authorized_keys` with `restrict,command="ship _gateway <id>"`, initially pointing to a harmless shell fixture. Test the effective configuration with `sshd -T`. Attempt an arbitrary command, interactive shell, PTY, local/remote/agent forwarding, subsystem and rc-file execution. Atomically rewrite and rotate the product key file while concurrent connections are attempted. Separately verify the ordinary human key still works.

**Exit:** Product keys can reach only the gateway envelope; every escape attempt fails; atomic rewrites never lock out both product and break-glass access.

**Fallback:** Use an unprivileged SSH user with one exact-path `NOPASSWD` sudoers entry for the root gateway.

## P7 · Exact incremental source transfer

**Question:** Can Ship transfer the actual `.dockerignore`-filtered working tree as Git objects, including dirty and untracked files, while remaining incremental?

Create a fixture repository containing tracked modifications, deletions, executable-bit changes, symlinks, untracked files, ignored files and nested `.dockerignore` patterns. Use the local container builder as the build-context oracle. From the explicit filtered file list, populate a temporary Git index with plumbing commands (`git update-index`, never `git add`), write its tree and transfer only missing objects to the box. Reconstruct the tree there and compare names, bytes, modes and symlink targets against the builder-visible context. Modify one file and repeat while recording transferred bytes and objects.

**Exit:** Local build context and box reconstruction are identical; ignored files never ship; dirty and untracked inputs do; the second transfer sends only the changed objects.

**Fallback:** Send a compressed tar of the exact same filtered build context through the same forced-command gateway.

## P9 · Commit-only source transfer over receive-pack

**Question:** Can Ship accept committed source as a standard `git push`
through the forced-command gateway — authorization decided before any pack
bytes, quarantine leaving no residue on failure, incremental repeats — with
an inert push/build handoff (ref = source uploaded; a separate build request
= durability begins) that survives client death at every boundary?

Create a per-App bare repository behind the forced command with a strict
verb allowlist. From a realistically aged fixture repository, push HEAD to
an upload ref keyed for idempotent retry. Exercise: `git-upload-pack` and
every non-allowlisted verb denied (an allowed upload-pack is read access to
deployed source); client SIGKILL mid-push (no accepted ref, no object
residue); completed push plus client death before the build request (inert
ref, retry creates exactly one operation); client death after the build
request (terminal result still published); second push incremental with
bytes measured; first-push full-history cost measured; two concurrent
pushes to one App; `receive.maxInputSize` enforced; SHA-256 and shallow
clones failing with clear errors; power cuts at the ref-update and
operation-create boundaries.

**Exit:** every scenario above holds on the disposable proof server with
evidence frozen under `proofs/evidence/P9/`.

**Outcome:** PASS on the second run. The first run failed exactly one
scenario and produced the proof's most valuable finding: git's default
object durability. Recorded in the table row above and in §19.

**Fallback:** committed `git archive HEAD` streamed as an envelope body
through the same gateway — still commit-only, losing only incrementality
(CapRover's transport shape). Take it, and record FALLBACK, the moment the
fixture starts growing hooks, recovery branches or ref state machines:
proofs are cheaper than converters.

## When the suite closes

All seven rows must be `PASS` or `FALLBACK`. Fold the resulting mechanisms into `docs/SPEC.md`, keep this evidence frozen, and replace `TASKS.md` with the one-App / one-process / one-route vertical slice. Do not carry proof fixtures into production packages merely because they already exist.
