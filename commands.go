package main

import (
	"flag"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

func root() *command {
	return &command{name: "thermobee", summary: "Control ecobee thermostats. Unofficial; not affiliated with ecobee.",
		help: `
Output is JSON on stdout. Errors are JSON on stderr: {"error": {code, message, hint}}.
Exit codes: 0 ok, 1 failure, 2 bad usage, 3 login needed, 4 not supported by this
thermostat, 5 accepted by ecobee but not confirmed when read back.

Results are always {"thermostats": [...]}, one entry per thermostat. Reads cover every
thermostat unless you pass --thermostat. Changes need --thermostat only when the
account has more than one.

Temperatures use the thermostat's own display unit, given as "unit" in the output. Add
C or F to be explicit: 21.5C, 70F. Times are the thermostat's local time, 24-hour.

Suggested workflow for agents:
  1. thermobee capabilities   what this thermostat has, and the settings it exposes
  2. thermobee status         current state, plus notes on anything overriding the schedule
  3. Run a change with --dry-run, show the user the result, then run it for real.
Changes affect someone's home, so make only the ones the user asked for. After sending
one, thermobee waits about 5 seconds, reads it back and reports "verified". Make changes
one at a time: the thermostat can drop changes that arrive together.`,
		subs: []*command{
			{name: "login", summary: "Sign in to ecobee (a person must run this in a terminal)",
				help: `
Prompts for the ecobee email, password and, if enabled, an authenticator app or SMS
code. The password goes only to ecobee and isn't saved. The resulting tokens are saved
on this computer, readable only by the current user.

Agents: don't run this or ask for the password. Ask the user to run it themselves.`,
				setup: func(fs *flag.FlagSet) runFunc {
					return func(a *app, _ []string) (any, error) {
						ask, err := terminalPrompt()
						if err != nil {
							return nil, err
						}
						if err := a.api.auth.login(ask); err != nil {
							return nil, err
						}
						return obj{"logged_in": true, "tokens": a.api.auth.path()}, nil
					}
				}},
			{name: "logout", summary: "Delete the saved login from this computer",
				help: "Schedule backups are kept.",
				setup: func(fs *flag.FlagSet) runFunc {
					return func(a *app, _ []string) (any, error) {
						err := os.Remove(a.api.auth.path())
						if err != nil && !os.IsNotExist(err) {
							return nil, err
						}
						return obj{"logged_in": false}, nil
					}
				}},
			statusCommand(), capabilitiesCommand(), scheduleCommand(), comfortCommand(), holdCommand(),
			vacationCommand(), modeCommand(), settingsCommand(), historyCommand(), sensorsCommand(), weatherCommand(),
			alertsCommand(), messageCommand(), remindersCommand(), renameCommand(), backupCommand(), rawCommand(), skillCommand(),
			{name: "version", summary: "Print the version", setup: func(fs *flag.FlagSet) runFunc {
				return func(*app, []string) (any, error) { return obj{"version": version}, nil }
			}},
		}}
}

func (t *thermostat) eventView(e obj) obj {
	out := obj{"type": str(e, "type"), "running": flagOn(e, "running"),
		"start": str(e, "startDate") + " " + str(e, "startTime"), "end": str(e, "endDate") + " " + str(e, "endTime"),
		"heat": t.temp(num(e, "heatHoldTemp")), "cool": t.temp(num(e, "coolHoldTemp")), "fan": str(e, "fan")}
	if n := str(e, "name"); n != "" {
		out["name"] = n
	}
	if r := str(e, "holdClimateRef"); r != "" {
		out["comfort"] = t.climateName(r)
	}
	return out
}

// running returns the event currently overriding the schedule, if any.
func (t *thermostat) running() obj {
	for _, e := range list(t.obj, "events") {
		if flagOn(e, "running") {
			return e
		}
	}
	return nil
}

func (t *thermostat) notes() []string {
	out := []string{}
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }
	if rt := sub(t.obj, "runtime"); rt != nil && !flagOn(rt, "connected") {
		add("The thermostat is offline. Readings may be old and changes won't reach it until it reconnects.")
	}
	if e := t.running(); e != nil {
		add("A %s is overriding the schedule until %s %s.", str(e, "type"), str(e, "endDate"), str(e, "endTime"))
	}
	if str(t.settings, "hvacMode") == "off" {
		add("The HVAC mode is off, so nothing will heat or cool.")
	}
	if t.heats() && !flagOn(t.settings, "disablePreHeating") {
		add("Preheating is on: heat can start before a warmer period begins. Turn off with `settings set preheat=off`.")
	}
	if t.cools() && !flagOn(t.settings, "disablePreCooling") {
		add("Precooling is on: cooling can start before a cooler period begins. Turn off with `settings set precool=off`.")
	}
	if flagOn(t.settings, "autoAway") {
		add("Smart Home/Away is on: detected occupancy can override the schedule. Turn off with `settings set smart-home-away=off`.")
	}
	return out
}

