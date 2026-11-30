# Plugin API и внешние приложения

YASS поддерживает два стиля расширений с разным уровнем доверия:

1. **In-process Go-плагины** — доверенный код, компилируемый вместе с
   хостом, полные возможности.
2. **Внешние приложения** — отдельные процессы на любом языке с локальным
   IPC API и токенами. UID тот же, что у демона, окружение наследуется:
   это **не OS-песочница**. Токены не запрещают прямой доступ к железу
   и файлам, если он разрешён операционной системой.

English version: [../PLUGIN_API.md](../PLUGIN_API.md).

## In-process Go-плагины

Реализуйте `plugin.Plugin` и зарегистрируйте до старта демона (или
вашего `yass.Instance`):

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

// подключение:
mgr := inst.Plugins(nil)          // или daemon.Plugins()
_ = mgr.Register(&Blinker{})
_ = mgr.Init(ctx)
_ = mgr.Start(ctx)
// при завершении:
_ = mgr.Stop()
```

Гарантии окружения:

- `Init` выполняется в порядке регистрации; `Start` — в том же порядке
  после инициализации всех плагинов; `Stop` — в обратном порядке. Если
  плагин не смог стартовать, уже запущенные останавливаются, и менеджер
  откатывается в состояние ready.
- Используйте публичный callback API `Environment.SubscribeEvents`, например
  `unsubscribe := env.SubscribeEvents(func(eventType string, data any) { /* обработка */ })`.
  Сохраните и вызовите `unsubscribe()` при Stop. Обработчик должен быть
  коротким; при переполнении подписка отключается, не блокируя издателей.
- В корневом `yass.Instance` подписывайтесь через `inst.InputHub()` или
  `inst.Events()`. Не читайте одновременно `inst.HAL().Input().Events()`:
  это сырой канал драйвера, которым владеет хаб, не вторая подписка.
- `env.EmitEvent(type, data)` публикует событие с ID вашего плагина в
  качестве источника.
- In-process плагины имеют все привилегии процесса — загружайте только
  доверенные плагины. Супервизор отдельного процесса сам по себе не
  изолирует недоверенный код: отдельный UID/контейнер и политику ОС
  нужно настраивать самостоятельно.

Типы событий на шине: `input.button` (данные: `hal.InputEvent`),
`plugin.started`, `plugin.stopped`, `plugin.failed`,
`app.started`, `app.stopped`, `app.crashed`, а также типы,
определённые плагинами.

## Внешние приложения

Внешнее приложение — обычный исполняемый файл, который общается с yassd
через IPC-сокет. Демон может им управлять: запустить, выдать
персональный токен, перезапустить после падения и остановить при
завершении.

### Манифест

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

Поля:

| поле | значение |
|---|---|
| `id` | уникальный ID приложения, `[a-zA-Z0-9_-]{1,64}` (обязательно) |
| `version` | информационное поле |
| `binary` | путь к исполняемому файлу или имя в PATH (обязательно) |
| `args` | аргументы командной строки |
| `permissions` | подмножество `led`, `audio`, `display`, `events.subscribe` (или детальные `led.write`, `audio.write`, `display.write`) |
| `restart.on_crash` | перезапуск, если приложение завершилось с ошибкой без команды остановки |
| `restart.max_restarts` | сдаться после N перезапусков (по умолчанию: без лимита) |
| `restart.backoff_ms` | пауза между перезапусками (по умолчанию 1000) |

Манифесты загружаются на старте: `yassd -apps /data/yass/apps.json`,
где файл содержит один объект манифеста или массив таких объектов.

### Переменные окружения

Супервизор запускает приложение с дополнительными переменными:

| переменная | значение |
|---|---|
| `YASS_SOCKET` | путь к IPC-сокету |
| `YASS_TOKEN` | bearer-токен этого приложения (даёт ровно права из манифеста) |
| `YASS_APP_ID` | ID из манифеста |

Падения публикуются на шину как события `app.crashed`; нормальные
завершения — как `app.stopped`. Когда приложение окончательно
останавливается, его токен отзывается.

### Минимальное внешнее приложение (пример на Go, подойдёт любой язык)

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

### Справочник HTTP API (v1)

Все эндпоинты — JSON; изменяющие требуют
`Authorization: Bearer <token>`.

| Метод и путь | право | тело / ответ |
|---|---|---|
| `GET /v1/device` | не требуется | дескриптор `capability.Device` |
| `GET /v1/system/stats` | не требуется | `hal.SystemStats` |
| `POST /v1/led/rgb` | `led.write` | `{"r":0,"g":0,"b":0}` (0..255) |
| `POST /v1/led/state` | `led.write` | `{"state":"listening"}` |
| `POST /v1/led/pattern` | `led.write` | `{"name":"volume"}` или `{"data":"<текст .led>"}` |
| `POST /v1/led/stop` | `led.write` | — |
| `GET /v1/led/info` | не требуется | `{"rgb_available":true,"pattern_available":false,"addressable":true,"led_count":12}` |
| `GET /v1/audio/volume` | не требуется | `{"volume":50}` |
| `POST /v1/audio/volume` | `audio.write` | `{"volume":0..100}` |
| `GET /v1/audio/state` | не требуется | состояние воспроизведения, захвата, громкости, mute и софт-микшера |
| `GET /v1/audio/formats` | не требуется | поддерживаемые форматы playback/capture, mute, mic-gain и AEC |
| `GET /v1/audio/streaminfo` | не требуется | параметры многоканального захвата (`sample_rate`, `channels`, `layout`) |
| `GET /v1/audio/capture` | `audio.capture` + `AllowAudioCapture` | опциональный raw S16_LE PCM-поток (запрещён при hardware mute / неизвестном mute; макс. 1 поток) |
| `GET /v1/audio/mic_gain` | не требуется | `{"min":0,"max":48,"gain":24,"known":true}` |
| `POST /v1/audio/mic_gain` | `audio.write` | `{"gain":0..48}` |
| `GET /v1/audio/mute` | не требуется | `{"muted":false}` |
| `POST /v1/audio/mute` | `audio.write` | `{"muted":true}` |
| `POST /v1/audio/chime` | `audio.write` | `{"name":"activation"|"cancel"|"error"}` |
| `GET /v1/display/state` | не требуется | `{"available":true}` |
| `GET /v1/display/info` | не требуется | `{"available":true,"kind":"segment-clock","chars":4}` или `width`/`height` |
| `POST /v1/display/text` | `display.write` | `{"text":"12:00"}` |
| `POST /v1/display/clear` | `display.write` | — |
| `GET /v1/input/mic_mute` | не требуется | `{"muted":false,"known":true}` |
| `GET /v1/input/state` | не требуется | `{"mic_muted":false,"mic_mute_known":true,"buttons_available":true,"mic_switch_available":true}` |
| `GET /v1/events` | `events.subscribe` | NDJSON-стрим событий |

Правила:

- неподдерживаемые функции отвечают `501 Not Implemented` (сначала
  проверьте `/v1/device`);
- тела ограничены (обычно 4 КиБ, 256 КиБ для данных паттернов) и
  должны быть ровно одним JSON-объектом без неизвестных полей;
- стрим событий — JSON-строки (`{"type":...,"source":...,"data":...,"time":...}`),
  первая строка — `hello`; максимум 8 параллельных потоков.

Go-клиент для всего этого — `ipc.Dial(socket, token)`.

## Чего здесь сознательно нет

- Нет пакетного менеджера, реестра, проверки подписей или OS-песочницы.
  Отдельный процесс и токен защищают только контракт API, не файлы
  того же UID, унаследованные секреты или прямой доступ к железу.
  Устанавливайте доверенные бинарники сами; см. [SECURITY.md](SECURITY.md).
