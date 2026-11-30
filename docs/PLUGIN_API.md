# Plugin and Application API

> Translated: [docs/ru/PLUGIN_API.md](ru/PLUGIN_API.md) (Russian).

YASS supports two extension styles with different trust levels:

1. **In-process Go plugins** — trusted code compiled with the host,
   full capabilities.
2. **External applications** — separate processes using the local IPC API
   with permission-scoped tokens, in any language. They share the daemon's
   UID and inherit its environment: this is **not an OS sandbox**, and
   tokens do not prevent direct hardware/filesystem access allowed by the OS.

## In-process Go plugins

Implement `plugin.Plugin` and register it before the daemon (or your
`yass.Instance`) starts:

```go
type Blinker struct {
    env  plugin.Environment
    stop chan struct{}
}

func (b *Blinker) ID() string { return "blinker" }

func (b *Blinker) Init(ctx context.Context, env plugin.Environment) error {
    b.env = env
    if !env.Capabilities().Has(capability.FeatureLEDRGB) {
        return fmt.Errorf("blinker: this device has no RGB LED")
    }
    return nil
}

func (b *Blinker) Start(ctx context.Context) error {
    b.stop = make(chan struct{})
    go func() {
        on := true
        for {
            select {
            case <-b.stop:
                return
            case <-time.After(500 * time.Millisecond):
                if on {
                    _ = b.env.HAL().LED().SetRGB(0, 0, 0)
                } else {
                    _ = b.env.HAL().LED().SetRGB(255, 0, 0)
                }
                on = !on
            }
        }
    }()
    return nil
}

func (b *Blinker) Stop() error { close(b.stop); return nil }

// wiring:
mgr := inst.Plugins(nil)          // or daemon.Plugins()
_ = mgr.Register(&Blinker{})
_ = mgr.Init(ctx)
_ = mgr.Start(ctx)
// on shutdown:
_ = mgr.Stop()
```

Environment guarantees:

- `Init` runs in registration order; `Start` in the same order after
  all plugins initialized; `Stop` in reverse order. If a plugin fails
  to start, already-started plugins are stopped and the manager rolls
  back to the ready state.
- Use the public `Environment.SubscribeEvents` callback API, for example
  `unsubscribe := env.SubscribeEvents(func(eventType string, data any) { /* handle */ })`.
  Save and call `unsubscribe()` during Stop. Keep handlers short; an
  overflowing subscription is disconnected rather than blocking producers.
- With a root `yass.Instance`, subscribe through `inst.InputHub()` or
  `inst.Events()`. Do not concurrently read `inst.HAL().Input().Events()`:
  that is the hub's raw driver channel, not a second subscription.
- `env.EmitEvent(type, data)` publishes with your plugin ID as source.
- In-process plugins have full process privileges — only load plugins
  you trust. Separate-process supervision alone does not isolate untrusted
  code; provide a separate UID/container or other OS policy yourself.

Event types on the bus: `input.button` (data: `hal.InputEvent`),
`plugin.started`, `plugin.stopped`, `plugin.failed`,
`app.started`, `app.stopped`, `app.crashed`, plus plugin-defined types.

## External applications

An external app is a regular executable that talks to yassd over the
IPC socket. The daemon can supervise it: start it, hand it a private
token, restart it after crashes, and stop it on shutdown.

### Manifest

```json
{
  "id": "my-app",
  "version": "1.0.0",
  "binary": "/data/yass/apps/my-app",
  "args": [],
  "permissions": ["led", "events.subscribe"],
  "restart": { "on_crash": true, "max_restarts": 5, "backoff_ms": 1000 }
}
```

Fields:

| field | meaning |
|---|---|
| `id` | unique app id, `[a-zA-Z0-9_-]{1,64}` (required) |
| `version` | informational |
| `binary` | executable path or PATH name (required) |
| `args` | command-line arguments |
| `permissions` | subset of `led`, `audio`, `display`, `events.subscribe` (or the fine-grained `led.write`, `audio.write`, `display.write`) |
| `restart.on_crash` | restart when the app exits non-zero without being stopped |
| `restart.max_restarts` | give up after N restarts (default: unlimited) |
| `restart.backoff_ms` | delay between restarts (default 1000) |

Load manifests at startup: `yassd -apps /data/yass/apps.json` where the
file holds one manifest object or an array of them.

### Runtime environment

The supervisor starts the app with these extra environment variables:

