# YASS Architecture

> Translated: [docs/ru/ARCHITECTURE.md](ru/ARCHITECTURE.md) (Russian).

This document describes how YASS is structured, why the layers exist,
and how data flows from an application to the hardware.

## Layering

```
┌────────────────────────────────────────────────────────────┐
│ applications / plugins (any language)                      │
│   in-process Go     │  external processes                  │
│   yass.Instance,    │  HTTP over UNIX socket               │
│   plugin.Plugin     │  (pkg/ipc client / plain HTTP)       │
├─────────────────────┼──────────────────────────────────────┤
│             public SDK surface (pkg/*)                     │
│  hal  capability  device  led  audio  input  events        │
│  system  plugin  ipc                                       │
├────────────────────────────────────────────────────────────┤
│             internal integration layer                     │
│  platform (driver contracts, registry, detection,          │
│            HAL adapter)                                    │
│  drivers (lite, plum, mini, bergamot, midi, max, orion,   │
│           generic)                                        │
│  process  (owned child processes)                          │
│  runtime  (daemon wiring, app supervisor)                  │
├────────────────────────────────────────────────────────────┤
│  Linux kernel interfaces: sysfs LEDs, /dev/input/event*,   │
│  ALSA (amixer/aplay/arecord), /proc                        │
└────────────────────────────────────────────────────────────┘
```

Rules that keep the layering honest:

1. **Applications only import `pkg/*` (and the root `yass` package).**
   `internal/*` is invisible outside the module by construction.
2. **The IPC gateway contains no model names.** Model-specific knowledge
   (sysfs node names, firmware paths, button codes) lives only in
   `internal/drivers/<model>.go`.
3. **Capabilities are never invented.** A driver lists a feature in its
   `capability.Device` only if that code path is actually implemented
   for the profile. A descriptor is not a runtime probe or proof of
   physical-device validation. Missing hardware can still be unavailable.

## Core contracts (`pkg/hal`)

`hal.StationHAL` is the single facade over one device:

- `Audio() AudioController` — volume, mute, PCM/WAV playback, capture,
  feedback chimes.
- `LED() LedController` — `SetRGB`, named states (`listening`, ...),
  firmware patterns and data-driven `.led` animations.
- `Input() InputController` — button/switch events on one channel.
- `Display() DisplayController` — text displays (clock/matrix).
- `System() SystemController` — identity and `/proc`-based metrics.

Every method returns `hal.ErrUnsupported` when the model lacks the
feature. Errors are values, never panics: ordinary hardware absence is
an expected outcome, not an exceptional one.

## Model drivers (`internal/drivers`)

Each model is its own subpackage; shared plumbing lives under
`internal/drivers/internal/` and is invisible outside the drivers tree:

```
internal/drivers/
├── register.go        # RegisterAll: model IDs -> constructors
├── lite/              # Station Lite: station.go, led.go, input, pdm.go
├── plum/              # Station Lite 2 (community spec, TDM capture)
├── mini/              # Station Mini 1/2
├── bergamot/          # Station Mini 3 (touch buttons via EV_KEY)
├── midi/              # Station Midi (0-based ring, ledfb trigger protocol)
├── max/               # Station Max (fb5 ring, panel/rotary, software gain)
├── orion/             # Station 3 (36-px ring, SW_MUTE, mroute mic picker)
├── generic/           # desktop / CI / emulator
└── internal/
    ├── alsa/          # shared amixer/aplay/arecord audio path (Config-driven)
    ├── evdev/         # shared /dev/input/event* listener (both struct layouts)
    └── common/        # capability lookup, system controller, pattern player,
                       # honest stubs (NoDisplay, NoLED, InertInput), RGBFunc
```

