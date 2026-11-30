# Building YASS

> Translated: [docs/ru/BUILDING.md](ru/BUILDING.md) (Russian).

## Requirements

- Go 1.23 or newer. YASS has **zero third-party Go dependencies**, so
  no `go mod download` is needed and builds are fully offline.

## Build and test

```bash
go build ./...            # everything
go build -o bin/yassd ./cmd/yassd
go test ./...             # unit + integration tests
go vet ./...
gofmt -l .                # must print nothing
```

With `make`:

```bash
make build      # bin/yassd
make test
make vet
make fmt        # deliberately format files in place
make fmt-check  # read-only; fail on differences or formatter errors
make all        # fmt-check + vet + test + build (does not reformat)
```

## Cross-compilation

YASS is pure Go (no cgo). Cross-compile from any host:

```bash
# 32-bit ARM userspace (e.g. Lite / some Mini firmware; verify your image)
GOOS=linux GOARCH=arm GOARM=7 go build -o bin/yassd-linux-arm ./cmd/yassd

# 64-bit ARM userspace (e.g. cucumber/Midi and orion; verify your image)
GOOS=linux GOARCH=arm64 go build -o bin/yassd-linux-arm64 ./cmd/yassd

# 64-bit x86 (generic profile, CI)
GOOS=linux GOARCH=amd64 go build -o bin/yassd-linux-amd64 ./cmd/yassd
```

`make cross` builds all three into `bin/`.

Notes:

- The race detector (`go test -race`) requires cgo and a C compiler on
  the host; on a plain Windows machine without gcc it is unavailable.
  Run it on Linux for full coverage.
- In-process mock tests are portable. UNIX-socket IPC depends on host OS
  support; skipped tests are not passing IPC validation. Real sysfs/evdev/
  ALSA paths and tools require the target Linux/Android environment.
- Bundled profiles: Lite 1/2, Mini 1/2/3, Mini 3 Pro (`pickle`, minimal
  audio/amp-mute only), Midi (`cucumber`), Max
  (`yandexstation_2` / `yandexmax`), Station 3 (`orion`), generic.
  `yandexstation` (Station 1) and `yandexmidi` (Station 2)
  remain unsupported, not aliases for older drivers.
- A successful host test or ARM cross-build proves software behavior or
  compilation only, not device compatibility. [Hardware validation](hardware/station-lite.md) records the tested Lite scenarios.
- Cross-build success does not identify the correct userspace ABI. Inspect
  the actual firmware; model names alone do not select GOARCH/GOARM.

## Module path before publishing

The module path is currently the placeholder `yass`. Before publishing
under a repository URL, rename it consistently:

```bash
go mod edit -module github.com/<owner>/yass
# update every import path:
grep -rl '"yass/' --include='*.go' . | xargs sed -i 's|"yass/|"github.com/<owner>/yass/|g'
grep -rl '"yass"' --include='*.go' . | xargs sed -i 's|"yass"|"github.com/<owner>/yass"|g'
go build ./... && go test ./...
```

## Copying the project out

```bash
cp -r yass/ /somewhere/fresh
cd /somewhere/fresh && go build ./... && go test ./...
```

## Running the daemon

```bash
./yassd -help
./yassd -mock                          # mock device, random token
./yassd -model station-lite            # force a model on a real device
./yassd -socket /run/yassd.sock -token <hex>
./yassd -apps /data/yass/apps.json     # start with supervised apps
./yassd -version
```

The daemon exits cleanly on SIGINT/SIGTERM.
