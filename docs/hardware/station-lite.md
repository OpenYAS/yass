# Yandex Station Lite (yandexmicro / Station Micro v1.2) — Hardware Profile & Validation

Срез на 21 ноября 2026 года. Аппаратные результаты ниже относятся к физической Lite 1 и указанным сценариям.

Документ содержит подтвержденные технические характеристики, конфигурацию аппаратных узлов и результаты безопасной диагностики физической Яндекс Станции Лайт (`10.10.10.143`).

---

## 1. Системная информация

| Параметр | Значение | Источник |
| :--- | :--- | :--- |
| **Модель (Device Tree)** | `Yandex Station Micro v1.2` | `/proc/device-tree/model` |
| **Совместимость (DT compatible)** | `yandex,station-micro`, `amlogic, axg` | `/proc/device-tree/compatible` |
| **Внутреннее кодовое имя** | `yandexmicro` / `micro` | Yandex firmware / YASS driver |
| **SoC** | Amlogic AXG (A113X / A113D), 4 ядра Cortex-A53 (part 0xd03) | `/proc/cpuinfo` |
| **Архитектура** | ARM64 (`aarch64`) | `uname -m` |
| **Версия ядра Linux** | `4.9.68 #1 SMP PREEMPT Tue Oct 13 15:25:17 MSK 2026` | `uname -a` |
| **Дистрибутив / ОС** | Buildroot 2020.02.1 (`build_id=4778262442`) | `/etc/os-release` |
| **Оперативная память** | 243 956 КБ (~256 МБ), свободно ~142 МБ | `/proc/meminfo` |
| **Тип окружения** | Embedded Linux (не стандартный Android, без `getprop`) | ADB shell |

---

## 2. Аудиосистема (ALSA)

### Звуковая карта
- **ID карты:** `0 [AMLAUGESOUND]: AML-AUGESOUND` (`/proc/asound/cards`)
- **Версия ALSA:** k4.9.68

### Устройства PCM
1. **`hw:0,0` — TDM-B-ntp8910a-amplifier**
   - **Назначение:** Воспроизведение звука (цифровой усилитель NeoFidelity NTP8910A) + петля захвата (loopback).
   - **Аппаратные ограничения `hw:0,0`:**
     - Поддерживаемые форматы: `S16_LE`, `S24_LE`, `S32_LE`.
     - Частота дискретизации: **строго 48000 Гц** (аппаратное ограничение усилителя).
     - Каналы: **строго 2 канала (Stereo)** (усилитель требует стереопоток).
     - Доступ: `MMAP_INTERLEAVED`, `RW_INTERLEAVED`.

2. **`hw:0,1` — PDM-dummy**
   - **Назначение:** Аппаратный захват со встроенного микрофонного массива (4 цифровых PDM-микрофона).
   - **Аппаратные параметры `hw:0,1`:**
     - Поддерживаемые форматы: `S16_LE`, `S24_LE`, `S32_LE`.
     - Частота: от 8000 до 48000 Гц (штатный режим — 48000 Гц).
     - Каналы: 8 каналов raw.
     - Раскладка микрофонов: данные 4 физических микрофонов передаются в четных каналах: **0, 2, 4, 6**.
     - Децимация в моно: программно через `pdmReader` децимируется 3:1 из 48 кГц в 16 кГц mono.

3. **`pcm.multi_capture` (ALSA composite multi)**
   - Описан в `/etc/asound.conf`:
     - 4 канала микрофонов из `hw:0,1` (каналы 0, 2, 4, 6).
     - 2 канала loopback из `hw:0,0` (каналы 0, 1).
   - Формат: 6 каналов @ 48000 Гц S16_LE.
   - Назначение: синхронизированный поток для внешних алгоритмов Acoustic Echo Cancellation (AEC).

### Конфигурация ALSA (`/etc/asound.conf`)
- `pcm.!default`: асимметричный PCM (`type asym`).
  - Воспроизведение направляется в `soft_volume` -> `dmix_spk_plug` -> `dmix_spk` (`type dmix`, буфер 7680, период 960). Благодаря `dmix` поддерживается одновременное воспроизведение несколькими процессами без блокировки устройства.
  - Захват направляется в `pcm.multi_capture` (`type multi`).

