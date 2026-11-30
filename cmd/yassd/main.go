// Command yassd is the YASS daemon: it detects the station hardware,
// initializes the matching driver and serves the local IPC API over a
// UNIX domain socket.
//
// Usage:
//
//	yassd [flags]
//
// Flags:
//
//	-socket   UNIX socket path (default: /tmp/yassd.sock)
//	-token    master API token (default: random, printed to stdout)
//	-model    force a station model ("station-lite", "station-mini", ...)
//	-mock     use the in-memory mock device instead of hardware
//	-apps     JSON file with an array of application manifests
//	-version  print the version and exit
//
// The daemon handles SIGINT/SIGTERM with a graceful shutdown. Run it
// without flags on a station; run with -mock anywhere else.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/internal/runtime"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("[yassd] ")

	socket := flag.String("socket", filepath.Join(os.TempDir(), "yassd.sock"), "UNIX socket path")
	tokenFlag := flag.String("token", "", "master API token (default: random)")
	model := flag.String("model", "", "force station model (e.g. station-lite)")
	mock := flag.Bool("mock", false, "use the in-memory mock device")
	appsFile := flag.String("apps", "", "JSON file with application manifests")
	version := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *version {
		fmt.Println("yassd", yass.Version)
		return
	}

	token := *tokenFlag
	if token == "" {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			log.Fatalf("generate token: %v", err)
		}
		token = hex.EncodeToString(buf)
	}

	var manifests []runtime.Manifest
	if *appsFile != "" {
		var err error
		manifests, err = readApps(*appsFile)
		if err != nil {
			log.Fatalf("apps: %v", err)
		}
	}

	lg := log.Default()
	opts := runtime.Options{
		Mock:        *mock,
		Model:       *model,
		SocketPath:  *socket,
		MasterToken: token,
		Logger:      lg,
	}
	d, err := runtime.New(opts)
	if err != nil {
		log.Fatalf("init: %v", err)
	}

	if err := d.Start(); err != nil {
		_ = d.Close()
		log.Fatalf("start: %v", err)
	}

	// Apps may call IPC immediately on startup; serve only after validation,
	// but before launching. Any launch failure rolls the runtime back.
	if err := startApps(d.Supervisor(), manifests); err != nil {
		_ = d.Close()
		log.Fatalf("apps: %v", err)
	}

	fmt.Printf("socket: %s\n", *socket)
	if *tokenFlag == "" {
		// The random token is printed once for local debugging. Restrict
		// it when running on a shared device.
		fmt.Printf("token (keep local): %s\n", token)
	}
	log.Printf("device: %s (%s) — capabilities: %v", d.Capabilities().Model, d.Capabilities().Platform, d.Capabilities().Features)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	log.Printf("shutting down")
	if err := d.Close(); err != nil {
		log.Printf("shutdown: %v", err)
	}
	log.Printf("stopped")
}

// readApps strictly parses and validates a bounded file before hardware init
// or serving. Both a single manifest and an array retain their wire shape.
func readApps(path string) ([]runtime.Manifest, error) {
	const maxBytes = 1024 * 1024
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, errors.New("manifest file exceeds 1 MiB")
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || (data[0] != '[' && data[0] != '{') {
		return nil, errors.New("expected manifest object or array")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var list []runtime.Manifest
	if data[0] == '[' {
		err = dec.Decode(&list)
	} else {
		var single runtime.Manifest
		err = dec.Decode(&single)
		list = []runtime.Manifest{single}
	}
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("expected exactly one manifest document")
	}
	if len(list) > 128 {
		return nil, errors.New("at most 128 applications are allowed")
	}
	seen := make(map[string]bool)
	for i := range list {
		m := &list[i]
		if err := m.Validate(); err != nil {
			return nil, err
		}
		if seen[m.ID] {
			return nil, fmt.Errorf("duplicate app %q", m.ID)
		}
		seen[m.ID] = true
	}
	return list, nil
}

func startApps(sup *runtime.Supervisor, list []runtime.Manifest) error {
	var started []string
	for _, m := range list {
		if err := sup.Start(m); err != nil {
			for i := len(started) - 1; i >= 0; i-- {
				_ = sup.Stop(started[i])
			}
			return fmt.Errorf("app %s: %w", m.ID, err)
		}
		started = append(started, m.ID)
	}
	return nil
}
