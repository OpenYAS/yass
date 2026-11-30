# YASS — Yandex Station SDK

**YASS** is an independent Go SDK for building apps, services and
extensions that use the hardware of Yandex Station smart speakers
(Lite 1/2, Mini 1/2/3, Midi, Max, Station 3 and generic Linux hosts).

YASS gives your application one stable API for LED rings, buttons,
audio, displays and system metrics — on the device itself, without any
additional server or cloud account.

> [!Warning]
> Achtung, Vibecode!!
>
> The initial version of the project was created with the help of AI. Moving forward, I plan to gradually take over the development myself.

> **Disclaimer.** YASS is an independent community project. It is not an
> official Yandex SDK and is not affiliated with, endorsed by, or
> connected to Yandex. Yandex Station is a trademark of its respective
> owner. Hardware interoperability was researched on devices owned by
> the contributors.

## Projects using YASS

**OpenQuasar** is an independent voice and device-control platform that uses YASS for hardware access.

Add the SDK with `go get github.com/OpenYAS/yass@v0.3.0-alpha.1`.

## Features

- **Single hardware API** (`pkg/hal`): LED (colors, named states,
  `.led` animations, per-pixel addressable LEDs via `hal.AddressableLED`),
  buttons/switches, audio (volume, mute, playback, capture, raw multichannel
  and AEC reference via `hal.MultichannelAudioController`), clock displays,
  system stats — behind one `hal.StationHAL` interface.
- **Model profiles** (internal, bundled): Lite 1/2, Mini 1/2/3/3 Pro, Midi,
  Max, Station 3, plus generic for desktops/CI/emulators.
- **Station Lite completeness**: 3-LED addressable ring via sysfs, 4-mic
  48 kHz raw capture, 6-ch AEC reference stream via ALSA `multi_capture`,
  mono 16 kHz decimated capture, touch button & mic switch evdev.
- **Autonomous LED animations** (`pkg/led`): pure Go generators for breathing,
  pulse, rotating spinner, volume meter, and state animations without requiring
  the vendor `led_util` binary.
- **Capability discovery** (`pkg/capability`): descriptors report
  implemented paths such as `led.rgb`, `audio.capture`, `display.text`, plus
  reported topology. They are not runtime hardware probes or certification;
  check runtime availability via `Display().IsAvailable()`, `RGBAvailable()`,
  `CaptureAvailable()`, and `IsMuted() != hal.ErrUnsupported`.
- **SDK as a library**: open the HAL in-process (`yass.Open` / `yass.OpenContext`)
  — no daemon required.
- **`yassd` daemon**: local HTTP-over-UNIX-socket API with token
  permissions, event streaming, external app supervision, mock mode.
- **Event bus** (`pkg/events`) and **input hub** (`pkg/input`): fan-out
  with overflow disconnect — slow subscribers never block hardware.
- **Plugins** (`pkg/plugin`): trusted in-process Go extensions with
  deterministic init, rollback on failed start and event subscription.
- **External apps**: manifests with per-app tokens and permissions,
  crash restart with backoff (any language — apps speak the HTTP API).
- **Mock mode**: full development loop without a physical station.

## What YASS does NOT do

- No cloud connectivity, no voice-assistant logic, no media services.
  YASS only exposes local hardware.
- No package manager / app store. Manifests are files you place on the
  device yourself (see `docs/PLUGIN_API.md`).
- Not all hardware of all models is supported yet — see
  [docs/DRIVERS.md](docs/DRIVERS.md) for the honest per-model matrix.
- The LED pattern grammar and some firmware interfaces are products of
  interoperability research; details in `docs/DRIVERS.md`.

## Requirements

- Go 1.23 or newer to build (no external Go dependencies at all).
- Target: Linux (arm32, arm64, amd64) on the station itself, or any OS
  for in-process development in mock mode. UNIX-socket IPC needs OS
  support; a skipped IPC test on a host is not a successful IPC test.

## Build

```bash
make build          # ./bin/yassd
make test           # unit + integration tests
go build ./cmd/yassd
```

Details, cross-compilation and module renaming: [docs/BUILDING.md](docs/BUILDING.md).

## Quick start (mock mode, no hardware)

Run the daemon:

```bash
go run ./cmd/yassd -mock -socket /tmp/yassd.sock
# socket: /tmp/yassd.sock
# token (keep local): <random hex>
```

Talk to it (any HTTP client; `curl --unix-socket` works):

```bash
TOKEN=<token from stdout>

curl --unix-socket /tmp/yassd.sock http://unix/v1/device
curl --unix-socket /tmp/yassd.sock -X POST http://unix/v1/led/rgb \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"r":100,"g":50,"b":255}'
curl --unix-socket /tmp/yassd.sock http://unix/v1/audio/volume
```

Or use it as a Go library:

```go
inst, err := yass.Open(yass.Options{Mock: true})
if err != nil { ... }
defer inst.Close()

if inst.Has(capability.FeatureLEDRGB) {
    _ = inst.HAL().LED().SetRGB(100, 50, 255)
}
```

