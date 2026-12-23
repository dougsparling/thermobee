package main

import (
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The program holds both the weekly schedule and the comfort settings, which
// the API calls climates. The server only accepts it whole, so every edit here
// copies the current program, changes the copy and sends all of it back.

func scheduleOf(p obj) [][]string {
	var out [][]string
	rows, _ := p["schedule"].([]any)
	for _, r := range rows {
		cells, _ := r.([]any)
		day := make([]string, len(cells))
		for i, c := range cells {
			day[i], _ = c.(string)
		}
		out = append(out, day)
	}
	return out
}

func setSchedule(p obj, s [][]string) {
	rows := make([]any, len(s))
	for i, day := range s {
		cells := make([]any, len(day))
		for j, c := range day {
			cells[j] = c
		}
		rows[i] = cells
	}
	p["schedule"] = rows
}

func (t *thermostat) comfortView(c obj) obj {
	return obj{"name": str(c, "name"), "ref": str(c, "climateRef"),
		"heat": t.temp(num(c, "heatTemp")), "cool": t.temp(num(c, "coolTemp")),
		"heat_fan": str(c, "heatFan"), "cool_fan": str(c, "coolFan")}
}

func climateBy(p obj, key, value string) obj {
	for _, c := range list(p, "climates") {
		if str(c, key) == value {
			return c
		}
	}
	return nil
}

func (t *thermostat) diffProgram(next obj) []change {
	var out []change
	cur := sub(t.obj, "program")
	name := func(p obj) func(string) string {
		return func(ref string) string {
			if c := climateBy(p, "climateRef", ref); c != nil {
				return str(c, "name")
			}
			return ref
		}
	}
	before, after := scheduleOf(cur), scheduleOf(next)
	for i := range after {
		if i < len(before) && !same(before[i], after[i]) {
			out = append(out, change{"schedule." + days[i], formatSlots(before[i], name(cur)), formatSlots(after[i], name(next))})
		}
	}
	for _, c := range list(next, "climates") {
		old := climateBy(cur, "climateRef", str(c, "climateRef"))
		if old == nil || str(c, "climateRef") == "" {
			out = append(out, change{"comfort." + str(c, "name"), nil, t.comfortView(c)})
		} else if a, b := t.comfortView(old), t.comfortView(c); !same(a, b) {
			out = append(out, change{"comfort." + str(old, "name"), a, b})
		}
	}
	for _, c := range list(cur, "climates") {
		if climateBy(next, "climateRef", str(c, "climateRef")) == nil {
			out = append(out, change{"comfort." + str(c, "name"), t.comfortView(c), nil})
		}
	}
	return out
}

// programMatches compares what this CLI edits, matching new comfort settings
// by name because the server assigns their refs.
func programMatches(got, want obj) bool {
	if !same(scheduleOf(got), scheduleOf(want)) || len(list(got, "climates")) != len(list(want, "climates")) {
		return false
	}
	for _, w := range list(want, "climates") {
		g := climateBy(got, "name", str(w, "name"))
		if g == nil {
			return false
		}
		for _, k := range []string{"heatTemp", "coolTemp", "heatFan", "coolFan"} {
			if !same(g[k], w[k]) {
				return false
			}
		}
	}
	return true
}

func (a *app) writeProgram(t *thermostat, next obj) (obj, error) {
	delete(next, "currentClimateRef") // read-only
	next = clone(next)                // normalize numbers to what reads return
	changes := t.diffProgram(next)
	var saved string
	if !a.dryRun && len(changes) > 0 {
		var err error
		if saved, err = a.saveBackup(t); err != nil {
			return nil, err
		}
	}
	out, err := a.apply(t, changes, obj{"thermostat": obj{"program": next}}, []string{"Program"},
		func(got *thermostat) bool { return programMatches(sub(got.obj, "program"), next) })
	if err == nil && saved != "" {
		out["backup"] = saved
	}
	return out, err
}

type backupFile struct {
	Thermostat string `json:"thermostat"`
	Name       string `json:"name"`
	Taken      string `json:"taken"`
	Program    obj    `json:"program"`
}

func (a *app) backupDir(id string) string {
	return filepath.Join(a.dir, "backups", filepath.Base(id))
}

func (a *app) saveBackup(t *thermostat) (string, error) {
	now := a.now()
	id := now.Format("20060102-150405.000")
	return id, writePrivate(filepath.Join(a.backupDir(t.id), id+".json"),
		backupFile{t.id, t.name, now.Format("2006-01-02T15:04:05Z07:00"), sub(t.obj, "program")})
}

func (a *app) backups(id string) ([]string, error) {
	entries, err := os.ReadDir(a.backupDir(id))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	out := []string{}
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			out = append(out, n)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out, nil
}

func (a *app) restore(t *thermostat, id string) (obj, error) {
	ids, err := a.backups(t.id)
	if err != nil {
		return nil, err
	}
	found := false
	for i, b := range ids {
		if b == id || (id == "latest" && i == 0) {
			id, found = b, true
			break
		}
	}
	if !found {
		return nil, fail(exitUsage, "backup_not_found", "No backup "+id+" for "+t.name+".", "Run `thermobee backup list`.")
	}
	raw, err := os.ReadFile(filepath.Join(a.backupDir(t.id), id+".json"))
	if err != nil {
		return nil, err
	}
	var b backupFile
	if err := json.Unmarshal(raw, &b); err != nil || len(scheduleOf(b.Program)) != 7 {
		return nil, fail(exitFailure, "bad_backup", "Backup "+id+" is unreadable.", "")
	}
	next := b.Program

	// A comfort setting deleted since the backup needs a new server-assigned
	// ref before the schedule can use it.
	cur := sub(t.obj, "program")
	var missing []obj
	for _, c := range list(next, "climates") {
		if climateBy(cur, "climateRef", str(c, "climateRef")) == nil {
			missing = append(missing, c)
		}
	}
	if len(missing) == 0 || a.dryRun {
		return a.writeProgram(t, next)
	}
	step := clone(cur)
	delete(step, "currentClimateRef")
	climates, _ := step["climates"].([]any)
	for _, c := range missing {
		n := clone(c)
		delete(n, "climateRef")
		if climateBy(cur, "name", str(c, "name")) == nil {
			climates = append(climates, n)
		}
	}
	step["climates"] = climates
	if _, err := a.saveBackup(t); err != nil {
		return nil, err
	}
	if err := a.api.update(t.id, obj{"thermostat": obj{"program": step}}); err != nil {
		return nil, err
	}
	got, err := a.api.thermostats([]string{t.id}, "Settings", "Program")
	if err != nil {
		return nil, err
	}
	if len(got) != 1 {
		return nil, fail(exitFailure, "api_error", "ecobee stopped returning this thermostat.", "")
	}
	fresh := newThermostat(got[0])
	schedule := scheduleOf(next)
	for _, c := range missing {
		created := climateBy(sub(fresh.obj, "program"), "name", str(c, "name"))
		if created == nil {
			return nil, fail(exitFailure, "restore_failed", "ecobee did not recreate comfort setting "+str(c, "name")+".", "")
		}
		old := str(c, "climateRef")
		c["climateRef"] = str(created, "climateRef")
		for _, day := range schedule {
			for i := range day {
				if day[i] == old {
					day[i] = str(c, "climateRef")
				}
			}
		}
	}
	setSchedule(next, schedule)
	return a.writeProgram(fresh, next)
}

func scheduleCommand() *command {
	return &command{name: "schedule", summary: "Read and edit the weekly schedule", subs: []*command{
		{name: "get", target: true, summary: "Show the weekly schedule",
			help: `
Each day reads "HH:MM Comfort, HH:MM Comfort". A comfort setting stays active until
the next entry. Times are the thermostat's local time. The output can be passed
straight back to ` + "`schedule set`" + `.

notes lists settings that can make the thermostat depart from the schedule.`,
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, _ []string) (any, error) {
					return a.each(false, []string{"Program", "Events", "Runtime"}, func(t *thermostat) (obj, error) {
						s := scheduleOf(sub(t.obj, "program"))
						if len(s) != 7 {
							return nil, fail(exitUnsupported, "unsupported", t.name+" has no weekly schedule.", "")
						}
						day := func(i int) string { return formatSlots(s[i], t.climateName) }
						week := struct { // a struct keeps the days in order
							Mon string `json:"mon"`
							Tue string `json:"tue"`
							Wed string `json:"wed"`
							Thu string `json:"thu"`
							Fri string `json:"fri"`
							Sat string `json:"sat"`
							Sun string `json:"sun"`
						}{day(0), day(1), day(2), day(3), day(4), day(5), day(6)}
						comfort := []obj{}
						for _, c := range t.climates() {
							comfort = append(comfort, t.comfortView(c))
						}
						return obj{"schedule": week, "comfort": comfort, "unit": t.unit(), "notes": t.notes()}, nil
					})
				}
			}},
		{name: "set", args: `DAYS="HH:MM Comfort, ..." ...`, target: true, write: true, summary: "Replace the schedule for some or all days",
			help: `
DAYS is all, a day (mon), a range (mon-fri) or a list (sat,sun). Days you don't name
keep their schedule. Times must be on the hour or half hour, in the thermostat's local
time. Before a day's first entry, the previous day's last comfort setting carries on.

The schedule can't turn heating or cooling off. For "off", point those hours at a
comfort setting with a very low heat (or very high cool) setpoint.

The old program is backed up first; undo with ` + "`thermobee backup restore latest`" + `.

Examples:
  thermobee schedule set all="01:00 Sleep, 10:00 Home" --dry-run
  thermobee schedule set mon-fri="06:30 Home, 08:30 Away, 17:00 Home, 22:30 Sleep" sat,sun="08:00 Home, 23:00 Sleep"`,
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, args []string) (any, error) {
					if len(args) == 0 {
						return nil, usage(`Expected at least one DAYS="..." argument.`)
					}
					return a.each(true, []string{"Program"}, func(t *thermostat) (obj, error) {
						next := clone(sub(t.obj, "program"))
						week := scheduleOf(next)
						if len(week) != 7 {
							return nil, fail(exitUnsupported, "unsupported", t.name+" has no weekly schedule.", "")
						}
						set := map[int]bool{}
						for _, arg := range args {
							d, spec, ok := strings.Cut(arg, "=")
							if !ok {
								return nil, usage("Can't read %q; expected DAYS=\"HH:MM Comfort, ...\".", arg)
							}
							which, err := parseDays(d)
							if err != nil {
								return nil, err
							}
							for _, i := range which {
								if set[i] {
									return nil, usage("%s is set more than once.", days[i])
								}
								set[i] = true
								if week[i], err = parseSlots(spec, t.climateRef); err != nil {
									return nil, err
								}
							}
						}
						for i := range week {
							for j := 0; j < 48 && week[i][j] == ""; j++ {
								week[i][j] = week[(i+6)%7][47]
							}
						}
						setSchedule(next, week)
						return a.writeProgram(t, next)
					})
				}
			}},
	}}
}

