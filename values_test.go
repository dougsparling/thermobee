package main

import (
	"fmt"
	"testing"
)

func TestTemperatureRoundTrip(t *testing.T) {
	for f := 400; f <= 950; f += 10 { // whole degrees Fahrenheit, shown in Celsius
		shown := fmt.Sprint(fromTenths(f, true))
		if got, err := parseTemp(shown, true); err != nil || got != f {
			t.Errorf("%d shows as %sC but parses to %d (%v)", f, shown, got, err)
		}
	}
	for in, want := range map[string]int{"22": 716, "22C": 716, "70F": 700, "21.5°c": 707, "-5": 230} {
		if got, err := parseTemp(in, true); err != nil || got != want {
			t.Errorf("parseTemp(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "warm", "NaN", "Inf"} {
		if _, err := parseTemp(in, true); err == nil {
			t.Errorf("parseTemp(%q) should fail", in)
		}
	}
}

func TestSlots(t *testing.T) {
	ref := func(s string) (string, error) { return s, nil }
	got, err := parseSlots("06:30 Movie night, 22:00 Sleep", ref)
	if err != nil || got[0] != "" || got[13] != "Movie night" || got[43] != "Movie night" || got[47] != "Sleep" {
		t.Errorf("parseSlots = %q, %v", got, err)
	}
	for _, bad := range []string{"", "06:15 Home", "24:00 Home", "0630 Home", "06:30", "06:30 Home, 06:30 Away", "06:30 Home,"} {
		if _, err := parseSlots(bad, ref); err == nil {
			t.Errorf("parseSlots(%q) should fail", bad)
		}
	}
}

func TestDays(t *testing.T) {
	for in, want := range map[string]string{"all": "[0 1 2 3 4 5 6]", "mon-fri": "[0 1 2 3 4]", "Sat,sun": "[5 6]", "fri-mon": "[4 5 6 0]"} {
		if got, err := parseDays(in); err != nil || fmt.Sprint(got) != want {
			t.Errorf("parseDays(%q) = %v, %v", in, got, err)
		}
	}
	if _, err := parseDays("weekday"); err == nil {
		t.Error("unknown day should fail")
	}
}
