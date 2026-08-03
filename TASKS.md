# Current packet: prove the foundation

**Cause:** Ship's architecture depends on seven host mechanisms that have not been demonstrated together on the target Linux environment. This is missing evidence, not a known state-model defect.

**Exit test:** Every row in `proofs/README.md` is `PASS` or `FALLBACK`, links to non-secret evidence, and states the resulting implementation decision. Any `MODEL FAILURE` stops the packet.

## Work

- [x] Provision a clean disposable Hetzner proof server and record the environment.
- [x] Resolve P1–P7 as defined in `proofs/README.md`; P3 takes the documented no-Version-URLs fallback until wildcard integration passes.
- [x] Apply each failed or deferred mechanism's named fallback, or stop on a model failure.
- [ ] Promote the proven decisions into `docs/SPEC.md`.
- [ ] Replace this packet with the one-App vertical-slice packet.

No product implementation starts inside this packet.