type comfortFlags struct{ heat, cool, fan string }

func (f *comfortFlags) declare(fs *flag.FlagSet) {
	fs.StringVar(&f.heat, "heat", "", "heat setpoint `TEMP`, e.g. 21, 21C or 70F")
	fs.StringVar(&f.cool, "cool", "", "cool setpoint `TEMP`")
	fs.StringVar(&f.fan, "fan", "", "fan `MODE`: auto or on")
}

func (f *comfortFlags) edit(t *thermostat, c obj) error {
	heat, cool := num(c, "heatTemp"), num(c, "coolTemp")
	var err error
	if f.heat != "" {
		if heat, err = t.parse(f.heat); err != nil {
			return err
		}
	}
	if f.cool != "" {
		if cool, err = t.parse(f.cool); err != nil {
			return err
		}
	}
	if f.heat != "" || f.cool != "" {
		if err := t.checkSetpoints(heat, cool); err != nil {
			return err
		}
	}
	c["heatTemp"], c["coolTemp"] = heat, cool
	if f.fan != "" {
		if f.fan != "auto" && f.fan != "on" {
			return usage("--fan must be auto or on.")
		}
		c["heatFan"], c["coolFan"] = f.fan, f.fan
	}
	return nil
}

func (t *thermostat) newComfortName(name string) error {
	if name == "" || strings.ContainsAny(name, ",=") {
		return usage("Comfort setting names can't be empty or contain a comma or equals sign.")
	}
	for _, c := range t.climates() {
		if strings.EqualFold(str(c, "name"), name) {
			return usage("%s already has a comfort setting named %s.", t.name, str(c, "name"))
		}
	}
	return nil
}

