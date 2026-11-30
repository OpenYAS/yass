# Сборка YASS

English version: [../BUILDING.md](../BUILDING.md).

## Требования

- Go 1.23 или новее. У YASS **ноль сторонних Go-зависимостей**, поэтому
  `go mod download` не нужен, а сборки полностью офлайн.

## Сборка и тесты

```bash
go build ./...            # всё
go build -o bin/yassd ./cmd/yassd
go test ./...             # unit + интеграционные тесты
go vet ./...
gofmt -l .                # должен напечатать пустоту
```

Через `make`:

```bash
make build      # bin/yassd
make test
make vet
make fmt        # намеренно форматирует файлы на месте
make fmt-check  # только проверка; ошибка при отличиях или сбое formatter
make all        # fmt-check + vet + test + build (не меняет форматирование)
```

## Кросс-компиляция

YASS — чистый Go (без cgo). Кросс-компиляция с любого хоста:

```bash
# 32-бит ARM userspace (Лайт / некоторые прошивки Мини; проверьте образ)
GOOS=linux GOARCH=arm GOARM=7 go build -o bin/yassd-linux-arm ./cmd/yassd

# 64-бит ARM userspace (cucumber/Миди и orion; проверьте свой образ)
GOOS=linux GOARCH=arm64 go build -o bin/yassd-linux-arm64 ./cmd/yassd

# 64-бит x86 (generic-профиль, CI)
GOOS=linux GOARCH=amd64 go build -o bin/yassd-linux-amd64 ./cmd/yassd
```

`make cross` собирает все три в `bin/`.

Примечания:

- Детектор гонок (`go test -race`) требует cgo и C-компилятор на хосте;
  на Windows-машине без gcc он недоступен. Для полного покрытия
  запускайте на Linux.
- In-process mock-тесты переносимы. IPC через UNIX-сокеты зависит от
  поддержки ОС; пропущенный тест не подтверждает работу IPC. Реальные
  sysfs/evdev/ALSA и утилиты требуют подходящего Linux/Android-окружения.
- Профили: Лайт 1/2, Мини 1/2/3, Мини 3 Про (`pickle`, минимальный
  профиль аудио/amp-mute), Миди (`cucumber`), Макс
  (`yandexstation_2` / `yandexmax`), Станция 3 (`orion`), generic.
  `yandexstation` (Станция 1) и `yandexmidi` (Станция 2)
  не поддержаны, не являются алиасами старых драйверов.
- Тесты хоста или ARM-кросс-сборка проверяют логику/компиляцию, не
  совместимость. Отдельные проверки на физической [Lite 1](../hardware/station-lite.md) перечислены по сценариям.
- Кросс-сборка не определяет ABI userspace. Проверяйте фактическую
  прошивку: одного имени модели недостаточно для GOARCH/GOARM.

## Подключение опубликованного модуля

`go get github.com/OpenYAS/yass@v0.3.0-alpha.1` устанавливает SDK указанной версии.
Используйте канонические импорты из примеров.

## Копирование проекта

Репозиторий самодостаточен: нет `replace`-директив, нет локальных путей
в `go.mod`, нет генерируемых файлов. Сохраните обе copyright-строки LICENSE:
перенесённый код сохраняет исходную атрибуцию OpenQuasar. Атрибуция — не
runtime-зависимость. Копия каталога собирается и тестируется без доступа
к исходному репозиторию:

```bash
cp -r yass/ /somewhere/fresh
cd /somewhere/fresh && go build ./... && go test ./...
```

## Запуск демона

```bash
./yassd -help
./yassd -mock                          # mock-устройство, случайный токен
./yassd -model station-lite            # задать модель на реальном устройстве
./yassd -socket /run/yassd.sock -token <hex>
./yassd -apps /data/yass/apps.json     # старт с управляемыми приложениями
./yassd -version
```

Демон аккуратно завершается по SIGINT/SIGTERM.