| model | ID | platform | implemented |
|---|---|---|---|
| Station Lite | `station-lite` | `yandexmicro` | sysfs LED ring (3), firmware patterns (`led_util`), touch buttons + mic switch (`/dev/input/event0/1`), amixer/aplay/arecord, PDM mic decimation, vendor volume script |
| Station Lite 2 | `station-lite-2` | `plum` | sysfs ring (3, 1-based), SW_MUTE mic switch (event1), TDM capture 8ch/48k (PDM broken on board) |
| Station Mini | `station-mini` | `yandexmini` | sysfs LED ring (6), amixer/aplay/arecord |
| Station Mini 3 | `station-mini-3` | `bergamot` | touch buttons via EV_KEY 114/115/582 on event1 (no grab) |
| Station Midi | `station-midi` | `cucumber` | sysfs ring (24) + logo (6), 0-based, ledfb trigger capture/release protocol, amixer/aplay/arecord |
| Station Max | `station-max` | `yandexmax` (board alias `yandexstation_2`) | fb5 RGB ring (24), panel + rotary events, SW_MUTE_DEVICE, aplay/arecord, YASS-only software playback gain |
| Station 3 | `station-3` | `orion` | sysfs ring (36, clockwise), panel buttons (KEY 581/582), SW_MUTE switch, hardvold volume (unmute + 150 ms settle), mroute 13ch→6 mic capture |
| Generic | `generic` | `generic` | software volume, console LED, ALSA tools when present |

All drivers share one ALSA audio implementation (`internal/drivers/internal/alsa`,
parameterized by `alsa.Config`: playback/capture devices, fixed capture
formats, capture stream transforms, mono duplication, mute control,
optional vendor volume script, software mixer flag). They also share the
LED state color table (`pkg/led`) — the mapping of semantic states to
RGB values was recovered from stock firmware LED files.

Software gain is linear signed S16_LE processing for YASS streams/chimes
only, including format-1 PCM16 RIFF WAV. Float, extensible, compressed and
non-16-bit WAV are rejected on this path. Gain is snapshotted at playback
start, not a tinymix2/system-volume control or live volume change for other
audio. Capture declares its actual transformed output: Lite 16 kHz/mono,
Lite 2 48 kHz/8ch, Orion 96 kHz/6ch. Zero request fields choose defaults;
incompatible nonzero requests fail before arecord. Orion's microphone-slot
selection remains a hardware-unverified research assumption.

The generic animator copies frames and joins workers on replacement/Stop.
It stops on write failure without a public async error callback. It renders
only the first color uniformly; `smooth` is parsed but not interpolated.

### Detection (`internal/platform`)

`Registry.Detect` probes, in order, all read-only:

1. explicit override (`-model` flag / `Options.Model`);
2. `/proc/device-tree/compatible`, then `/proc/device-tree/model` → `device.Identify`;
3. distinctive sysfs LED nodes (`micro:`, `plum:`, `mini2:`, `cucumber:`, `orion:`);
4. legacy Mini ALSA heuristics (`audiocodec`, `sun8i`, `rk3308`, not unique proof);
5. the generic profile.

Word-boundary matching selects the most specific alias, not the first
substring. Max uses `yandexstation_2` / `yandexmax`, not Station 1.
`yandexstation` / `station-1` (Station 1) and `chiron` (Duo Max) remain unsupported;
`yandexmidi` / `station-2` (Station 2, matched first via `/proc/device-tree/compatible` `yandex,station-midi` so `/proc/device-tree/model` `"Yandex Station Midi"` cannot mis-select `cucumber`) has a firmware-derived profile (**NOT VERIFIED (HW)**);
`pickle` (Mini 3 Pro) has a minimal audio/amp-mute driver only, and
recognized unknown variants stop detection rather than falling back. Such device-tree evidence
returns an error before weaker probes. Shared `AML-AUGESOUND` is not a Lite
signature. Explicit registered overrides bypass these read-only probes.
Detection builds but never initializes a driver; no hardware writes or child
processes occur during detection. Constructors must preserve that property.

## HAL adapter (`internal/platform/haladapter.go`)

