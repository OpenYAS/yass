# YASS Versioning & Compatibility Policy

YASS (`module github.com/OpenYAS/yass`) uses Semantic Versioning (`MAJOR.MINOR.PATCH[-prerelease]`) stored in [`VERSION`](../VERSION) and exported by [`yass.Version`](../yass.go) (`version.SDK`).

> Build and tag releases from this repository. Use `git archive --format=zip --output=YASS-v0.3.0-alpha.1-source.zip v0.3.0-alpha.1` for the versioned source archive.

## Version Streams

| Component | Identifier | Current Value | Policy |
|---|---|---|---|
| **YASS SDK** | `yass.Version` / `version.SDK` | `0.3.0-alpha.1` | SemVer for `yass` module & `cmd/yassd` |
| **Capability Vocabulary** | `capability.APIVersion` | `1.0` | Incremented only on incompatible renames/semantics changes of `capability.Feature*` constants |
| **IPC HTTP/UNIX API** | `ipc.ProtocolVersion` | `1.1` | Minor bump for additive endpoints (`/v1/version`, `/v1/audio/state`, ...); Major bump (e.g. `/v2/`) for breaking payload/route changes |

## Compatibility Guarantees (before `1.0.0`)

1. **Public Go packages (`yass`, `yass/pkg/*`)**:
   - Existing `hal.StationHAL`, `hal.AudioController`, `hal.LedController`, `hal.InputController`, `hal.DisplayController`, and `hal.SystemController` method signatures remain stable within a `0.MINOR.x` series.
   - New hardware capabilities are added exclusively as **optional extension interfaces** (e.g., `AudioStateController`, `MuteStatusController`, `DisplayInfoController`, `InputInfoController`), so existing drivers and mocks continue to compile without changes.
2. **External IPC (`pkg/ipc` & `yassd`)**:
   - All `1.x` routes preserve request/response JSON compatibility; additive JSON fields must use `omitempty` or safe defaults.
   - Clients can query `GET /v1/version` (read-only) to inspect `sdk_version`, `capability_api_version`, and `ipc_protocol_version` before relying on optional endpoints.
3. **Internal packages (`internal/*`)**:
   - All hardware drivers (`internal/drivers/*`) and platform probes remain internal and are **not** part of the public compatibility contract.

The standalone SDK and the pinned OpenQuasar copy are distributed under [Apache-2.0](../LICENSE). See [NOTICE](../NOTICE) and [previous MIT terms](../LICENSE-MIT).
