package main

import (
	"flag"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// setting maps a friendly name onto one writable API field. Installer-level
// settings (wiring, compressor protection, staging) are left out on purpose:
// a wrong value there can damage equipment.
type setting struct {
	name, section, field string
	kind                 settingKind
	min, max             int // for whole and delta kinds, in API units
	choices              []string
	about                string
}

type settingKind int

const (
	boolean  settingKind = iota
	inverted             // the API field means the opposite of the name
	whole
	degrees // absolute temperature
	delta   // temperature difference
	choice
	enabled // "enabled" / "disabled" strings
)

var settings = []setting{
	{name: "preheat", section: "settings", field: "disablePreHeating", kind: inverted, about: "start heating early to reach a warmer period's setpoint on time"},
	{name: "precool", section: "settings", field: "disablePreCooling", kind: inverted, about: "start cooling early to reach a cooler period's setpoint on time"},
	{name: "smart-home-away", section: "settings", field: "autoAway", kind: boolean, about: "let detected occupancy override the schedule"},
	{name: "follow-me", section: "settings", field: "followMeComfort", kind: boolean, about: "favor temperature sensors in occupied rooms"},
	{name: "eco-plus", section: "energy", field: "energyFeatureState", kind: enabled, about: "eco+ energy saving features (master switch)"},
	{name: "hold-default", section: "settings", field: "holdAction", kind: choice, choices: []string{"nextPeriod", "useEndTime2hour", "useEndTime4hour", "indefinite", "askMe"}, about: "how long a hold set on the thermostat itself lasts"},
	{name: "fan-minutes", section: "settings", field: "fanMinOnTime", kind: whole, max: 55, about: "minimum minutes per hour to run the fan"},
	{name: "smart-circulation", section: "settings", field: "smartCirculation", kind: boolean, about: "run the fan to even out temperatures between sensors"},
	{name: "auto-mode", section: "settings", field: "autoHeatCoolFeatureEnabled", kind: boolean, about: "allow the auto (heat and cool) mode"},
	{name: "auto-gap", section: "settings", field: "heatCoolMinDelta", kind: delta, min: 20, max: 100, about: "minimum gap between heat and cool setpoints in auto mode"},
	{name: "heat-min", section: "settings", field: "heatRangeLow", kind: degrees, about: "lowest heat setpoint allowed"},
	{name: "heat-max", section: "settings", field: "heatRangeHigh", kind: degrees, about: "highest heat setpoint allowed"},
	{name: "cool-min", section: "settings", field: "coolRangeLow", kind: degrees, about: "lowest cool setpoint allowed"},
	{name: "cool-max", section: "settings", field: "coolRangeHigh", kind: degrees, about: "highest cool setpoint allowed"},
	{name: "temperature-correction", section: "settings", field: "tempCorrection", kind: delta, min: -100, max: 100, about: "calibration offset for the thermostat's own temperature reading"},
	{name: "cold-alert", section: "settings", field: "coldTempAlertEnabled", kind: boolean, about: "alert when it gets too cold"},
	{name: "cold-alert-at", section: "settings", field: "coldTempAlert", kind: degrees, about: "temperature for the cold alert"},
	{name: "hot-alert", section: "settings", field: "hotTempAlertEnabled", kind: boolean, about: "alert when it gets too hot"},
	{name: "hot-alert-at", section: "settings", field: "hotTempAlert", kind: degrees, about: "temperature for the hot alert"},
	{name: "offline-alert", section: "settings", field: "wifiOfflineAlert", kind: boolean, about: "alert when the thermostat loses its connection"},
	{name: "celsius", section: "settings", field: "useCelsius", kind: boolean, about: "show Celsius; also changes this CLI's default unit"},
	{name: "12-hour-clock", section: "settings", field: "useTimeFormat12", kind: boolean, about: "show 12-hour time on the thermostat"},
	{name: "screen-brightness", section: "settings", field: "backlightOnIntensity", kind: whole, max: 10, about: "active screen brightness"},
	{name: "standby-brightness", section: "settings", field: "backlightSleepIntensity", kind: whole, max: 10, about: "standby screen brightness"},
	{name: "screen-timeout", section: "settings", field: "backlightOffTime", kind: whole, min: 5, max: 600, about: "seconds before the screen goes to standby"},
	{name: "screen-off-in-sleep", section: "settings", field: "backlightOffDuringSleep", kind: boolean, about: "turn the screen off during the Sleep comfort setting"},
	{name: "alert-volume", section: "settings", field: "soundAlertVolume", kind: whole, max: 10, about: "alert sound volume"},
	{name: "touch-volume", section: "settings", field: "soundTickVolume", kind: whole, max: 10, about: "screen touch sound volume"},
}

var settingIncludes = []string{"Energy", "Program"}

func (s setting) present(t *thermostat) bool {
	v, ok := sub(t.obj, s.section)[s.field]
	return ok && v != nil
}

func parseOnOff(v string) (bool, error) {
	switch strings.ToLower(v) {
	case "on", "true", "yes":
		return true, nil
	case "off", "false", "no":
		return false, nil
	}
	return false, usage("%q should be on or off.", v)
}

func (s setting) read(t *thermostat) any { return s.show(t, sub(t.obj, s.section)[s.field]) }

func (s setting) show(t *thermostat, raw any) any {
	f, _ := raw.(float64)
	switch s.kind {
	case inverted:
		b, _ := raw.(bool)
		return !b
	case enabled:
		return raw == "enabled"
	case degrees:
		return t.temp(int(f))
	case delta:
		if t.celsius {
			return round1(f / 10 * 5 / 9)
		}
		return round1(f / 10)
	case whole:
		return int(f)
	}
	return raw
}

// parse converts typed text to the API's value, as JSON would decode it.
func (s setting) parse(t *thermostat, v string) (any, error) {
	switch s.kind {
	case boolean, inverted, enabled:
		b, err := parseOnOff(v)
		if err != nil {
			return nil, err
		}
		if s.kind == enabled {
			if b {
				return "enabled", nil
			}
			return "disabled", nil
		}
		return b != (s.kind == inverted), nil
	case choice:
		for _, c := range s.choices {
			if strings.EqualFold(c, v) {
				return c, nil
			}
		}
		return nil, usage("%s must be one of %s.", s.name, strings.Join(s.choices, ", "))
	case degrees:
		n, err := t.parse(v)
		if err != nil {
			return nil, err
		}
		low, high := num(t.settings, "heatMinTemp"), num(t.settings, "coolMaxTemp")
		if err := tempIn(s.name, n, low, high, t.celsius); err != nil {
			return nil, err
		}
		return float64(n), nil
	case delta:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(f) {
			return nil, usage("%s must be a number of degrees.", s.name)
		}
		if t.celsius {
			f = f * 9 / 5
		}
		n := int(math.Round(f * 10))
		if n < s.min || n > s.max {
			return nil, usage("%s must be between %v and %v.", s.name, s.show(t, float64(s.min)), s.show(t, float64(s.max)))
		}
		return float64(n), nil
	default:
		n, err := strconv.Atoi(v)
		if err != nil || n < s.min || n > s.max {
			return nil, usage("%s must be a whole number from %d to %d.", s.name, s.min, s.max)
		}
		return float64(n), nil
	}
}

func (s setting) values() string {
	switch s.kind {
	case choice:
		return strings.Join(s.choices, "|")
	case degrees:
		return "TEMP"
	case delta:
		return "DEGREES"
	case whole:
		return fmt.Sprintf("%d-%d", s.min, s.max)
	}
	return "on|off"
}

func settingsCommand() *command {
	var table strings.Builder
	for _, s := range settings {
		fmt.Fprintf(&table, "\n  %-24s %s\n      %s", s.name, s.values(), s.about)
	}
	return &command{name: "settings", summary: "Read and change thermostat settings", subs: []*command{
		{name: "get", target: true, summary: "Show the settings this thermostat exposes",
			help: "`thermobee settings set --help` explains each one.",
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, _ []string) (any, error) {
					return a.each(false, settingIncludes, func(t *thermostat) (obj, error) {
						out := obj{}
						for _, s := range settings {
							if s.present(t) {
								out[s.name] = s.read(t)
							}
						}
						return obj{"settings": out, "unit": t.unit()}, nil
					})
				}
			}},
		{name: "set", args: "NAME=VALUE ...", target: true, write: true, summary: "Change one or more settings",
			help: `
Example:
  thermobee settings set preheat=off fan-minutes=10

Settings:` + table.String() + `

To undo, set the "from" values shown in the result. Changing a setpoint limit (heat-min,
heat-max, cool-min, cool-max) or auto-gap can also make ecobee move comfort settings
that no longer fit, and it won't move them back. Those changes save a backup first; after
undoing the setting, run ` + "`thermobee backup restore`" + ` with the backup from the result. Installer settings such as wiring
and compressor protection are deliberately not available.`,
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, args []string) (any, error) {
					if len(args) == 0 {
						return nil, usage("Expected at least one NAME=VALUE.")
					}
					return a.each(true, settingIncludes, func(t *thermostat) (obj, error) {
						type edit struct {
							s setting
							v any
						}
						var edits []edit
						var ch []change
						body := obj{}
						for _, arg := range args {
							name, val, ok := strings.Cut(arg, "=")
							if !ok {
								return nil, usage("Can't read %q; expected NAME=VALUE.", arg)
							}
							var s *setting
							for i := range settings {
								if settings[i].name == name {
									s = &settings[i]
								}
							}
							if s == nil {
								return nil, usage("Unknown setting %q.", name)
							}
							if !s.present(t) {
								return nil, fail(exitUnsupported, "unsupported", t.name+" doesn't have the setting "+name+".", "Run `thermobee capabilities`.")
							}
							v, err := s.parse(t, val)
							if err != nil {
								return nil, err
							}
							if same(v, sub(t.obj, s.section)[s.field]) {
								continue
							}
							edits = append(edits, edit{*s, v})
							ch = append(ch, change{s.name, s.read(t), s.show(t, v)})
							if body[s.section] == nil {
								body[s.section] = obj{}
							}
							sub(body, s.section)[s.field] = v
						}
						var saved string
						for _, e := range edits {
							switch e.s.name {
							case "heat-min", "heat-max", "cool-min", "cool-max", "auto-gap":
								if saved == "" && !a.dryRun && sub(t.obj, "program") != nil {
									var err error
									if saved, err = a.saveBackup(t); err != nil {
										return nil, err
									}
								}
							}
						}
						var pending []string
						out, err := a.apply(t, ch, obj{"thermostat": body}, settingIncludes, func(g *thermostat) bool {
							pending = nil
							for _, e := range edits {
								if !same(sub(g.obj, e.s.section)[e.s.field], e.v) {
									pending = append(pending, e.s.name)
								}
							}
							return len(pending) == 0
						})
						if err == nil && saved != "" {
							out["backup"] = saved
						}
						if err == nil && len(pending) > 0 {
							out["pending"] = pending
						}
						return out, err
					})
				}
			}},
	}}
}