func oneName(args []string) (string, error) {
	if len(args) != 1 {
		return "", usage("Expected exactly one NAME; quote names that contain spaces.")
	}
	return args[0], nil
}

func comfortCommand() *command {
	return &command{name: "comfort", summary: "Manage comfort settings (the Home, Away and Sleep presets a schedule uses)", subs: []*command{
		{name: "list", target: true, summary: "Show comfort settings and their setpoints",
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, _ []string) (any, error) {
					return a.each(false, []string{"Program"}, func(t *thermostat) (obj, error) {
						out := []obj{}
						for _, c := range t.climates() {
							out = append(out, t.comfortView(c))
						}
						return obj{"comfort": out, "unit": t.unit()}, nil
					})
				}
			}},
		{name: "set", args: "NAME", target: true, write: true, summary: "Change a comfort setting's setpoints, fan or name",
			help: `
Affects every scheduled period that uses this comfort setting. The old program is
backed up first; undo with ` + "`thermobee backup restore latest`" + `.

Examples:
  thermobee comfort set Home --heat 22
  thermobee comfort set Sleep --heat 63F --cool 78F --dry-run`,
			setup: func(fs *flag.FlagSet) runFunc {
				var f comfortFlags
				f.declare(fs)
				rename := fs.String("rename", "", "new `NAME`")
				return func(a *app, args []string) (any, error) {
					name, err := oneName(args)
					if err != nil {
						return nil, err
					}
					if f == (comfortFlags{}) && *rename == "" {
						return nil, usage("Nothing to change; pass --heat, --cool, --fan or --rename.")
					}
					return a.each(true, []string{"Program"}, func(t *thermostat) (obj, error) {
						ref, err := t.climateRef(name)
						if err != nil {
							return nil, err
						}
						next := clone(sub(t.obj, "program"))
						c := climateBy(next, "climateRef", ref)
						if err := f.edit(t, c); err != nil {
							return nil, err
						}
						if *rename != "" {
							if err := t.newComfortName(*rename); err != nil {
								return nil, err
							}
							c["name"] = *rename
						}
						return a.writeProgram(t, next)
					})
				}
			}},
		{name: "create", args: "NAME", target: true, write: true, summary: "Add a custom comfort setting",
			help: `
Setpoints and fan mode you don't give are copied from --from.

Example:
  thermobee comfort create "Movie night" --from Home --heat 23`,
			setup: func(fs *flag.FlagSet) runFunc {
				var f comfortFlags
				f.declare(fs)
				from := fs.String("from", "home", "existing comfort setting `NAME` to copy")
				return func(a *app, args []string) (any, error) {
					name, err := oneName(args)
					if err != nil {
						return nil, err
					}
					return a.each(true, []string{"Program"}, func(t *thermostat) (obj, error) {
						if err := t.newComfortName(name); err != nil {
							return nil, err
						}
						src, err := t.climate(*from)
						if err != nil {
							return nil, err
						}
						c := clone(src)
						delete(c, "climateRef") // the server assigns one
						c["name"], c["owner"] = name, "user"
						if err := f.edit(t, c); err != nil {
							return nil, err
						}
						next := clone(sub(t.obj, "program"))
						climates, _ := next["climates"].([]any)
						next["climates"] = append(climates, c)
						return a.writeProgram(t, next)
					})
				}
			}},
		{name: "delete", args: "NAME", target: true, write: true, summary: "Delete a custom comfort setting",
			help: "Fails if the schedule still uses it. Home, Away and Sleep can't be deleted.",
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, args []string) (any, error) {
					name, err := oneName(args)
					if err != nil {
						return nil, err
					}
					return a.each(true, []string{"Program"}, func(t *thermostat) (obj, error) {
						ref, err := t.climateRef(name)
						if err != nil {
							return nil, err
						}
						switch ref {
						case "home", "away", "sleep", "wakeup":
							return nil, usage("%s is built in and can't be deleted.", t.climateName(ref))
						}
						next := clone(sub(t.obj, "program"))
						for i, day := range scheduleOf(next) {
							for _, s := range day {
								if s == ref {
									return nil, usage("%s is still used in the schedule on %s.", t.climateName(ref), days[i])
								}
							}
						}
						var keep []any
						for _, c := range list(next, "climates") {
							if str(c, "climateRef") != ref {
								keep = append(keep, c)
							}
						}
						next["climates"] = keep
						return a.writeProgram(t, next)
					})
				}
			}},
	}}
}

