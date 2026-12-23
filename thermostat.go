package main

import (
	"fmt"
	"reflect"
	"strings"
	"time"
)

const stamp = "2006-01-02 15:04:05"

type thermostat struct {
	obj
	id, name string
	settings obj
	celsius  bool
}

func newThermostat(o obj) *thermostat {
	s := sub(o, "settings")
	return &thermostat{obj: o, id: str(o, "identifier"), name: str(o, "name"), settings: s, celsius: flagOn(s, "useCelsius")}
}

func (t *thermostat) unit() string {
	if t.celsius {
		return "C"
	}
	return "F"
}
func (t *thermostat) temp(tenths int) any         { return fromTenths(tenths, t.celsius) }
func (t *thermostat) parse(s string) (int, error) { return parseTemp(s, t.celsius) }
func (t *thermostat) localTime() (time.Time, error) {
	return time.Parse(stamp, str(t.obj, "thermostatTime"))
}
func (t *thermostat) climates() []obj { return list(sub(t.obj, "program"), "climates") }
func (t *thermostat) heats() bool {
	return num(t.settings, "heatStages") > 0 || flagOn(t.settings, "hasHeatPump")
}
func (t *thermostat) cools() bool { return num(t.settings, "coolStages") > 0 }

func (t *thermostat) climate(name string) (obj, error) {
	var names []string
	for _, c := range t.climates() {
		if strings.EqualFold(str(c, "name"), name) {
			return c, nil
		}
		names = append(names, str(c, "name"))
	}
	for _, c := range t.climates() {
		if str(c, "climateRef") == name {
			return c, nil
		}
	}
	return nil, usage("No comfort setting named %q on %s; it has: %s.", name, t.name, strings.Join(names, ", "))
}

func (t *thermostat) climateRef(name string) (string, error) {
	c, err := t.climate(name)
	return str(c, "climateRef"), err
}

func (t *thermostat) climateName(ref string) string {
	for _, c := range t.climates() {
		if str(c, "climateRef") == ref {
			return str(c, "name")
		}
	}
	return ref
}

func (t *thermostat) checkSetpoints(heat, cool int) error {
	s := t.settings
	if err := tempIn("Heat setpoint", heat, num(s, "heatRangeLow"), num(s, "heatRangeHigh"), t.celsius); err != nil {
		return err
	}
	if err := tempIn("Cool setpoint", cool, num(s, "coolRangeLow"), num(s, "coolRangeHigh"), t.celsius); err != nil {
		return err
	}
	if str(s, "hvacMode") == "auto" && cool-heat < num(s, "heatCoolMinDelta") {
		return usage("In auto mode the cool setpoint must be at least %s above the heat setpoint.", t.delta(num(s, "heatCoolMinDelta")))
	}
	return nil
}

func (t *thermostat) delta(tenths int) string {
	d := float64(tenths) / 10
	if t.celsius {
		d = d * 5 / 9
	}
	return fmt.Sprintf("%v°%s", round1(d), t.unit())
}

// each runs fn for every selected thermostat. A lone thermostat is simply a
// set of one: the output shape is the same either way.
func (a *app) each(write bool, include []string, fn func(t *thermostat) (obj, error)) (any, error) {
	all, err := a.api.thermostats(nil, append([]string{"Settings"}, include...)...)
	if err != nil {
		return nil, err
	}
	chosen, err := choose(all, a.selector, write)
	if err != nil {
		return nil, err
	}
	results := []obj{}
	var failures []*cliError
	for _, t := range chosen {
		out, err := fn(t)
		if err != nil {
			ce := asCLIError(err)
			if len(chosen) == 1 {
				return nil, ce
			}
			failures = append(failures, ce)
			out = obj{"error": ce}
		}
		out["id"], out["name"] = t.id, t.name
		results = append(results, out)
	}
	if len(failures) > 0 {
		a.partial = fail(failures[0].exit, "partial_failure",
			fmt.Sprintf("%d of %d thermostats failed; see each result's error.", len(failures), len(chosen)), "")
	}
	return obj{"thermostats": results}, nil
}

func choose(all []obj, selector string, write bool) ([]*thermostat, error) {
	var ts []*thermostat
	var names []string
	for _, o := range all {
		t := newThermostat(o)
		ts = append(ts, t)
		names = append(names, fmt.Sprintf("%s (%s)", t.name, t.id))
	}
	known := "This account has: " + strings.Join(names, ", ") + "."
	if len(ts) == 0 {
		return nil, fail(exitFailure, "no_thermostats", "This ecobee account has no thermostats.", "")
	}
	if selector == "" {
		if write && len(ts) > 1 {
			return nil, fail(exitUsage, "thermostat_required",
				"This account has several thermostats, so changes need --thermostat (or --thermostat all).", known)
		}
		return ts, nil
	}
	if strings.EqualFold(selector, "all") {
		return ts, nil
	}
	var out []*thermostat
	seen := map[string]bool{}
	for _, want := range strings.Split(selector, ",") {
		want = strings.TrimSpace(want)
		var match []*thermostat
		for _, t := range ts {
			if t.id == want || strings.EqualFold(t.name, want) {
				match = append(match, t)
			}
		}
		if len(match) != 1 {
			return nil, fail(exitUsage, "thermostat_not_found", fmt.Sprintf("%d thermostats match %q.", len(match), want), known)
		}
		if !seen[match[0].id] {
			seen[match[0].id] = true
			out = append(out, match[0])
		}
	}
	return out, nil
}

type change struct {
	What string `json:"what"`
	From any    `json:"from"`
	To   any    `json:"to"`
}

// The cloud shows a write immediately, but the thermostat syncs back a few
// seconds later and can overwrite it, for instance with its echo of a previous
// write. So a change only counts once it has survived settlePolls.
const (
	settlePolls = 4
	maxPolls    = 15
)

// apply sends a change, then re-reads the thermostat until check passes after
// settling. With --dry-run, or when nothing differs, it only reports.
func (a *app) apply(t *thermostat, changes []change, body obj, include []string, check func(*thermostat) bool) (obj, error) {
	if changes == nil {
		changes = []change{}
	}
	out := obj{"changes": changes, "applied": false}
	if a.dryRun || len(changes) == 0 {
		if a.dryRun {
			out["dry_run"] = true
		}
		return out, nil
	}
	if err := a.api.update(t.id, body); err != nil {
		return nil, err
	}
	out["applied"] = true
	if check == nil { // nothing reliable to read back
		return out, nil
	}
	out["verified"] = false
	time.Sleep(settlePolls * a.poll)
	for i := settlePolls; i < maxPolls; i++ {
		if i > settlePolls {
			time.Sleep(a.poll)
		}
		got, err := a.api.thermostats([]string{t.id}, append([]string{"Settings"}, include...)...)
		if err == nil && len(got) == 1 && check(newThermostat(got[0])) {
			out["verified"] = true
			return out, nil
		}
	}
	a.unverified = true
	return out, nil
}

func same(a, b any) bool { return reflect.DeepEqual(a, b) }