func statusCommand() *command {
	return &command{name: "status", target: true, summary: "Show temperature, mode, setpoints, holds and what's running",
		help: `
target is what the thermostat is aiming for now. running lists active equipment, such as
auxHeat1 (furnace or other non-heat-pump heat), compCool1 (AC) and fan. override is the
hold, vacation or automatic event replacing the schedule, or null.`,
		setup: func(fs *flag.FlagSet) runFunc {
			return func(a *app, _ []string) (any, error) {
				return a.each(false, []string{"Runtime", "Program", "Events", "EquipmentStatus", "Alerts"}, func(t *thermostat) (obj, error) {
					rt := sub(t.obj, "runtime")
					running := []string{}
					if s := str(t.obj, "equipmentStatus"); s != "" {
						running = strings.Split(s, ",")
					}
					out := obj{"time": str(t.obj, "thermostatTime"), "connected": flagOn(rt, "connected"), "unit": t.unit(),
						"temperature": t.temp(num(rt, "actualTemperature")), "humidity": num(rt, "actualHumidity"),
						"mode":    str(t.settings, "hvacMode"),
						"target":  obj{"heat": t.temp(num(rt, "desiredHeat")), "cool": t.temp(num(rt, "desiredCool")), "fan": str(rt, "desiredFanMode")},
						"running": running, "scheduled_comfort": t.climateName(str(sub(t.obj, "program"), "currentClimateRef")),
						"override": nil, "alerts": len(list(t.obj, "alerts")), "notes": t.notes()}
					if e := t.running(); e != nil {
						out["override"] = t.eventView(e)
					}
					if hasAirQuality(rt) {
						out["air_quality"] = obj{"score": num(rt, "actualAQScore"), "co2_ppm": num(rt, "actualCO2"), "voc_ppb": num(rt, "actualVOC")}
					}
					return out, nil
				})
			}
		}}
}

func hasAirQuality(rt obj) bool {
	_, ok := rt["actualAQScore"].(float64)
	return ok && num(rt, "actualAQScore") > unknownReading
}

func (t *thermostat) modes() []string {
	out := []string{"off"}
	if t.heats() {
		out = append(out, "heat")
	}
	if t.cools() {
		out = append(out, "cool")
	}
	if t.heats() && t.cools() && flagOn(t.settings, "autoHeatCoolFeatureEnabled") {
		out = append(out, "auto")
	}
	if flagOn(t.settings, "hasHeatPump") && num(t.settings, "heatStages") > 0 {
		out = append(out, "auxHeatOnly")
	}
	return out
}

