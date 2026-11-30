// Package drivers registers all bundled station drivers. The daemon and
// the library facade call RegisterAll explicitly, so the set of
// compiled-in drivers is visible at the call site. Model implementations
// live in per-model subpackages (lite, plum, mini, bergamot, midi, max,
// orion, generic);
// shared driver plumbing is under internal/ and invisible outside this
// subtree.
package drivers

import (
	"yass/internal/drivers/bergamot"
	"yass/internal/drivers/generic"
	"yass/internal/drivers/lite"
	"yass/internal/drivers/mango"
	"yass/internal/drivers/max"
	"yass/internal/drivers/midi"
	"yass/internal/drivers/mini"
	"yass/internal/drivers/orion"
	"yass/internal/drivers/pickle"
	"yass/internal/drivers/plum"
	"yass/internal/drivers/station2"
	"yass/internal/platform"
)

// RegisterAll registers every bundled model driver into the registry.
func RegisterAll(r *platform.Registry) {
	r.Register("station-lite", lite.New)
	r.Register("yandexmicro", lite.New)

	r.Register("station-lite-2", plum.New)
	r.Register("plum", plum.New)

	r.Register("station-mini", mini.New)
	r.Register("yandexmini", mini.New)
	r.Register("station-mini-2", mini.NewMini2)
	r.Register("yandexmini_2", mini.NewMini2)

	r.Register("station-mini-3", bergamot.New)
	r.Register("bergamot", bergamot.New)

	r.Register("station-mini-3-pro", pickle.New)
	r.Register("pickle", pickle.New)
	r.Register("mini3pro", pickle.New)

	r.Register("station-midi", midi.New)
	r.Register("cucumber", midi.New)

	r.Register("station-2", station2.New)
	r.Register("station2", station2.New)
	r.Register("yandexmidi", station2.New)

	r.Register("station-3", orion.New)
	r.Register("orion", orion.New)

	r.Register("station-street", mango.New)
	r.Register("mango", mango.New)

	r.Register("station-max", max.New)
	r.Register("yandexmax", max.New)
	r.Register("yandexstation_2", max.New)

	r.Register("generic", generic.New)
	r.Register("default", generic.New)
	r.Register("mock", generic.New)
	r.Register("emulator", generic.New)
}
