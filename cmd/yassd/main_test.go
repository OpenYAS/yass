package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/OpenYAS/yass/internal/runtime"
	"github.com/OpenYAS/yass/pkg/ipc"
)

func TestReadAppsStrictBoundedValidation(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		valid      bool
	}{
		{"single", `{"id":"one","binary":"probe"}`, true},
		{"array", `[{"id":"one","binary":"probe"}]`, true},
		{"empty-array", `[]`, true},
		{"unknown", `{"id":"one","binary":"probe","typo":true}`, false},
		{"nested-unknown", `{"id":"one","binary":"probe","restart":{"typo":true}}`, false},
		{"trailing", `{"id":"one","binary":"probe"} {}`, false},
		{"null", `null`, false},
		{"null-element", `[null]`, false},
		{"duplicate", `[{"id":"one","binary":"probe"},{"id":"one","binary":"probe"}]`, false},
		{"missing-binary", `{"id":"one"}`, false},
		{"permission", `{"id":"one","binary":"probe","permissions":["root"]}`, false},
		{"restart", `{"id":"one","binary":"probe","restart":{"backoff_ms":-1}}`, false},
		{"oversized", strings.Repeat(" ", 1024*1024+1), false},
		{"too-many", `[` + strings.TrimSuffix(strings.Repeat(`{"id":"one","binary":"probe"},`, 129), ",") + `]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "apps.json")
			if err := os.WriteFile(file, []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := readApps(file)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
		})
	}
}

func cliDaemon(t *testing.T) *runtime.Daemon {
	t.Helper()
	dir, err := os.MkdirTemp(os.TempDir(), "yc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	d, err := runtime.New(runtime.Options{Mock: true, SocketPath: filepath.Join(dir, "s"), MasterToken: "token"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestLaunchAfterServingAndRollback(t *testing.T) {
	d := cliDaemon(t)
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "ready")
	first := runtime.Manifest{ID: "cli-probe", Binary: exe, Args: []string{"-test.run=^TestCLIAppHelper$", "--", marker}}
	if err := startApps(d.Supervisor(), []runtime.Manifest{first}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("app could not call IPC immediately after launch")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := d.Supervisor().Stop(first.ID); err != nil {
		t.Fatal(err)
	}
	missing := runtime.Manifest{ID: "missing", Binary: "definitely-not-yass-app-xyz"}
	if err := startApps(d.Supervisor(), []runtime.Manifest{first, missing}); err == nil {
		t.Fatal("missing app launch succeeded")
	}
	if len(d.Supervisor().List()) != 0 {
		t.Fatal("launch failure left previous apps registered")
	}
}

func TestCLIAppHelper(t *testing.T) {
	if os.Getenv("YASS_APP_ID") != "cli-probe" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := ipc.Dial(os.Getenv("YASS_SOCKET"), os.Getenv("YASS_TOKEN")).Device(ctx); err != nil {
		os.Exit(2)
	}
	if err := os.WriteFile(os.Args[len(os.Args)-1], []byte("ready"), 0600); err != nil {
		os.Exit(3)
	}
	time.Sleep(time.Minute)
	os.Exit(0)
}