func capabilitiesCommand() *command {
	return &command{name: "capabilities", target: true, summary: "Detect what this thermostat has and which settings it exposes",
		help: `
hardware is detected from what the thermostat reports. no_control lists hardware it has
that thermobee can't control. settings lists the names ` + "`settings set`" + ` accepts here.`,
		setup: func(fs *flag.FlagSet) runFunc {
			return func(a *app, _ []string) (any, error) {
				return a.each(false, []string{"Runtime", "Sensors", "Energy", "Version"}, func(t *thermostat) (obj, error) {
					s, rt := t.settings, sub(t.obj, "runtime")
					remote, occupancy := 0, false
					for _, r := range list(t.obj, "remoteSensors") {
						if str(r, "type") != "thermostat" {
							remote++
						}
						for _, c := range list(r, "capability") {
							occupancy = occupancy || str(c, "type") == "occupancy"
						}
					}
					hw := obj{"heat_stages": num(s, "heatStages"), "cool_stages": num(s, "coolStages"),
						"heat_pump": flagOn(s, "hasHeatPump"), "forced_air": flagOn(s, "hasForcedAir"), "boiler": flagOn(s, "hasBoiler"),
						"humidifier": flagOn(s, "hasHumidifier"), "dehumidifier": flagOn(s, "hasDehumidifier"),
						"ventilator":     flagOn(s, "hasHrv") || flagOn(s, "hasErv") || (str(s, "ventilatorType") != "" && str(s, "ventilatorType") != "none"),
						"remote_sensors": remote, "occupancy_sensing": occupancy, "air_quality": hasAirQuality(rt)}
					none := []string{}
					for _, k := range []string{"humidifier", "dehumidifier", "ventilator"} {
						if hw[k] == true {
							none = append(none, k)
						}
					}
					names := []string{}
					for _, st := range settings {
						if st.present(t) {
							names = append(names, st.name)
						}
					}
					return obj{"model": str(t.obj, "modelNumber"), "firmware": str(sub(t.obj, "version"), "thermostatFirmwareVersion"),
						"connected": flagOn(rt, "connected"), "unit": t.unit(), "hardware": hw, "modes": t.modes(),
						"heat_range": []any{t.temp(num(s, "heatRangeLow")), t.temp(num(s, "heatRangeHigh"))},
						"cool_range": []any{t.temp(num(s, "coolRangeLow")), t.temp(num(s, "coolRangeHigh"))},
						"settings":   names, "no_control": none}, nil
				})
			}
		}}
}

func modeCommand() *command {
	return &command{name: "mode", args: "MODE", target: true, write: true, summary: "Set the HVAC mode: off, heat, cool or auto",
		help: `
Applies until changed again. ` + "`capabilities`" + ` lists the modes this thermostat supports.
With the mode off, there is no heat even if the house gets very cold.

Auto needs a minimum gap between heat and cool setpoints (the auto-gap setting). If a
comfort setting's gap is smaller, ecobee permanently moves its setpoints apart. The
result lists those under notes, and the originals are backed up first.

Example:
  thermobee mode heat`,
		setup: func(fs *flag.FlagSet) runFunc {
			return func(a *app, args []string) (any, error) {
				if len(args) != 1 {
					return nil, usage("Expected one MODE: off, heat, cool or auto.")
				}
				return a.each(true, []string{"Program"}, func(t *thermostat) (obj, error) {
					ok := false
					for _, m := range t.modes() {
						ok = ok || m == args[0]
					}
					if !ok {
						return nil, fail(exitUnsupported, "unsupported", fmt.Sprintf("%s can't use mode %q.", t.name, args[0]),
							"Available: "+strings.Join(t.modes(), ", ")+".")
					}
					var ch []change
					if cur := str(t.settings, "hvacMode"); cur != args[0] {
						ch = []change{{"mode", cur, args[0]}}
					}
					notes := []string{}
					for _, c := range t.climates() {
						if args[0] == "auto" && len(ch) > 0 && num(c, "coolTemp")-num(c, "heatTemp") < num(t.settings, "heatCoolMinDelta") {
							notes = append(notes, fmt.Sprintf("ecobee will move %s's heat (%v) and cool (%v) setpoints at least %s apart.",
								str(c, "name"), t.temp(num(c, "heatTemp")), t.temp(num(c, "coolTemp")), t.delta(num(t.settings, "heatCoolMinDelta"))))
						}
					}
					var saved string
					if len(notes) > 0 && !a.dryRun {
						var err error
						if saved, err = a.saveBackup(t); err != nil {
							return nil, err
						}
					}
					out, err := a.apply(t, ch, obj{"thermostat": obj{"settings": obj{"hvacMode": args[0]}}}, nil,
						func(g *thermostat) bool { return str(g.settings, "hvacMode") == args[0] })
					if err == nil && len(notes) > 0 {
						out["notes"] = notes
						if saved != "" {
							out["backup"] = saved
						}
					}
					return out, err
				})
			}
		}}
}