`platform.NewHAL(station)` wraps a driver into the public facade:

- layers `led.Animator` over the driver's low-level LED subsystem:
  data-driven `.led` animations run on a goroutine with replacement
  semantics (a new animation cancels the previous one, `Stop` restores
  the off color);
- forwards audio, input, display unchanged;
- builds `SystemInfo` from the capability descriptor and live metrics
  from `pkg/system`.

## Concurrency model

- **One owner per hardware resource.** The daemon holds exactly one
  Station instance. The daemon reserves the UNIX socket atomically before
  station initialization, refusing existing paths. This coordinates daemons
  using the same socket, not every process that can open hardware directly.
  Child processes (`aplay`, `led_util`) are managed by
  `process.OwnedProcess`, which serializes start/stop and reaps every
  child.
- **One raw input reader.** `input.Hub` takes exclusive ownership of the
  driver's event channel; everything else (daemon event forwarding,
  plugins) subscribes to the hub. Slow subscribers are disconnected with
  `input.ErrOverflow` instead of blocking the kernel read loop.
- **Event bus** (`events.Bus`): publish is non-blocking; overflow
  disconnects the subscriber. The daemon publishes button events,
  plugin lifecycle and app lifecycle on the same bus; the IPC gateway
  streams it to clients as JSON lines.

Root-library and daemon users must subscribe through `Instance.InputHub()`
or `Instance.Events()` (plugins: `Environment.SubscribeEvents`).
`HAL().Input().Events()` remains a raw driver channel: reading it alongside
the hub steals events rather than making a second subscription.

## Daemon wiring (`internal/runtime`)

Manifest validation → atomic socket reservation → detect/build station →
`Init` → HAL adapter/event bus/input forwarding → plugin manager → serve IPC
→ launch supervised apps. Failed startup rolls resources back. Gateway
shutdown is bounded; resource cleanup then stops apps/plugins/input/hardware.
A gateway borrows its HAL and never closes it; the owning runtime closes it.

The app supervisor (`apps.go`) starts external processes from manifests,
hands each one a unique token (env `YASS_TOKEN`, `YASS_SOCKET`),
watches exits, classifies crashes (a crash is an exit we did not cause
by stopping), restarts with backoff up to `max_restarts`, and revokes
tokens when an app leaves.

## IPC (`pkg/ipc`)

HTTP/1.1 over a UNIX domain socket, JSON, versioned paths (`/v1/...`).
Read-only endpoints are open to any process that can open the socket
(`0600` = same user); mutating endpoints require a bearer token. The
master token grants everything; per-app tokens carry only the
permissions from their manifest. Bodies are size-limited, decoded
strictly (unknown fields rejected), and the events endpoint is an
NDJSON stream with a concurrency cap.

`ReserveSocket` validates and atomically binds without serving, then hands
ownership to a gateway. Close is terminal/idempotent, cancels owned inline
animations and streams, allows up to two seconds for graceful HTTP shutdown,
then closes connections. Clients use a separate stream transport without a
whole-response timeout; the server refreshes a per-write deadline. Slow
clients may still be disconnected. Revoking a token blocks new requests,
but does not terminate streams already authorized. App manifests are strictly
validated before hardware initialization (size/count/fields/restart policy).

Tokens scope IPC permissions, **not OS privileges**: supervised apps share
the daemon UID and inherit its environment. Separate processes are not an OS
sandbox; see [SECURITY.md](SECURITY.md).

## Testability

No hidden globals: registries are explicit (`drivers.RegisterAll(reg)`),
loggers are injected, probe paths (`DeviceTreeModelPath`, `SysfsLEDsRoot`,
...) are variables overridable in tests, drivers expose test hooks
(`writeNode`, `sysfsRoot`), and the whole daemon runs against the mock
station in unit tests. These tests verify selected software behavior, not
hardware identity, microphone slot correctness or physical compatibility.
No YASS hardware certification or current-maintainer device run is claimed.