Runnable examples: [examples/](examples) — `device-info`,
`audio-display`, `led-animation`, `input-events`, `state-info`, `ipc-monitor`. All of them run in
mock mode by default and report unsupported features instead of crashing.

## On a real station

```bash
GOARM=7 GOARCH=arm GOOS=linux go build -o yassd ./cmd/yassd
# copy to the device, then:
./yassd                # auto-detects the model
./yassd -model station-lite    # force a model
```

The daemon binds `0.0.0.0` never — there is no TCP listener. The UNIX
socket is created with `0600` and local authentication; see
[docs/SECURITY.md](docs/SECURITY.md).

Identity matters: **Max = `yandexstation_2` / `yandexmax`, not Station 1**.
`yandexstation` / `station-1` (Station 1) and `chiron` (Duo Max) remain
unsupported; `yandexmidi` / `station-2` (Station 2) is separate from
`cucumber` (`station-midi`) and has a firmware-derived driver (**NOT VERIFIED
(HW)**), while `pickle` (Mini 3 Pro) has a minimal audio/amp-mute profile only. Recognized unknown variants stop
auto-detection rather than selecting an older profile. Shared
`AML-AUGESOUND` alone does not identify Lite. See [drivers](docs/DRIVERS.md).

Automated tests use mock/synthetic inputs and do not certify hardware.
**CONFIRMED** on physical Station Lite 1 for the scenarios recorded in the [hardware notes](docs/hardware/station-lite.md). Ten physical transitions on the updated build are **NOT VERIFIED**.
Community reports are a research basis, not YASS device-test results:
[validation status](docs/DRIVERS.md#tested-devices).

## SDK structure

```
yass/
├── yass.go              # library facade: Open / OpenMock / Instance
├── cmd/yassd/           # the daemon
├── pkg/                 # public SDK surface
│   ├── hal/             # hardware contracts + mock
│   ├── capability/      # feature vocabulary + device descriptor
│   ├── device/          # known models, detection helpers
│   ├── led/             # .led parser, animator, state colors
│   ├── audio/           # PCM formats, chimes, volume helper
│   ├── input/           # input fan-out hub
│   ├── events/          # publish/subscribe bus
│   ├── system/          # /proc metrics
│   ├── plugin/          # in-process plugin manager
│   └── ipc/             # gateway server + Go client
├── internal/            # not importable by third parties
│   ├── drivers/         # one subpackage per model + shared plumbing
│   │   ├── lite/        # Station Lite driver (station, LED, input, PDM)
│   │   ├── plum/        # Station Lite 2 driver (community spec)
│   │   ├── mini/        # Station Mini 1/2 driver
│   │   ├── bergamot/    # Station Mini 3 driver (touch EV_KEY)
│   │   ├── midi/        # Station Midi driver (ledfb trigger protocol)
│   │   ├── max/         # Station Max driver
│   │   ├── orion/       # Station 3 driver (36-px ring, mroute mic picker)
│   │   ├── mango/       # Station Street driver (playback, mute, battery telemetry)
│   │   ├── pickle/      # Station Mini 3 Pro driver (minimal playback/amp-mute)
│   │   ├── station2/    # Station 2 driver (yandexmidi, DT compat, fb0, 7ch AEC)
│   │   ├── generic/     # generic host/emulator driver
│   │   ├── register.go  # RegisterAll wiring for the daemon
│   │   └── internal/    # shared plumbing: alsa, evdev, common (drivers-only)
│   ├── platform/        # driver contracts, registry, detection, HAL adapter
│   ├── process/         # owned child processes
│   └── runtime/         # daemon wiring + app supervisor
├── examples/            # device-info, led-animation, input-events
├── tests/               # end-to-end daemon tests
└── docs/                # architecture, drivers, plugin API, security, building
```

Layering: applications → `pkg/*` only. Drivers implement public
interfaces but are hidden behind `internal/`. The IPC gateway never
contains model names — model knowledge lives in `internal/drivers`.

## Documentation

Russian translation: [README.ru.md](README.ru.md) и [docs/ru/](docs/ru).

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — components and data flow
- [docs/DRIVERS.md](docs/DRIVERS.md) — per-model support matrix, hardware paths, tested devices
- [docs/PLUGIN_API.md](docs/PLUGIN_API.md) — writing apps in any language, manifests, permissions
- [docs/SECURITY.md](docs/SECURITY.md) — threat model, tokens, socket permissions
- [docs/BUILDING.md](docs/BUILDING.md) — build, cross-compile, publish

## License

YASS is licensed under the [Apache License 2.0](LICENSE) (SPDX: Apache-2.0).
[NOTICE](NOTICE) and the [third-party notices](THIRD_PARTY_NOTICES.md) preserve
the original attribution and previously granted MIT rights. See the
[contribution guidelines](CONTRIBUTING.md). YASS is self-contained and
independent of Yandex.
