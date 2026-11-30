package drivers

import (
	"context"
	"errors"
	"io"
	"log"
	"testing"

	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/hal"
)

func buildStation(t *testing.T, id string) platform.Station {
	t.Helper()
	r := platform.NewRegistry()
	RegisterAll(r)
	f, ok := r.Get(id)
	if !ok {
		t.Fatalf("no factory for %s", id)
	}
	st, err := f(platform.Options{Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatalf("build %s: %v", id, err)
	}
	return st
}

func TestRegisterAllAndDetect(t *testing.T) {
	r := platform.NewRegistry()
	RegisterAll(r)

	models := []string{
		"station-lite", "station-lite-2",
		"station-mini", "station-mini-2", "station-mini-3", "station-mini-3-pro",
		"station-street", "station-midi", "station-2", "station-max", "station-3",
		"generic",
	}
	for _, id := range models {
		if _, ok := r.Get(id); !ok {
			t.Fatalf("factory %q not registered", id)
		}
	}

	st, err := r.Detect(platform.Options{}, "station-midi")
	if err != nil {
		t.Fatalf("Detect station-midi: %v", err)
	}
	defer st.Close()
	if st.ID() != "station-midi" || st.Platform() != "cucumber" {
		t.Fatalf("unexpected station info: %s / %s", st.ID(), st.Platform())
	}

	st3, err := r.Detect(platform.Options{}, "station-3")
	if err != nil {
		t.Fatalf("Detect station-3: %v", err)
	}
	defer st3.Close()
	if st3.ID() != "station-3" || st3.Platform() != "orion" {
		t.Fatalf("unexpected station info: %s / %s", st3.ID(), st3.Platform())
	}

	stPlum, err := r.Detect(platform.Options{}, "plum")
	if err != nil {
		t.Fatalf("Detect plum: %v", err)
	}
	defer stPlum.Close()
	if stPlum.ID() != "station-lite-2" || stPlum.Platform() != "plum" {
		t.Fatalf("unexpected station info: %s / %s", stPlum.ID(), stPlum.Platform())
	}

	if _, err := r.Detect(platform.Options{}, "nonexistent"); err == nil {
		t.Fatal("expected error for unknown override")
	}
}

// These tests construct factories only. In particular they never call Init,
// play audio or Close (some hardware drivers blank LEDs during Close).
func TestFactoryIdentityAliases(t *testing.T) {
	r := platform.NewRegistry()
	RegisterAll(r)
	for _, tc := range []struct{ alias, id string }{
		{"yandexmini", "station-mini"},
		{"yandexmini_2", "station-mini-2"},
		{"cucumber", "station-midi"},
		{"yandexmidi", "station-2"},
		{"station-2", "station-2"},
		{"yandexstation_2", "station-max"},
		{"yandexmax", "station-max"},
		{"plum", "station-lite-2"},
		{"bergamot", "station-mini-3"},
		{"pickle", "station-mini-3-pro"},
		{"mango", "station-street"},
		{"mini3pro", "station-mini-3-pro"},
		{"orion", "station-3"},
	} {
		t.Run(tc.alias, func(t *testing.T) {
			st, err := r.Detect(platform.Options{Logger: log.New(io.Discard, "", 0)}, tc.alias)
			if err != nil {
				t.Fatal(err)
			}
			if st.ID() != tc.id {
				t.Fatalf("%s built %s, want %s", tc.alias, st.ID(), tc.id)
			}
		})
	}
	for _, alias := range []string{"yandexstation", "station-1", "chiron", "duo-max", "pickle2", "station-mini-4", "station-lite-3"} {
		if _, ok := r.Get(alias); ok {
			t.Errorf("unsupported identity %q has a factory", alias)
		}
		if st, err := r.Detect(platform.Options{}, alias); err == nil || st != nil {
			t.Errorf("unsupported override %q succeeded", alias)
		}
	}
}

func TestStationProfilesMatchDeviceRegistry(t *testing.T) {
	models := []string{
		"station-lite", "station-lite-2",
		"station-mini", "station-mini-2", "station-mini-3", "station-mini-3-pro",
		"station-street", "station-midi", "station-2", "station-max", "station-3",
		"generic",
	}
	for _, id := range models {
		st := buildStation(t, id)
		caps := st.Capabilities().Normalize()
		if caps.Model != id {
			t.Errorf("%s: capabilities model mismatch: %q", id, caps.Model)
		}
		if len(caps.Features) == 0 {
			t.Errorf("%s: no features", id)
		}
		st.Close()
	}
}

func TestBundledAudio_MuteUnsupported(t *testing.T) {
	for name, st := range map[string]platform.Station{
		"mini": buildStation(t, "station-mini"),
		"midi": buildStation(t, "station-midi"),
		"max":  buildStation(t, "station-max"),
	} {
		a := st.Audio()
		if err := a.SetMuted(true); !errors.Is(err, hal.ErrUnsupported) {
			t.Fatalf("%s: expected ErrUnsupported from SetMuted, got %v", name, err)
		}
		if _, err := a.IsMuted(); !errors.Is(err, hal.ErrUnsupported) {
			t.Fatalf("%s: expected ErrUnsupported from IsMuted, got %v", name, err)
		}
		st.Close()
	}
}

func TestStationAudio_FormatRejection(t *testing.T) {
	ctx := context.Background()
	dummyPCM := []byte{1, 2, 3, 4}

	for _, st := range []platform.Station{
		buildStation(t, "station-lite"),
		buildStation(t, "station-mini"),
		buildStation(t, "station-mini-3-pro"),
		buildStation(t, "station-street"),
		buildStation(t, "station-midi"),
		buildStation(t, "station-max"),
	} {
		defer st.Close()
		if err := st.Audio().PlayStream(ctx, dummyPCM, "audio/opus"); err == nil {
			t.Fatalf("%s: expected PlayStream to reject audio/opus", st.ID())
		}
	}
}

func TestStationAudio_StopPlaybackBeforeStart(t *testing.T) {
	for _, st := range []platform.Station{
		buildStation(t, "station-lite"),
		buildStation(t, "generic"),
	} {
		defer st.Close()
		if err := st.Audio().StopPlayback(); err != nil {
			t.Fatalf("%s: StopPlayback before start failed: %v", st.ID(), err)
		}
	}
}