// parseWhen accepts "2026-12-24 08:00", "2026-12-24T08:00" or "08:00" (the next one).
func parseWhen(s string, now time.Time) (time.Time, error) {
	for _, f := range []string{"2006-01-02 15:04", "2006-01-02T15:04"} {
		if v, err := time.Parse(f, s); err == nil {
			return v, nil
		}
	}
	if v, err := time.Parse("15:04", s); err == nil {
		v = time.Date(now.Year(), now.Month(), now.Day(), v.Hour(), v.Minute(), 0, 0, time.UTC)
		if !v.After(now) {
			v = v.AddDate(0, 0, 1)
		}
		return v, nil
	}
	return time.Time{}, usage("Can't read time %q; use \"2026-12-24 08:00\".", s)
}

func holdCommand() *command {
	return &command{name: "hold", summary: "Temporarily override the schedule", subs: []*command{
		{name: "set", target: true, write: true, summary: "Hold a temperature, comfort setting or fan mode",
			help: `
Give --comfort, or --heat and/or --cool, optionally with --fan. --fan alone keeps the
current setpoints. A new hold replaces an existing one.

--until is one of:
  next                 the next change in the schedule (default)
  indefinite           until someone clears it
  3h                   a whole number of hours
  08:00                the next time it's 08:00
  "2026-12-24 08:00"   a specific time

Examples:
  thermobee hold set --heat 22 --until 3h
  thermobee hold set --comfort Away --until "2026-12-24 08:00"
  thermobee hold set --fan on --until 1h`,
			setup: func(fs *flag.FlagSet) runFunc {
				var f comfortFlags
				f.declare(fs)
				comfort := fs.String("comfort", "", "comfort setting `NAME` to hold")
				until := fs.String("until", "next", "`WHEN` the hold ends")
				return func(a *app, _ []string) (any, error) {
					if (*comfort != "") == (f != comfortFlags{}) {
						return nil, usage("Pass either --comfort, or some of --heat, --cool and --fan.")
					}
					return a.each(true, []string{"Program", "Events", "Runtime"}, func(t *thermostat) (obj, error) {
						now, err := t.localTime()
						if err != nil {
							return nil, err
						}
						p := obj{}
						switch {
						case *until == "next":
							p["holdType"] = "nextTransition"
						case *until == "indefinite":
							p["holdType"] = "indefinite"
						case strings.HasSuffix(*until, "h"):
							n, err := strconv.Atoi(strings.TrimSuffix(*until, "h"))
							if err != nil || n < 1 {
								return nil, usage("--until %s: hours must be a whole number, like 3h.", *until)
							}
							p["holdType"], p["holdHours"] = "holdHours", n
						default:
							end, err := parseWhen(*until, now)
							if err != nil {
								return nil, err
							}
							if !end.After(now) {
								return nil, usage("--until %s is in the past; the thermostat's time is %s.", *until, now.Format("2006-01-02 15:04"))
							}
							p["holdType"], p["endDate"], p["endTime"] = "dateTime", end.Format("2006-01-02"), end.Format("15:04:05")
						}
						rt := sub(t.obj, "runtime")
						want := obj{"heatTemp": rt["desiredHeat"], "coolTemp": rt["desiredCool"], "heatFan": str(rt, "desiredFanMode"), "coolFan": str(rt, "desiredFanMode")}
						to := obj{"until": *until}
						ref := ""
						if *comfort != "" {
							c, err := t.climate(*comfort)
							if err != nil {
								return nil, err
							}
							ref = str(c, "climateRef")
							p["holdClimateRef"], to["comfort"] = ref, str(c, "name")
							want = clone(c)
						} else {
							if err := f.edit(t, want); err != nil {
								return nil, err
							}
							want = clone(want)
							p["heatHoldTemp"], p["coolHoldTemp"], p["fan"] = want["heatTemp"], want["coolTemp"], want["heatFan"]
							p["isTemperatureAbsolute"], p["isTemperatureRelative"] = true, false
						}
						to["heat"], to["cool"], to["fan"] = t.temp(num(want, "heatTemp")), t.temp(num(want, "coolTemp")), str(want, "heatFan")
						var from any
						if e := t.running(); e != nil {
							from = t.eventView(e)
						}
						out, err := a.apply(t, []change{{"hold", from, to}}, function("setHold", p), []string{"Events", "Program"}, func(g *thermostat) bool {
							e := g.running()
							return str(e, "type") == "hold" && num(e, "heatHoldTemp") == num(want, "heatTemp") && num(e, "coolHoldTemp") == num(want, "coolTemp") &&
								str(e, "holdClimateRef") == ref && (ref != "" || str(e, "fan") == str(want, "heatFan"))
						})
						return out, err
					})
				}
			}},
		{name: "clear", target: true, write: true, summary: "End all holds and go back to the schedule",
			help: "Doesn't end vacations; use `thermobee vacation delete`.",
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, _ []string) (any, error) {
					return a.each(true, []string{"Events", "Program"}, func(t *thermostat) (obj, error) {
						var ch []change
						for _, e := range list(t.obj, "events") {
							if flagOn(e, "running") && str(e, "type") != "vacation" {
								ch = append(ch, change{"hold", t.eventView(e), nil})
							}
						}
						return a.apply(t, ch, function("resumeProgram", obj{"resumeAll": true}), []string{"Events"}, func(g *thermostat) bool {
							e := g.running()
							return e == nil || str(e, "type") == "vacation"
						})
					})
				}
			}},
	}}
}

