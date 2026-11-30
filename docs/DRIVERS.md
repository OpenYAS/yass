# Drivers

Russian translation: [ru/DRIVERS.md](ru/DRIVERS.md).

This is an implementation inventory, **not hardware certification**. The
bundled drivers encode community-reported firmware interfaces. Automated
tests use synthetic files, fake processes and injected sysfs/evdev hooks;
they do not establish that YASS works on any physical board or firmware.
See [Tested devices](#tested-devices) before deploying.

## Support matrix

Entries mean code paths exist, not that a hardware test passed. Missing
nodes/tools produce errors; query capabilities and handle
`hal.ErrUnsupported` / `hal.ErrUnavailable` at runtime. All real audio
paths require the appropriate device-side ALSA tools and configuration.

| Feature | Lite | Lite 2 | Mini 1/2 | Mini 3 | Mini 3 Pro | Street | Midi | Max | Station 3 | Generic |
|---|---|---|---|---|---|---|---|---|---|---|
| RGB LED | sysfs (3) | sysfs (3) | sysfs (6, Mini 2 only) | — | — | — | sysfs (24 + logo 6) | fb5 (24) | sysfs (36) | console |
| Firmware patterns | led_util | — | — | — | — | — | — | — | — | — |
| Volume | vendor script / amixer | amixer | amixer | amixer | amixer | amixer (`Master`) | amixer | software S16 gain | amixer (hardvold) | software S16 gain |
| Speaker mute | SPK mute control | — | — | — | Acm8625 AMP mute | Acm8625 AMP mute | — | — | fr1/fr2/wf Acm8625 AMP | — |
| Playback | aplay | aplay | aplay | aplay | aplay | aplay (`speakers` / `dmix`) | aplay | aplay | aplay | aplay if installed |
| Capture | PDM decimation | TDM 8ch | arecord | arecord | arecord | — | arecord | pcmC0D1c 16ch | mroute 13ch extraction | arecord if installed |
| Buttons | evdev | — | — | touch EV_KEY | — | — | — | panel + rotary | panel (aw933xx) | — |
| Mic switch | KEY_MUTE 113 (latched) | SW_MUTE | — | — | — | — | — | SW_MUTE_DEVICE | SW_MUTE | — |
| Text display | — | — | sysfs 7-seg (Mini 2 w/ clock) | — | — | — | sysfs 7-seg | fb0 dot-matrix | fb1 dot-matrix | — |
| System stats | /proc | /proc | /proc | /proc | /proc | /proc + battery sysfs | /proc | /proc | /proc | host-dependent |

Mini 1 has no supported LED sysfs nodes. Clock and framebuffer displays
(`mini2`, `cucumber` via `common.SegmentClock`, and `max`, `orion` via
`fbscreen`) initialize only when the corresponding sysfs or framebuffer
nodes exist at runtime; display topology metadata (`HasClock`) alone does
not enable `display.text`.

Software volume affects **YASS streams/chimes only**, not the system mixer,
other applications, or captured audio. Gain is linear on signed S16_LE
PCM and format-1 PCM16 RIFF WAV and is selected at playback start. Float,
extensible, compressed and non-16-bit WAV are rejected on this path rather
than silently played at full volume. Fixed-format capture transforms select
the actual output defaults for zero request fields and reject incompatible
nonzero rate/channel counts before arecord: no general-purpose resampler or
channel mixer is implemented.

The generic `.led` animator applies the first color of each frame uniformly
through `SetRGB`; it does not render individual ring segments or interpolate
`smooth`. The parsed frame data is copied. Replacement and Stop join the
previous worker; target-write errors stop it but are not exposed through a
public asynchronous error channel. Lite's vendor pattern player is separate.

## Identity and detection

| Model | Canonical ID | Accepted firmware identity |
|---|---|---|
| Lite | `station-lite` | `yandexmicro` |
| Lite 2 | `station-lite-2` | `plum` |
| Mini 1/2 | `station-mini` / `station-mini-2` | `yandexmini`, `yandexmini_2` |
| Mini 3 | `station-mini-3` | `bergamot` |
| Mini 3 Pro | `station-mini-3-pro` | `pickle` |
| Street | `station-street` | `mango` |
| Station 2 | `station-2` | `yandexmidi` (`yandex,station-midi`) |
| Midi | `station-midi` | `cucumber` |
| Max | `station-max` | `yandexmax`, **`yandexstation_2`** |
| Station 3 | `station-3` | `orion` |

**Max is not Station 1, and Station 2 is not Midi.** `yandexstation` / `station-1`
identify unsupported Station 1, and `chiron` identifies unsupported Duo Max;
`yandexmidi` (`station-2`, `YNDX-00051`) has its own firmware-derived driver
disambiguated via `/proc/device-tree/compatible` (`yandex,station-midi`), not `cucumber` (`station-midi`).
The `_2` in `yandexstation_2` is a Max firmware board identifier, not the
commercial model name Station 2. Mini 3 Pro (`pickle`) selects its own
minimal audio/amp-mute driver and must not select Mini 3 (`bergamot`).

Alias matching is word-boundary-aware and chooses the most specific known
alias: Lite 2 and Mini 3 cannot match Lite or Mini first. Recognized unknown
variants (for example Mini 4, Lite 3, Mini 3 Pro, Max 2) fail closed. A
recognized unsupported device-tree identity stops detection with an error;
it cannot fall through to LED or ALSA hints for an older device. An explicit
registered `-model` override bypasses detection and is the operator's
responsibility, not a compatibility check.

With no authoritative model identity, detection checks distinctive sysfs LED
nodes, then legacy Mini ALSA hints (`audiocodec`, `sun8i`, `rk3308`), then
generic. **`AML-AUGESOUND` is shared and is not a unique Lite signature.**
These fallback heuristics are not hardware identification guarantees.

## Hardware interfaces encoded by the drivers

Lowercase `quasar` paths below refer to the stock firmware's on-device
userland, not a build/runtime dependency on another source project. Stock
utilities must already exist on the target if their code paths are used.

### Lite (`yandexmicro`, Amlogic A113X)

- Ring: `/sys/class/leds/micro:{red,green,blue}:ring{1..3}/brightness`.
- Vendor patterns: `/system/vendor/quasar/led_util` with files under
  `/system/vendor/quasar/ledpatterns/`.
- Input: `/dev/input/event0/1`; mic switch and volume/play keys.
- Playback: `default`, mono duplicated to stereo; volume uses the vendor
  `set_volume.sh` when present or amixer.
- Capture: `hw:0,1`, PDM 8ch/48 kHz converted to **16 kHz mono S16_LE**.

### Lite 2 (`plum`)

- Ring: `plum:{red,green,blue}:ring{1..3}` (1-based, AW9110).
- Clock: 0-based sysfs `plum:white:clock{A..G}{0..3}` + `clockDH/DL/DM/DEGREE/H0..H3` (`SegmentClock`, probed at runtime).
- Input: `gpio-keys` (event1, authoritative `SW_MUTE 14`) and shared non-grab `aw9610x` touch (`EV_KEY 582/114/115` per `plum-fdt.dts`).
- Capture: TDM `hw:0,0`, 8ch/48 kHz. PDM is not used on this profile.
- Amplifier: `foursemi,fs2105`.
- Source basis: community dump (`STATION-SYSTEM-public.md`, msg 121115), `plum-fdt.dts`, `0001-plum.patch`.

### Mini 1/2 (`yandexmini`, `yandexmini_2`)

- Mini 2 ring: `mini2:{red,green,blue}:ring{1..6}`.
- Audio: standard amixer/aplay/arecord using default ALSA devices.
- Buttons are not claimed. Mini 1 ring access returns unavailable.

### Mini 3 (`bergamot`)

- Ring: `/dev/fb0` ("logo"), 6x1 BGR888 (`18` bytes per row). The driver
  requires the bergamot LED marker and verifies framebuffer identity, stride,
  active offsets, and color offsets on the descriptor used for writes.
- Clock: 0-based sysfs `bergamot:white:clock{A..G}{0..3}` + `clockDH/DL/DM/DEGREE` (`SegmentClock`, probed at runtime).
- Touch input: `aw933xx` (event1, shared non-grab), EV_KEY `114/115/582` (`582 -> ButtonAction`).
- Audio: standard amixer/aplay/arecord (`default` / `speakers` dmix -> `hw:0,0`).
- Source basis: `reverse-mini-3.md` (`.117`), YSE messages `97442`/`97812`/`81944`.
- **Mini 3 Pro (`pickle`)** implements minimal audio/amp-mute only; LED/clock/evdev remain unverified (`NoLED`/`NoDisplay`/`InertInput`).

### Midi (`cucumber`, Amlogic A5, aarch64)

- Ring and logo: `cucumber:{red,green,blue}:ring{0..23}` and `:logo{0..5}`
  (0-based).
- Direct brightness writes take ownership from firmware ledfb triggers;
  Stop blanks the surfaces and restores the recorded triggers.
- Audio: standard amixer/aplay/arecord. Clock rendering is not implemented.

### Station 2 (`yandexmidi`, Amlogic A113X `axg`)

- Identity: matched before `/proc/device-tree/model` using `/proc/device-tree/compatible` (`yandex,station-midi`).
- LED panel: `/dev/fb0` (`gowin_led_device.ko`, `YNDX LED screen`, `89×1` 32 bpp XRGB8888, 356-byte frame), runtime-validated before writes (`hal.ErrUnavailable` on layout mismatch).
- Input: `led_panel` / `/dev/input/event0` (non-grab, `582 -> ButtonAction`, `114/115`, `113/SW_MUTE 14`).
- Audio: `default` playback (`dmix hw:0,0`, 2ch @ 48 kHz) and `default` 7ch @ 48 kHz capture (`hw:0,2` route: `0..3` mics decimated to 16 kHz mono or raw 4ch, `4..5` loopback refs for AEC `LayoutMics4Ref2Raw7Ch`), `Master Playback Volume`.
- Source basis: `yandex-station-midi-backup.zip` (`0.369.1.46.4778263334`, `rootfs.tar`); **NOT VERIFIED (HW)** on live Station 2 hardware.

### Max (`yandexmax`, board `yandexstation_2`, Android 9)

- Ring: `/dev/graphics/fb5`, reported 24×1 RGB888, 72-byte frame (`AddressableLED`, 24 pixels).
- Panel: event0, KEY_VOICECOMMAND 582 and SW_MUTE_DEVICE 14.
- Rotary: event2, KEY_PAGEUP/PAGEDOWN 104/109, mapped to volume events.
- Audio: direct `/dev/snd/controlC0` & `/dev/snd/pcmC0D1c` (16ch @ 48 kHz) Linux ALSA ioctls with `SoftwareMixer` fallback when stock mixer controls are absent or busy; YASS does **not** implement an Android `Binder` / `AudioFlinger` HAL bridge.
- Android 9 runtime boundaries: `system`/`vendor` partitions carry `dm-verity`, stock `audioserver` holds `/dev/snd/pcmC0D1c` exclusively (`-EBUSY -> hal.ErrBusy`), and direct device access to `/dev/graphics/fb5` or `/dev/snd/*` requires appropriate kernel/SELinux permissions outside restricted app contexts.
- Source basis: community Max report, messages 134950/135631. Only verified panel, ring, front dot-matrix (`fbscreen`), and multichannel ALSA paths are implemented; rear ambilight population is not asserted.

### Station 3 (`orion`)

- Ring: `orion:{red,green,blue}:ring{0..35}` (0-based).
- Panel: event3, keys 581/582. Mic switch: event2, SW_MUTE.
- Playback: default; hardvold mixer controls and a 150 ms settle delay.
- Capture: 13ch/96 kHz mroute source; extracts channels {0,2,3,4,5,6} into
  **96 kHz, 6-channel S16_LE**. Other output requests are rejected.
  This slot selection has not been validated by YASS on hardware.
- Reported ambilight, fb1 screen and ABS_X rotary input are not implemented.
- Source basis: COMMUNITY_FINDINGS §8, message 51128 (`orion(1).md`).

### Street (`mango`)

- Playback uses the firmware's ALSA `speakers` route, which wraps stereo
  `hw:0,1` in `plug` and `dmix`. The driver keeps the configured ALSA
  routing and leaves direct PCM playback disabled.
- Hardware volume uses `Master Playback Volume`. The amplifier output
  mute is active-high according to the firmware mixer configuration.
- System stats read the standard `/sys/class/power_supply` attributes for
  one identifiable battery and, when absent, fall back read-only to the
  firmware-observed vendor virtual sysfs classes
  `/sys/devices/virtual/cw2217_cls/cw2217_coulomb/capacity` and
  `/sys/devices/virtual/ip2366_cls/ip2366_charger/charge_status`
  (`Charging`/`Discharging`/`Not charging`/`Full` strings only; unconfirmed
  numeric status codes are ignored). Fixture-tested; real hardware status
  remains `NOT VERIFIED (HW)`.
- Evidence comes from the Station Street dump, `rootfs/rootfs.tar`.
  `etc/asound.conf` SHA-256
  `b6ee1a3fcdbce518bb0b433ef0736ba2f93ef7f44e7a5646c7f76d2abb99ea2f`.
  `etc/hardvold.config` SHA-256
  `5c4b598359408230d9e654e79a9bdfb9ba411fb93122edfd5712d365c0dd3b77`.
  `mango` appears in the ALSA configuration and amplifier firmware
  filenames. The dump identifies the device as `Yandex-Station-Street`.
- Software tests cover profile selection and capability boundaries.
  On-device playback, capture, microphone mute, buttons, LEDs, and
  displays still need hardware evidence for this driver.

## Adding a driver

1. Implement `platform.Station` in `internal/drivers/<model>/`; share
   plumbing from `internal/drivers/internal/{alsa,evdev,common}`.
2. Add a truthful profile in `pkg/device` and register the constructor.
3. Add distinctive detection evidence without broad substring aliases.
4. Test synthetic probes and factories **without hardware Init**, then test
   writes, transforms and failure handling using injected hooks.
5. Record any actual on-device validation separately, with firmware/version.

## Tested devices

Automated tests cover selected logic: alias/factory selection, unsupported
model barriers, synthetic probes, LED writes, evdev layouts, stream transforms
and command construction. They are not exhaustive and do not certify a board.

**CONFIRMED** on physical Station Lite 1 for the scenarios recorded in the [hardware notes](hardware/station-lite.md). Ten physical transitions on the updated build are **NOT VERIFIED**.