### Микшер (ALSA Mixer Controls)
- `Master` (0..255): уровень громкости воспроизведения (`soft_volume` в `/etc/asound.conf`, шкала `-51.00 dB .. 0.00 dB`, безопасный уровень для автотестов <= 15%, штатный диапазон пользователя 0..100%). На 0% цифровой поток PCM перед `hw:0,0` обнуляется для всех клиентов `default` (`aplay`/YASS, `soloist`/Spotify, `bluealsa-aplay`/Bluetooth).
- `SPK mute` (`numid=177`, `ntp8910a 1-002a`): **BROKEN на стоковом ядре 4.9.68** — `amixer sset "SPK mute" on` / `amixer cset numid=177 1` завершается с кодом 0, однако readback (`amixer get 'SPK mute'` / `cget numid=177`) всегда остаётся `values=off`, а звук продолжает воспроизводиться (подтверждено на физической Station Micro v1.2). Профиль `lite` НЕ объявляет `SPK mute` рабочим аппаратным mute (`HardwareMuteAvailable=false`), а использует подтверждённый системный `Master` fallback (`MuteMode=software_volume`) с сохранением громкости и верификацией readback.
- `PDM Gain` (0..48): цифровое усиление PDM-микрофонов (`amixer get/set`, подтверждено на железе).
- **Bluetooth A2DP (`bluealsa` + `bluealsa-aplay`)**: на стоковой прошивке `/etc/init.d/S52bluealsa` запускается без `--a2dp-volume` (`org.bluealsa.PCM1` `SoftVolume=true`), а `/etc/init.d/S53bluealsa-aplay` запускается с `-M disable -S` в `default` (`soft_volume` `Master`). При `SoftVolume=true` возникает двойное ослабление (`MediaTransport1.Volume` `19/127` + `Master=15%` -> `loop4_peak=4, loop4_rms=0.87`). Отключение `SoftVolume=false` с выравниванием `Master` только вниз до уровня телефона (без скачка вверх и без установки `127/127` на телефоне) восстанавливает громкость до единой шкалы `Master` (`loop4_peak=175, loop4_rms=32.70` на живом `HONOR 20`; эталон `1 кГц` `aplay`/`радио` при `Master=15%` — `loop4_peak=161, loop4_rms=113.01`). Реальный телефон (`HONOR 20`) принимает AVRCP `Pause`, но продолжает `Status="playing"`, а запись `MediaTransport1.Volume` даёт `NoReply`; поэтому Audio Focus использует AVRCP Pause + per-channel mute-бит `0x80` в `org.bluealsa.PCM1.Volume` (`0x1313 -> 0x9393 -> 0x1313`, `loop4_peak=1, loop4_rms=1.00`), не изменяя глобальный `Master`.
- **Топология микшера (`SharedOutputMixer`)**: профиль `lite` явно объявляет `MixerTopologyKnown=true, SharedOutputMixer=true` по подтверждённой маршрутизации `/etc/asound.conf` (`default -> soft_volume Master`).
- **Физическая тишина Mute (`Master=0%`, loopback `multi_capture` ch4)**: `aplay`/интернет-радио `1 кГц` падает с `loop4_rms=113.01` до `Peak=1, RMS=1.00`, Spotify с `7.23` (`Peak=60`) до `Peak=1, RMS=0.70`, переключение источника во время Mute сохраняет `Peak=1, RMS=0.71`, а Unmute восстанавливает `15%` (`113.01`).

---

## 3. Светодиодная индикация (Addressable LED Ring)

На верхней панели Станции Лайт расположен трехзонный RGB-светодиодный кольцевой индикатор, доступный через Linux sysfs:
- Путь: `/sys/class/leds/`
- Узлы кольца:
  - Светодиод 0 (Кольцо 1): `micro:red:ring1`, `micro:green:ring1`, `micro:blue:ring1`
  - Светодиод 1 (Кольцо 2): `micro:red:ring2`, `micro:green:ring2`, `micro:blue:ring2`
  - Светодиод 2 (Кольцо 3): `micro:red:ring3`, `micro:green:ring3`, `micro:blue:ring3`
- **Программные интерфейсы YASS:**
  - `hal.LedController.SetRGB(r, g, b)` — установка единого цвета на все 3 светодиода.
  - `hal.AddressableLED.SetPixelRGB(index, r, g, b)` — попиксельное управление (индексы 0..2).
  - `hal.AddressableLED.SetAllRGB(colors)` — установка цветов всех 3 светодиодов в одной логической операции.
  - `hal.AddressableLED.LEDCount()` — возвращает 3.
  - Автономные анимации `pkg/led`: вращающийся спиннер (`rotating`), плавное дыхание (`breathing`), пульсация (`pulse`), индикатор уровня громкости (`volume`).

---

## 4. Устройства ввода (Input & Buttons)

- `/dev/input/event0` — драйвер `gpio-keys-filter`:
  - Физическая кнопка Mute даёт защёлкнутое состояние через `EV_KEY`, код 113 (`KEY_MUTE`), на проверенной Station Micro v1.2. Два отдельных коротких нажатия дали `1` и `0` соответственно, каждое с `SYN_REPORT`. `EV_SW` в замере отсутствовал.
  - YASS читает начальный уровень через `EVIOCGKEY`, игнорирует автоповтор и одинаковые уровни, сохраняет порядок доставки Mute в общий хаб (подтверждено на железе: 25 из 25 переключений `KEY_MUTE` 1:1).
  - `Input().IsMicMuted()` сообщает состояние кнопки. `Audio().SetMuted()` на `station-lite` работает через системный программный fallback по `Master` (`MuteMode=software_volume`, `HardwareMuteAvailable=false`), т. к. аппаратный `SPK mute` на ядре `4.9.68` не отключает звук и не подтверждается при чтении. Полное физическое отключение питания микрофонов **NOT VERIFIED**.
