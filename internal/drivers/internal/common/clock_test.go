package common

import (
	"testing"
)

func TestSegmentClock_Normalize(t *testing.T) {
	c := NewSegmentClock(nil, SegmentClockConfig{
		Name:      "test clock",
		Prefix:    "test:white:clock-",
		ProbeLoc:  "a1",
		DegreeLoc: "deg",
		CenterSymbols: map[rune][]string{
			':': {"p3", "q3"},
			'-': {"m"},
			'+': {"p", "q", "m"},
		},
		ExtraLocs: []string{"p3", "q3", "deg"},
	})

	valid := []struct {
		in   string
		want [6]rune
	}{
		{"", [6]rune{' ', ' ', ' ', ' ', ' ', ' '}},
		{"12:34", [6]rune{'1', '2', ':', '3', '4', ' '}},
		{"12:34 ", [6]rune{'1', '2', ':', '3', '4', ' '}},
		{" 2+5 °", [6]rune{' ', '2', '+', '5', ' ', '\''}},
		{" 2-5 '", [6]rune{' ', '2', '-', '5', ' ', '\''}},
		{"25°", [6]rune{' ', ' ', ' ', '2', '5', '\''}},
		{"-12'", [6]rune{' ', '-', ' ', '1', '2', '\''}},
	}
	for _, tc := range valid {
		got, err := c.normalize(tc.in)
		if err != nil {
			t.Fatalf("normalize(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("normalize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"12:34X",
		"12:349",
		" 2+5 C",
		"12:34*",
		"12*34 ",
		"12:3A ",
		"1234567",
	}
	for _, in := range invalid {
		if got, err := c.normalize(in); err == nil {
			t.Fatalf("normalize(%q) succeeded unexpectedly with %q", in, got)
		}
	}
}

func TestSegmentClock_ZeroBasedUppercaseWrites(t *testing.T) {
	written := map[string]string{}
	c := NewSegmentClock(nil, SegmentClockConfig{
		Name:      "zero-based clock",
		Prefix:    "plum:white:clock",
		ProbeLoc:  "A0",
		Uppercase: true,
		ZeroBased: true,
		DegreeLoc: "DEGREE",
		CenterSymbols: map[rune][]string{
			':': {"DH", "DL"},
		},
		ExtraLocs: []string{"DH", "DL", "DM", "DEGREE"},
	})
	c.WriteNode = func(node, val string) error {
		written[node] = val
		return nil
	}
	if err := c.SetText("12:30"); err != nil {
		t.Fatalf("SetText failed: %v", err)
	}
	if written["plum:white:clockB0"] != "255" || written["plum:white:clockA1"] != "255" ||
		written["plum:white:clockDH"] != "255" || written["plum:white:clockDL"] != "255" ||
		written["plum:white:clockA3"] != "255" || written["plum:white:clockG3"] != "0" {
		t.Fatalf("unexpected zero-based segment map: %+v", written)
	}
	if _, has4 := written["plum:white:clockA4"]; has4 {
		t.Fatalf("zero-based clock must write 0..3 only, saw A4")
	}
}
