# Changelog

All notable changes to the **YASS (Yandex Station SDK)** project are documented in this file.
YASS maintains an independent release version (separate from OpenQuasar's `1.0.0-rc.1`).

## [0.3.0-alpha.1] — 2026-11-30

### Added
- Canonical Go module path `github.com/OpenYAS/yass`.
- Apache-2.0 licensing for the SDK distribution, with the original MIT text and attribution retained.
- Dedicated `VERSION`, `CHANGELOG.md`, and `docs/VERSIONING.md` defining SemVer and public API (`pkg/hal`, `pkg/capability`, `pkg/ipc`) compatibility rules.
- `pkg/version` package (`version.SDK`, `version.CapabilityAPI`, `version.IPCProtocol`, `version.Info`) and `yass.BuildVersionInfo()`.
- IPC endpoint `GET /v1/version` returning `ipc.GatewayInfo` (`sdk_version`, `capability_api_version`, `ipc_protocol_version`, `model`, `platform`).
- `ipc.Client` helpers: `Version(ctx)`, `Ping(ctx)`, and `HasFeature(ctx, feature)`.
- Standalone `examples/ipc-monitor` example demonstrating in-process mock `yassd` IPC gateway + client inspection.
- The standalone Git tag and the `VERSION` file identify the SDK release.

## [0.2.0] — 2026-11-28

### Added & Fixed
- Verified speaker mute readback (`hal.MuteState`, `hal.ErrMuteUnverified`, `hal.MuteMode*`) and Station Lite software `Master` fallback.
- Safe hardware microphone gain readback (`hal.MicGainStatus`, `MicrophoneGainStatusController`).
- Structured display geometry (`hal.DisplayInfo`, `GET /v1/display/info`), audio state/format descriptors (`GET /v1/audio/state`, `GET /v1/audio/formats`), and gated `GET /v1/audio/capture`.
- BlueALSA / `KernelPCM` drainage hardening and `examples/state-info`.

## [0.1.0] — 2026-11-22

### Added
- Initial standalone YASS snapshot: `hal`, `capability`, `device`, `led`, `audio`, `input`, `events`, `plugin`, `ipc`, `yassd`, and mock HAL.