func backupCommand() *command {
	return &command{name: "backup", summary: "Save and restore the schedule and comfort settings", subs: []*command{
		{name: "create", target: true, summary: "Save the current schedule and comfort settings on this computer",
			help: "Schedule and comfort changes already do this automatically.",
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, _ []string) (any, error) {
					return a.each(false, []string{"Program"}, func(t *thermostat) (obj, error) {
						id, err := a.saveBackup(t)
						return obj{"backup": id}, err
					})
				}
			}},
		{name: "list", target: true, summary: "List saved backups, newest first",
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, _ []string) (any, error) {
					return a.each(false, nil, func(t *thermostat) (obj, error) {
						ids, err := a.backups(t.id)
						return obj{"backups": ids}, err
					})
				}
			}},
		{name: "restore", args: "BACKUP|latest", target: true, write: true, summary: "Put back a saved schedule and its comfort settings",
			help: `
Each change saves the program as it was just before, so "latest" undoes the most recent
one. A restore is itself a change with its own backup: restoring "latest" twice redoes.`,
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, args []string) (any, error) {
					if len(args) != 1 {
						return nil, usage("Expected one backup ID, or latest.")
					}
					return a.each(true, []string{"Program"}, func(t *thermostat) (obj, error) { return a.restore(t, args[0]) })
				}
			}},
	}}
}
