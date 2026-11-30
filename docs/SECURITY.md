# Security

> Translated: [docs/ru/SECURITY.md](ru/SECURITY.md) (Russian).

YASS is a local device SDK. It deliberately exposes no network
listeners. This document describes the trust model, the protections
implemented today, and the known limits.

## Trust model

- The device owner is trusted. YASS assumes the person who can place
  binaries on the station controls it.
- Tokens provide least-privilege **IPC requests**, not an OS security
  boundary. Supervised apps run with the daemon's UID and inherit its
  environment. Same-UID processes may access files, secrets and hardware
  directly if OS permissions allow; treat such executables as trusted
  unless you supply independent OS isolation.
- The network is **not** trusted. There is no TCP listener; nothing in
  YASS accepts remote connections.

## Implemented protections

1. **No TCP.** The API is HTTP over a UNIX domain socket only. A socket
   is reachable solely by processes on the device.
2. **Socket permissions.** The socket is created with mode `0600`, so
   only the daemon's user can connect. Run yassd under a dedicated
   user when other local users must not reach the API.
3. **Socket ownership.** The daemon atomically reserves its socket before
   hardware Init and refuses existing paths; it never silently replaces
   one. This prevents duplicate startup on that path, not other socket
   paths or direct access by stock firmware/other processes. Close removes
   only the socket path it still owns.
4. **Token authentication.** Mutating endpoints require
   `Authorization: Bearer <token>` with constant-time comparison.
   - the **master token** (printed once at startup, or `-token`) grants
     everything;
   - **application tokens** are generated per app at start and grant
     only the manifest permissions; they are revoked when the app stops.
5. **Permission separation.** `led.write`, `audio.write`,
   `display.write` and `events.subscribe` are independent grants. A
   token for LED control cannot touch the mixer.
6. **Input hardening on the API.**
   - request bodies are size-limited (4 KiB normally, 256 KiB for
     pattern data);
   - JSON is decoded strictly: unknown fields rejected, exactly one
     object per body;
   - value ranges checked before touching hardware;
   - `.led` pattern parsing is bounded (max bytes, frames, colors) — a
     hostile pattern cannot exhaust memory;
   - event streams are capped (8 concurrent).
7. **Process ownership.** External processes (`aplay`, `led_util`) are
   started and reaped through one owner; a wedged playback cannot
   accumulate zombies or block the next request. Playback runs are
   additionally bounded by the expected audio duration.
8. **No secret material in the repo.** No tokens, keys or captured
   credentials exist in the code base.

## Known limits (read before deploying)

- **No per-endpoint rate limiting.** A local process with a valid token
  can spam the LED as fast as the socket allows. Sustained abuse can
  degrade the hardware experience (that is also true for any local
  process with socket access, since read endpoints are unauthenticated
  by design).
- **Read endpoints are open to socket holders.** Device identity and
  system stats do not require a token. This is intentional for
  observability; tighten the daemon user if it matters to you.
- **No code signing of apps.** Manifests are plain files; the daemon
  starts whatever binary they name. If an attacker can write your apps
  directory, YASS permissions will not save you.
- **No OS sandbox.** A malicious in-process plugin has full privileges;
  supervised external apps also share the UID and inherited environment.
  Process separation is not adequate isolation for untrusted code. Use
  separate OS identities/containers and restrict inherited secrets yourself.
- **Revocation is not stream termination.** Revoking an application token
  rejects new requests, but an already-authorized event stream remains
  active until disconnect or gateway shutdown.
- **Bounded shutdown, not guaranteed graceful completion.** The gateway
  cancels streams/inline animations, waits at most two seconds for graceful
  HTTP shutdown and then force-closes connections. Slow event-stream writers
  have refreshed per-write deadlines; no whole-response timeout is imposed
  by the streaming Go client.
- **No audit log.** Token use is not journaled.
- **Not an official SDK.** Firmware behavior (`.led` grammar, sysfs
  node names, button codes) was recovered by interoperability research
  and may differ across firmware versions.

## Deployment recommendations

1. Run yassd as a non-root user with access only to the hardware nodes
   it needs.
2. Keep the master token off shared logs: it is printed once to stdout
   at first start or supplied via `-token`.
3. Give external apps the minimal permission set; never ship apps with
   more than they use.
4. If multi-user access matters, add OS-level protection around the
   socket directory (group permissions) in addition to `0600`.
5. Keep yassd off any port-forwarding or container network exposure —
   it has no authentication layer designed for remote use.
