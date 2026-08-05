# Image GC — design only

Status: designed 2026-08-05, deliberately not implemented. v0 accumulates
images (SPEC §19, packet 2: automatic OCI image removal left v0 after the
per-App reference proof was shown to be a data-loss shape). This document
is the shape a future packet implements when disk pressure justifies it.

## Why the v0 attempt was wrong

Images are content-addressed and shared: two Apps that build identical
content hold one image. Any per-App "unreferenced" proof against box-wide
storage can delete an image another App's retained Version still needs.
Reference proofs must therefore be box-wide or not exist.

## The mechanism

One explicit operation, `ship gc` (operator command; optionally a timer
unit later), never part of deploy and never part of reconcile — the
packet-2 rule stands: repair never reaps, and deploy stays fast.

1. Take a new box-wide `locks/images` lock. Version publication takes the
   same lock for its adopt step, so a Version cannot be published against
   an image the sweep is deciding about.
2. Mark: walk every App's retained Version records and collect their
   image digests; add every digest referenced by any existing container
   (any state); add every image younger than a grace window (default
   1h) — a crash between build and publication leaves an image whose
   Version is about to exist.
3. Sweep: remove images in none of those sets, one `podman rmi` per
   digest, tolerating disappearance races by report. Podman's own layer
   refcounting protects shared base layers.
4. Report: removed digests, reclaimed bytes, and every skip with its
   reason, as a normal operation result. A partial failure removes what
   it proved and reports the rest; it never retries destructively.

## Lock order

App locks are never held with `locks/images`. Publication takes
`locks/images` only around the final adopt-and-record step, after the
build. GC takes only `locks/images`. This keeps the existing App → edge
order intact and adds one leaf lock.

## Explicitly out

- Registry interaction of any kind.
- Cross-box anything.
- Automatic scheduling by default: the timer is an operator opt-in,
  because a GC that surprises an operator during an incident is worse
  than disk pressure.

## Cost estimate

100–150 production lines plus tests, one new lock file, no new records.