func (t *thermostat) vacations() []obj {
	out := []obj{}
	for _, e := range list(t.obj, "events") {
		if str(e, "type") == "vacation" {
			out = append(out, e)
		}
	}
	return out
}

func vacationCommand() *command {
	return &command{name: "vacation", summary: "Schedule setpoints for time away", subs: []*command{
		{name: "list", target: true, summary: "Show current and upcoming vacations",
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, _ []string) (any, error) {
					return a.each(false, []string{"Events", "Program"}, func(t *thermostat) (obj, error) {
						out := []obj{}
						for _, e := range t.vacations() {
							out = append(out, t.eventView(e))
						}
						return obj{"vacations": out, "unit": t.unit()}, nil
					})
				}
			}},
		{name: "create", args: "NAME", target: true, write: true, summary: "Schedule a vacation",
			help: `
The name must be unique. The vacation starts and ends by itself.

Example:
  thermobee vacation create Hawaii --from "2027-02-01 09:00" --to "2027-02-10 18:00" --heat 15 --cool 29`,
			setup: func(fs *flag.FlagSet) runFunc {
				var f comfortFlags
				f.declare(fs)
				from := fs.String("from", "", "start `TIME` (required)")
				to := fs.String("to", "", "end `TIME` (required)")
				return func(a *app, args []string) (any, error) {
					name, err := oneName(args)
					if err != nil {
						return nil, err
					}
					if *from == "" || *to == "" || f.heat == "" || f.cool == "" {
						return nil, usage("--from, --to, --heat and --cool are all required.")
					}
					return a.each(true, []string{"Events", "Program"}, func(t *thermostat) (obj, error) {
						now, err := t.localTime()
						if err != nil {
							return nil, err
						}
						start, err := parseWhen(*from, now)
						if err != nil {
							return nil, err
						}
						end, err := parseWhen(*to, now)
						if err != nil {
							return nil, err
						}
						if !end.After(start) || !end.After(now) {
							return nil, usage("The vacation must end after it starts, and in the future.")
						}
						for _, e := range t.vacations() {
							if str(e, "name") == name {
								return nil, usage("%s already has a vacation named %s.", t.name, name)
							}
						}
						v := obj{"heatFan": "auto", "coolFan": "auto"}
						if err := f.edit(t, v); err != nil {
							return nil, err
						}
						p := obj{"name": name, "heatHoldTemp": v["heatTemp"], "coolHoldTemp": v["coolTemp"], "fan": v["heatFan"], "fanMinOnTime": "0",
							"startDate": start.Format("2006-01-02"), "startTime": start.Format("15:04:05"),
							"endDate": end.Format("2006-01-02"), "endTime": end.Format("15:04:05")}
						v = clone(v)
						view := obj{"name": name, "start": start.Format(stamp), "end": end.Format(stamp),
							"heat": t.temp(num(v, "heatTemp")), "cool": t.temp(num(v, "coolTemp")), "fan": v["heatFan"]}
						return a.apply(t, []change{{"vacation", nil, view}}, function("createVacation", p), []string{"Events"}, func(g *thermostat) bool {
							for _, e := range g.vacations() {
								if str(e, "name") == name && num(e, "heatHoldTemp") == num(v, "heatTemp") && num(e, "coolHoldTemp") == num(v, "coolTemp") &&
									str(e, "startDate")+" "+str(e, "startTime") == view["start"] && str(e, "endDate")+" "+str(e, "endTime") == view["end"] {
									return true
								}
							}
							return false
						})
					})
				}
			}},
		{name: "delete", args: "NAME", target: true, write: true, summary: "Cancel or end a vacation",
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, args []string) (any, error) {
					name, err := oneName(args)
					if err != nil {
						return nil, err
					}
					return a.each(true, []string{"Events", "Program"}, func(t *thermostat) (obj, error) {
						find := func(t *thermostat) obj {
							for _, e := range t.vacations() {
								if str(e, "name") == name {
									return e
								}
							}
							return nil
						}
						e := find(t)
						if e == nil {
							return nil, usage("%s has no vacation named %q.", t.name, name)
						}
						return a.apply(t, []change{{"vacation", t.eventView(e), nil}}, function("deleteVacation", obj{"name": name}), []string{"Events"},
							func(g *thermostat) bool { return find(g) == nil })
					})
				}
			}},
	}}
}

