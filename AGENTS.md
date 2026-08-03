# Ship

Deployment for humans and agents. Ship starts with one powerful Linux box, but the App / Version / Deployment / Resource model does not trap it there.

## Read first

- `docs/ARCHITECTURE.html` — the reviewed product and implementation model.
- `proofs/README.md` — the only home for the seven pre-implementation proofs and their results.
- `TASKS.md` — the current work packet and exit test.

## Status

Proof phase. There is deliberately no product implementation yet.

## Rules

- Do not write product Go code until P1–P7 are closed.
- Proof mechanisms with disposable shell, Containerfiles, Caddy JSON, systemd units and fixtures.
- Record commands, raw output, versions and conclusions. Never record credentials.
- A failed proposed mechanism takes its documented fallback. Do not patch around it.
- A model failure stops the work and reports the bad state before changing the architecture.
- Keep proof planning and results in `proofs/README.md`; other documents point there instead of restating it.
- After all proofs close, promote the settled contract into `docs/SPEC.md` and start the first vertical slice.

## Test-machine authority

The local machine has an authenticated Hetzner CLI and working SSH keys. Agents are authorized to create, rebuild, power-cycle and delete the disposable Ship proof server.

Before any destructive cloud action, resolve the exact server ID and verify that it is the Ship proof server. Never modify another server, network, volume, DNS zone or project resource. Prefer a fresh server for the suite and record its image, kernel, filesystem and tool versions.