- `/dev/input/event1` — контроллер `sar0_pad0`:
  - Сенсорная площадка верхней панели (Capacitive Touch Pad).
  - Генерирует события нажатия кнопок: громкость +, громкость -, пауза/воспроизведение, вызов Алисы.

---

## 5. Карта возможностей устройства (Capability Matrix)

| Возможность | Статус в коде | Статус на физическом устройстве | Примечание |
| :--- | :--- | :--- | :--- |
| **Определение модели** | Реализовано | **CONFIRMED** | Определяется как `station-lite` (`yandexmicro`) по `/proc/device-tree/model` |
| **Управление кольцом LED** | Реализовано | **CONFIRMED** | 3 RGB-зоны (`micro:{red,green,blue}:ring{1..3}`) + паттерны `.led` |
| **Адресное управление LED** | Реализовано | **CONFIRMED** | Проверено через HIL-сценарий `led_individual`: 3 кольца независимо (R/G/B) |
| **Автономные анимации LED** | Реализовано | **CONFIRMED** | Проверено через HIL-сценарий `led_animation`: пошаговый спиннер `rotating` (2с) |
| **Чтение статуса кнопок** | Реализовано | **CONFIRMED** | `gpio-keys-filter` на `/dev/input/event0` (25/25 `KEY_MUTE` 1:1), `sar0_pad0` на `/dev/input/event1` |
| **Состояние кнопки микрофона**| Реализовано | **CONFIRMED** | Защёлкнутый KEY_MUTE 0/1 на `/dev/input/event0`; при активном mute `/v1/audio/capture` fail-closed |
| **Чтение/запись громкости ALSA** | Реализовано | **CONFIRMED** | Контрол `Master` (`soft_volume`, `0..255`), диапазон пользователя `0..100%` |
| **Аппаратный Mute динамика (`SPK mute`)** | **Отключён** | **BROKEN** | Запись `numid=177` (`ntp8910a`) проходит с exit 0, но звук идёт и readback остаётся `[off]` |
| **Программный Mute динамика (`Master=0%`)** | Реализовано | **CONFIRMED** | Fallback `software_volume`: loopback ref `Peak=1/RMS=1.00` для всех `default`-источников; `HardwareMuteAvailable=false` |
| **PDM Gain (0..48)** | Реализовано | **CONFIRMED** | Чтение/запись `amixer` и `/v1/audio/mic_gain` с валидацией границ |
| **Воспроизведение звука (`aplay`)** | Реализовано | **CONFIRMED** | Проверено через `aplay -D default` (`dmix_spk`, `15%` и loopback) |
| **Native ALSA Playback (`pcm0p` ioctl)** | Зарезервировано | **NOT VERIFIED** | Прямой ioctl playback путь на железе не подтверждён и не включён по умолчанию |
| **Моно захват аудио (16 кГц)** | Реализовано | **CONFIRMED** | Захвачено 32 000 байт (1.0 сек), PCM-захват и AEC-тракт подтверждены |
| **Многоканальный захват (4ch)**| Реализовано | **CONFIRMED** | 4 канала @ 48 кГц (`hw:0,1` чётные каналы 0,2,4,6) |
| **AEC Reference захват (6ch)** | Реализовано | **CONFIRMED** | `multi_capture` 6ch @ 48 кГц: 4 мика + 2 loopback reference (`Correlation=0.976..0.981`, `MicCorr=0.253`, задержка ~134 мс) |
| **IPC Capture Privacy** | Реализовано | **CONFIRMED** | Fail-closed гейтинг захвата: без `AllowAudioCapture` / токена / при Mic Mute возвращается `403 Forbidden` |
| **Быстрая кросс-корреляция**| Реализовано | **CONFIRMED** | Метод coarse-to-fine (7.2 мс), зонд chirp (500–4000 Гц), точное устранение гармонических ложных пиков |
| **Поведение при EBUSY** | Реализовано | **CONFIRMED** | Корректный возврат `hal.ErrBusy` при активном штатном Quasar без крашей |
| **Дисплей (часы/матрица)** | Unsupported | **CONFIRMED** | В Станции Лайт дисплей аппаратно отсутствует |

---

## 6. Совместная работа со штатным Quasar

- **Playback:** благодаря настроенному в `/etc/asound.conf` плагину `dmix_spk` (`ipc_key 1024`, `ipc_perm 0666`), воспроизведение звука безопасно разделяется между YASS и штатным Quasar без взаимных блокировок.
- **Capture:** в `/etc/asound.conf` для захвата не настроен `dsnoop`. Устройство `hw:0,1` и составное `multi_capture` предоставляют монопольный доступ. На момент аудита штатный `maind` удерживает только микшер `controlC0`, а все PCM узлы (`pcm0p`, `pcm0c`, `pcm1c`) свободны (`closed`).
- **Mixer safety:** метод `station.Init()` не меняет аппаратные параметры микшера (gain, mute, volume). Для управления микшером предусмотрен явный метод `ApplyRecommendedMixer(ctx)`.