func sensorsCommand() *command {
	return &command{name: "sensors", target: true, summary: "Show readings from the thermostat and any room sensors",
		setup: func(fs *flag.FlagSet) runFunc {
			return func(a *app, _ []string) (any, error) {
				return a.each(false, []string{"Sensors"}, func(t *thermostat) (obj, error) {
					out := []obj{}
					for _, r := range list(t.obj, "remoteSensors") {
						s := obj{"name": str(r, "name"), "type": str(r, "type"), "in_use": flagOn(r, "inUse")}
						for _, c := range list(r, "capability") {
							var v any = str(c, "value")
							if n, err := strconv.Atoi(str(c, "value")); err == nil {
								v = n
								if str(c, "type") == "temperature" {
									v = t.temp(n)
								}
							} else if str(c, "type") == "occupancy" {
								v = str(c, "value") == "true"
							}
							s[str(c, "type")] = v
						}
						out = append(out, s)
					}
					return obj{"sensors": out, "unit": t.unit()}, nil
				})
			}
		}}
}

func weatherCommand() *command {
	return &command{name: "weather", target: true, summary: "Show ecobee's forecast for the thermostat's location",
		help: "The first entry is the current weather.",
		setup: func(fs *flag.FlagSet) runFunc {
			return func(a *app, _ []string) (any, error) {
				return a.each(false, []string{"Weather"}, func(t *thermostat) (obj, error) {
					out := []obj{}
					for _, f := range list(sub(t.obj, "weather"), "forecasts") {
						out = append(out, obj{"time": str(f, "dateTime"), "condition": str(f, "condition"), "temperature": t.temp(num(f, "temperature")),
							"high": t.temp(num(f, "tempHigh")), "low": t.temp(num(f, "tempLow")), "humidity": num(f, "relativeHumidity"), "precipitation_chance": num(f, "pop")})
					}
					return obj{"forecast": out, "unit": t.unit()}, nil
				})
			}
		}}
}