| variable | meaning |
|---|---|
| `YASS_SOCKET` | IPC socket path |
| `YASS_TOKEN` | this app's bearer token (grants exactly the manifest permissions) |
| `YASS_APP_ID` | the manifest id |

Crashes are published on the bus as `app.crashed` events; normal exits
as `app.stopped`. When an app stops for good, its token is revoked.

### Minimal external app (Go example, any language works)

```go
socket := os.Getenv("YASS_SOCKET")
token := os.Getenv("YASS_TOKEN")
c := ipc.Dial(socket, token)

ctx := context.Background()
dev, _ := c.Device(ctx)
if dev.Has(capability.FeatureLEDRGB) {
    _ = c.SetRGB(ctx, 0, 255, 0)
}

events, errCh := c.Events(ctx)
for ev := range events {
    if ev.Type == "input.button" {
        _ = c.SetRGB(ctx, 255, 0, 0)
    }
}
```

### HTTP API reference (v1)

All endpoints are JSON; mutating endpoints require
`Authorization: Bearer <token>`.

| Method & path | permission | body / response |
|---|---|---|
| `GET /v1/device` | none | `capability.Device` descriptor |
| `GET /v1/system/stats` | none | `hal.SystemStats` |
| `POST /v1/led/rgb` | `led.write` | `{"r":0,"g":0,"b":0}` (0..255) |
| `POST /v1/led/pixel` | `led.write` | `{"index":0,"r":0,"g":0,"b":0}` (addressable LED) |
| `POST /v1/led/all` | `led.write` | `{"colors":[[r,g,b],...]}` (up to `led_count` entries) |
| `POST /v1/led/state` | `led.write` | `{"state":"listening"}` |
| `POST /v1/led/pattern` | `led.write` | `{"name":"volume"}` or `{"data":"<.led text>"}` |
| `POST /v1/led/stop` | `led.write` | — |
| `GET /v1/led/info` | none | `{"rgb_available":true,"pattern_available":false,"addressable":true,"led_count":12}` |
| `GET /v1/audio/volume` | none | `{"volume":50}` |
| `POST /v1/audio/volume` | `audio.write` | `{"volume":0..100}` |
| `GET /v1/audio/state` | none | playback/capture availability, active status, volume, mute, software mixer flags |
| `GET /v1/audio/formats` | none | playback/capture sample rate, channels, format, mute/mic-gain/AEC flags |
| `GET /v1/audio/streaminfo` | none | multichannel capture `{"sample_rate":48000,"channels":4,"format":"S16_LE","layout":"..."}` |
| `GET /v1/audio/capture` | `audio.capture` + `AllowAudioCapture` | opt-in raw S16_LE PCM stream (denied when mic switch is muted/unknown; max 1 stream) |
| `GET /v1/audio/mic_gain` | none | `{"min":0,"max":48,"gain":24,"known":true,"source":"hardware\|cached\|unknown"}` |
| `POST /v1/audio/mic_gain` | `audio.write` | `{"gain":0..48}` |
| `GET /v1/audio/mute` | none | `{"muted":false}` |
| `POST /v1/audio/mute` | `audio.write` | `{"muted":true}` |
| `POST /v1/audio/chime` | `audio.write` | `{"name":"activation"|"cancel"|"error"}` |
| `GET /v1/display/state` | none | `{"available":true}` |
| `GET /v1/display/info` | none | `{"available":true,"kind":"segment-clock","chars":4}` or `width`/`height` |
| `POST /v1/display/text` | `display.write` | `{"text":"12:00"}` |
| `POST /v1/display/clear` | `display.write` | — |
| `GET /v1/input/mic_mute` | none | `{"muted":false,"known":true}` |
| `GET /v1/input/state` | none | `{"mic_muted":false,"mic_mute_known":true,"buttons_available":true,"mic_switch_available":true}` |
| `GET /v1/events` | `events.subscribe` | NDJSON stream of events |

Rules:

- unsupported features answer `501 Not Implemented` (check
  `/v1/device` first);
- bodies are limited (4 KiB normally, 256 KiB for pattern data) and
  must be exactly one JSON object without unknown fields;
- the events stream is JSON lines (`{"type":...,"source":...,"data":...,"time":...}`)
  opened with a `hello` first frame; max 8 concurrent streams.

The Go client for all of this is `ipc.Dial(socket, token)`.

## What is intentionally NOT here

- No package manager, registry, signature verification or OS sandbox.
  Process separation and token permissions protect only the API contract,
  not same-UID files, inherited secrets or direct hardware access. Place
  trusted binaries on the device yourself; see [SECURITY.md](SECURITY.md).
