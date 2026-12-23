package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Temperatures travel as integer tenths of a degree Fahrenheit. People see and
// type them in whichever unit the thermostat displays.

const unknownReading = -5000 // the API uses values below this for "no data"

func round1(f float64) float64 { return math.Round(f*10) / 10 }

func fromTenths(tenths int, celsius bool) any {
	if tenths <= unknownReading {
		return nil
	}
	return fromF(float64(tenths)/10, celsius)
}

func fromF(f float64, celsius bool) float64 {
	if celsius {
		return round1((f - 32) * 5 / 9)
	}
	return round1(f)
}

// parseTemp accepts "21.5" in the thermostat's unit, or an explicit "21.5C" / "71F".
func parseTemp(s string, celsius bool) (int, error) {
	v := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), "°", ""))
	if strings.HasSuffix(v, "C") {
		celsius, v = true, v[:len(v)-1]
	} else if strings.HasSuffix(v, "F") {
		celsius, v = false, v[:len(v)-1]
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, usage("%q is not a temperature; use a number like 21, 21C or 70F.", s)
	}
	if !celsius {
		return int(math.Round(f * 10)), nil
	}
	n := int(math.Round((f*9/5 + 32) * 10))
	// Two Fahrenheit tenths can show as the same Celsius tenth. Prefer a whole
	// degree Fahrenheit, so values read from the thermostat survive a round trip.
	for _, near := range []int{n - 1, n + 1} {
		if near%10 == 0 && fromTenths(near, true) == round1(f) {
			return near, nil
		}
	}
	return n, nil
}

func tempIn(what string, tenths, low, high int, celsius bool) error {
	if tenths < low || tenths > high {
		return usage("%s %v is outside this thermostat's allowed range, %v to %v.",
			what, fromTenths(tenths, celsius), fromTenths(low, celsius), fromTenths(high, celsius))
	}
	return nil
}

// Schedules are 7 days (Monday first) of 48 half-hour slots, each holding a
// comfort setting's ref. The CLI shows and accepts "07:00 Home, 22:30 Sleep".

var days = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

func parseDays(s string) ([]int, error) {
	var out []int
	index := func(d string) (int, error) {
		for i, n := range days {
			if d == n {
				return i, nil
			}
		}
		return 0, usage("Unknown day %q; use mon tue wed thu fri sat sun, a range like mon-fri, or all.", d)
	}
	for _, part := range strings.Split(strings.ToLower(s), ",") {
		part = strings.TrimSpace(part)
		if part == "all" {
			part = "mon-sun"
		}
		from, to, ranged := strings.Cut(part, "-")
		a, err := index(from)
		if err != nil {
			return nil, err
		}
		b := a
		if ranged {
			if b, err = index(to); err != nil {
				return nil, err
			}
		}
		for i := a; ; i = (i + 1) % 7 {
			out = append(out, i)
			if i == b {
				break
			}
		}
	}
	return out, nil
}

// parseSlots turns a day spec into 48 slots. Slots before the first time are
// left empty, meaning "carry on from the previous day".
func parseSlots(spec string, ref func(string) (string, error)) ([]string, error) {
	slots := make([]string, 48)
	for _, part := range strings.Split(spec, ",") {
		at, name, ok := strings.Cut(strings.TrimSpace(part), " ")
		hh, mm, ok2 := strings.Cut(at, ":")
		h, err1 := strconv.Atoi(hh)
		m, err2 := strconv.Atoi(mm)
		if !ok || !ok2 || err1 != nil || err2 != nil || h < 0 || h > 23 {
			return nil, usage("Can't read %q; expected entries like \"07:00 Home, 22:30 Sleep\".", strings.TrimSpace(part))
		}
		if m != 0 && m != 30 {
			return nil, usage("%s: schedule times must be on the hour or half hour.", at)
		}
		r, err := ref(strings.TrimSpace(name))
		if err != nil {
			return nil, err
		}
		i := h*2 + m/30
		if slots[i] != "" {
			return nil, usage("%s appears twice in the same day.", at)
		}
		slots[i] = r
	}
	for i := 1; i < 48; i++ {
		if slots[i] == "" {
			slots[i] = slots[i-1]
		}
	}
	return slots, nil
}

func formatSlots(slots []string, name func(string) string) string {
	var out []string
	for i, s := range slots {
		if i == 0 || slots[i-1] != s {
			out = append(out, fmt.Sprintf("%02d:%02d %s", i/2, i%2*30, name(s)))
		}
	}
	return strings.Join(out, ", ")
}