func alertsCommand() *command {
	return &command{name: "alerts", summary: "Read and dismiss alerts", subs: []*command{
		{name: "list", target: true, summary: "Show active alerts",
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, _ []string) (any, error) {
					return a.each(false, []string{"Alerts"}, func(t *thermostat) (obj, error) {
						out := []obj{}
						for _, al := range list(t.obj, "alerts") {
							out = append(out, obj{"ref": str(al, "acknowledgeRef"), "time": str(al, "date") + " " + str(al, "time"),
								"severity": str(al, "severity"), "type": str(al, "notificationType"), "text": str(al, "text")})
						}
						return obj{"alerts": out}, nil
					})
				}
			}},
		{name: "dismiss", args: "REF", target: true, write: true, summary: "Acknowledge an alert by its ref",
			help: "It can take a minute or two to disappear, so the result isn't verified.",
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, args []string) (any, error) {
					if len(args) != 1 {
						return nil, usage("Expected one alert REF from `thermobee alerts list`.")
					}
					return a.each(true, []string{"Alerts"}, func(t *thermostat) (obj, error) {
						var al obj
						for _, x := range list(t.obj, "alerts") {
							if str(x, "acknowledgeRef") == args[0] {
								al = x
							}
						}
						if al == nil {
							return nil, usage("%s has no alert with ref %q.", t.name, args[0])
						}
						return a.apply(t, []change{{"alert", str(al, "text"), nil}},
							function("acknowledge", obj{"thermostatIdentifier": t.id, "ackRef": args[0], "ackType": "accept"}), nil, nil)
					})
				}
			}},
	}}
}

func messageCommand() *command {
	return &command{name: "message", args: "TEXT", target: true, write: true, summary: "Show a message on the thermostat's screen",
		help: `
Up to 500 characters. It can take a minute or two to appear, on the screen and in
` + "`alerts list`" + `, so the result isn't verified. It stays until someone dismisses it.`,
		setup: func(fs *flag.FlagSet) runFunc {
			return func(a *app, args []string) (any, error) {
				if len(args) != 1 || args[0] == "" || len([]rune(args[0])) > 500 {
					return nil, usage("Expected one quoted TEXT of up to 500 characters.")
				}
				return a.each(true, nil, func(t *thermostat) (obj, error) {
					return a.apply(t, []change{{"message", nil, args[0]}}, function("sendMessage", obj{"text": args[0]}), nil, nil)
				})
			}
		}}
}

func renameCommand() *command {
	return &command{name: "rename", args: "NAME", target: true, write: true, summary: "Rename a thermostat",
		setup: func(fs *flag.FlagSet) runFunc {
			return func(a *app, args []string) (any, error) {
				name, err := oneName(args)
				if err != nil {
					return nil, err
				}
				if name == "" || len([]rune(name)) > 20 {
					return nil, usage("Names must be 1 to 20 characters.")
				}
				return a.each(true, nil, func(t *thermostat) (obj, error) {
					var ch []change
					if t.name != name {
						ch = []change{{"name", t.name, name}}
					}
					return a.apply(t, ch, obj{"thermostat": obj{"name": name}}, nil, func(g *thermostat) bool { return g.name == name })
				})
			}
		}}
}

