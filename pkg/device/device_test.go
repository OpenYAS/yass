package device

import (
	"testing"

	"github.com/OpenYAS/yass/pkg/capability"
)

func TestIdentify(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"station-lite", ModelLite},
		{"yandexmicro", ModelLite},
		{"Amlogic A113X Station Micro", ModelLite},
		{"station-mini", ModelMini},
		{"Yandex Station Mini 2", ModelMini2},
		{"audiocodec", ModelMini},
		{"rk3308", ModelMini},
		{"cucumber", ModelMidi},
		{"yandexmidi", ModelStation2},
		{"yandex,station-midi\x00amlogic,axg", ModelStation2},
		{"Yandex-Station-gen2", ModelStation2},
		{"Yandex Station 2", ModelStation2},
		{"yandexstation", ModelUnknown},
		{"station-1", ModelUnknown},
		{"chiron", ModelUnknown},
		{"duo-max", ModelUnknown},
		{"yandexstation_2", ModelMax},
		{"yandexmini_2", ModelMini2},
		{"yandex,station-mini2-evt2", ModelMini2},
		{"Station Lite 2", ModelLite2},
		{"station-lite-2", ModelLite2},
		{"Yandex Station Mini 3", ModelMini3},
		{"station-mini-3", ModelMini3},
		{"Yandex Station 3", ModelOrion},
		{"yandex-station3", ModelOrion},
		{"Station Micro\x00", ModelLite},
		{"pickle", ModelMini3Pro},
		{"mango", ModelStreet},
		{"Yandex-Station-Street", ModelStreet},
		{"mango2", ModelUnknown},
		{"Mini 3 Pro", ModelMini3Pro},
		{"mini3pro", ModelMini3Pro},
		{"Yandex Station Mini 3 Pro", ModelMini3Pro},
		{"pickle2", ModelUnknown},
		{"Station Lite 3", ModelUnknown},
		{"Station Mini 4", ModelUnknown},
		{"yandexmini_4", ModelUnknown},
		{"yandexstation_3", ModelUnknown},
		{"Station Max 2", ModelUnknown},
		{"Station Midi Pro", ModelUnknown},
		{"cucumber2", ModelUnknown},
		{"orion-next", ModelUnknown},
		{"AML-AUGESOUND", ModelUnknown},
		{"plum orion", ModelUnknown},
		{"station-mini-3 cucumber", ModelUnknown},
		{"cucumber station-mini-3", ModelUnknown},
		{"station-max yandexstation_2", ModelMax},
		{"station-mini-3 bergamot", ModelMini3},
		{"minimal workstation maximum", ModelUnknown},
		{"notyandexmicro", ModelUnknown},
		{"miniature", ModelUnknown},
		{"prefixcucumbersuffix", ModelUnknown},
		{"yandexmidi AML-AUGESOUND audiocodec", ModelStation2},
		{"station-max", ModelMax},
		{"Station Max", ModelMax},
		{"generic", ModelGeneric},
		{"emulator", ModelGeneric},
		{"some random pc", ModelUnknown},
		{"", ModelUnknown},
	}
	for _, c := range cases {
		if got := Identify(c.in); got != c.want {
			t.Errorf("Identify(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestUnsupportedIdentity(t *testing.T) {
	for _, s := range []string{
		"yandexstation", "station-1", "chiron", "station-duo-max", "pickle2",
		"Mini 3 Pro Ultra", "Station 2 Pro", "station-mini-4", "station-lite-3",
		"yandexmini_4", "station-4", "bergamot pro", "yandexstation_3",
	} {
		if !IsUnsupported(s) || Identify(s) != ModelUnknown {
			t.Errorf("%q must be recognized as unsupported", s)
		}
	}
	for _, s := range []string{"desktop", "AML-AUGESOUND", "station-mini-3", "station-lite-2", "yandexstation_2", "cucumber", "generic"} {
		if IsUnsupported(s) {
			t.Errorf("%q must not be recognized as unsupported", s)
		}
	}
}

func TestEveryProfileAlias(t *testing.T) {
	for _, p := range Profiles() {
		for _, alias := range p.Aliases {
			if got := Identify(alias); got != p.ID {
				t.Errorf("Identify(%q) = %q, want %q", alias, got, p.ID)
			}
			if p.ID != ModelGeneric {
				composite := "Amlogic " + alias + " board\x00"
				if got := Identify(composite); got != p.ID {
					t.Errorf("Identify(%q) = %q, want %q", composite, got, p.ID)
				}
			}
		}
	}
}

func TestProfileByID(t *testing.T) {
	if p, ok := ProfileByID(ModelLite); !ok || p.Platform != PlatformYandexMicro {
		t.Fatalf("expected lite profile, got %+v ok=%v", p, ok)
	}
	if _, ok := ProfileByID("nope"); ok {
		t.Fatal("unknown id must not resolve")
	}
}

func TestProfilesConsistent(t *testing.T) {
	ids := map[string]bool{}
	for _, p := range Profiles() {
		if p.ID == "" || p.Platform == "" || p.Name == "" {
			t.Fatalf("incomplete profile: %+v", p)
		}
		if ids[p.ID] {
			t.Fatalf("duplicate profile id %q", p.ID)
		}
		ids[p.ID] = true
		n := (p.Capabilities).Normalize()
		if n.Model != p.ID || n.Platform != p.Platform {
			t.Errorf("profile %q capabilities mismatch model/platform", p.ID)
		}
		for _, f := range n.Features {
			if f == "" {
				t.Errorf("profile %q has empty feature", p.ID)
			}
		}
	}
	if len(ModelIDs()) != len(Profiles()) {
		t.Fatal("ModelIDs count mismatch")
	}
}

func TestProfileMicGainCapabilities(t *testing.T) {
	for _, id := range []string{ModelLite, ModelMidi, ModelOrion} {
		p, ok := ProfileByID(id)
		if !ok {
			t.Fatalf("missing profile %q", id)
		}
		if !p.Capabilities.Normalize().Has(capability.FeatureAudioMicGain) {
			t.Errorf("profile %q must declare %s", id, capability.FeatureAudioMicGain)
		}
	}
}

func BenchmarkIdentify(b *testing.B) {
	dt := "Yandex Station Micro v1.2\x00"
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = Identify(dt)
	}
}

func BenchmarkProfileByID(b *testing.B) {
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = ProfileByID(ModelLite)
	}
}