func remindersCommand() *command {
	view := func(e obj) obj {
		return obj{"type": str(e, "type"), "enabled": flagOn(e, "enabled"), "last_changed": str(e, "filterLastChanged"),
			"every": num(e, "filterLife"), "every_unit": str(e, "filterLifeUnits"), "due": str(e, "remindMeDate")}
	}
	return &command{name: "reminders", summary: "Manage filter and maintenance reminders", subs: []*command{
		{name: "list", target: true, summary: "Show maintenance reminders and when they're due",
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, _ []string) (any, error) {
					return a.each(false, []string{"NotificationSettings"}, func(t *thermostat) (obj, error) {
						out := []obj{}
						for _, e := range list(sub(t.obj, "notificationSettings"), "equipment") {
							out = append(out, view(e))
						}
						return obj{"reminders": out}, nil
					})
				}
			}},
		{name: "set", args: "TYPE", target: true, write: true, summary: "Record a filter change, or adjust a reminder",
			help: `
TYPE is one of the types from ` + "`reminders list`" + `, such as furnaceFilter.

Example, after replacing the furnace filter:
  thermobee reminders set furnaceFilter --last-changed 2026-12-23`,
			setup: func(fs *flag.FlagSet) runFunc {
				last := fs.String("last-changed", "", "`DATE` it was last done, as YYYY-MM-DD")
				months := fs.Int("months", 0, "remind every `N` months")
				enabled := fs.String("enabled", "", "`on|off`")
				return func(a *app, args []string) (any, error) {
					if len(args) != 1 {
						return nil, usage("Expected one reminder TYPE.")
					}
					if *last == "" && *months == 0 && *enabled == "" {
						return nil, usage("Nothing to change; pass --last-changed, --months or --enabled.")
					}
					if *last != "" {
						if _, err := time.Parse("2006-01-02", *last); err != nil {
							return nil, usage("--last-changed must look like 2026-12-23.")
						}
					}
					if *months < 0 || *months > 24 {
						return nil, usage("--months must be 1 to 24.")
					}
					return a.each(true, []string{"NotificationSettings"}, func(t *thermostat) (obj, error) {
						ns := clone(sub(t.obj, "notificationSettings"))
						find := func(ns obj) obj {
							for _, e := range list(ns, "equipment") {
								if strings.EqualFold(str(e, "type"), args[0]) {
									return e
								}
							}
							return nil
						}
						e := find(ns)
						if e == nil {
							return nil, fail(exitUnsupported, "unsupported", t.name+" has no reminder type "+args[0]+".", "Run `thermobee reminders list`.")
						}
						if *last != "" {
							e["filterLastChanged"] = *last
						}
						if *months > 0 {
							e["filterLife"], e["filterLifeUnits"] = float64(*months), "month"
						}
						if *enabled != "" {
							on, err := parseOnOff(*enabled)
							if err != nil {
								return nil, err
							}
							e["enabled"] = on
						}
						if *enabled != "" && flagOn(e, "enabled") && *last == "" && str(e, "remindMeDate") < str(t.obj, "thermostatTime")[:10] {
							return nil, usage("The %s reminder is already overdue, so turning it on would alert and email the user right away; add --last-changed.", str(e, "type"))
						}
						if when, err := time.Parse("2006-01-02", str(e, "filterLastChanged")); err == nil && str(e, "filterLifeUnits") == "month" && (*last != "" || *months > 0) {
							e["remindMeDate"] = when.AddDate(0, num(e, "filterLife"), 0).Format("2006-01-02")
						}
						var ch []change
						if was, now := view(find(sub(t.obj, "notificationSettings"))), view(e); !same(was, now) {
							ch = []change{{"reminder." + str(e, "type"), was, now}}
						}
						// Send only this entry: posting the whole section also resets unrelated alert flags.
						return a.apply(t, ch, obj{"thermostat": obj{"notificationSettings": obj{"equipment": []any{e}}}}, []string{"NotificationSettings"},
							func(g *thermostat) bool {
								got, want := view(find(sub(g.obj, "notificationSettings"))), view(e)
								delete(got, "due") // the thermostat may recompute it
								delete(want, "due")
								return same(got, want)
							})
					})
				}
			}},
	}}
}

func rawCommand() *command {
	return &command{name: "raw", args: "SECTION ...", target: true, summary: "Show the API's own JSON for sections other commands don't cover",
		help: `
Read-only. Values are unprocessed: temperatures are tenths of a degree Fahrenheit.
Sections: Alerts Audio Capabilities Device Electricity Energy EquipmentStatus Events
ExtendedRuntime HouseDetails Location Management NotificationSettings OemCfg Privacy
Program Runtime SecuritySettings Sensors Settings Technician Utility Version Weather

Location, Management, NotificationSettings, SecuritySettings and Technician can contain
addresses, contact details or access codes. Don't read them unless the user asks.

Example:
  thermobee raw Runtime Energy`,
		setup: func(fs *flag.FlagSet) runFunc {
			return func(a *app, args []string) (any, error) {
				if len(args) == 0 {
					return nil, usage("Expected at least one SECTION.")
				}
				for _, s := range args {
					if strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" || s == "" {
						return nil, usage("%q is not a section name.", s)
					}
				}
				return a.each(false, args, func(t *thermostat) (obj, error) {
					out := obj{}
					settingsAsked := false
					for _, s := range args {
						settingsAsked = settingsAsked || s == "Settings"
					}
					for k, v := range t.obj {
						if k != "settings" || settingsAsked {
							out[k] = v
						}
					}
					return out, nil
				})
			}
		}}
}

func mean(sum float64, n int) any {
	if n == 0 {
		return nil
	}
	return round1(sum / float64(n))
}

func minutes(seconds float64) float64 { return math.Round(seconds / 60) }
