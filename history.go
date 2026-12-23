package main

import (
	"encoding/json"
	"flag"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

var historyColumns = []string{"zoneAveTemp", "outdoorTemp", "zoneHumidity", "zoneHeatTemp", "zoneCoolTemp", "hvacMode", "zoneClimate", "zoneCalendarEvent",
	"fan", "compHeat1", "compHeat2", "auxHeat1", "auxHeat2", "auxHeat3", "compCool1", "compCool2"}

type sample struct {
	at   string // "2026-12-23 08:05", thermostat time
	vals map[string]string
}

func (s sample) float(k string) (float64, bool) {
	f, err := strconv.ParseFloat(s.vals[k], 64)
	return f, err == nil
}

func (s sample) seconds(keys ...string) (total float64) {
	for _, k := range keys {
		f, _ := s.float(k)
		total += f
	}
	return total
}

func (s sample) heat() float64 {
	return s.seconds("compHeat1", "compHeat2", "auxHeat1", "auxHeat2", "auxHeat3")
}
func (s sample) cool() float64 { return s.seconds("compCool1", "compCool2") }

// samples fetches 5-minute rows. The API takes UTC dates but labels rows with
// thermostat time, so ask for a day either side and trim.
func (a *app) samples(id string, from, to time.Time) ([]sample, error) {
	byTime := map[string]sample{}
	for start := from.AddDate(0, 0, -1); !start.After(to.AddDate(0, 0, 1)); start = start.AddDate(0, 0, 31) {
		end := start.AddDate(0, 0, 30)
		if last := to.AddDate(0, 0, 1); end.After(last) {
			end = last
		}
		b, _ := json.Marshal(obj{"startDate": start.Format("2006-01-02"), "endDate": end.Format("2006-01-02"),
			"columns": strings.Join(historyColumns, ","), "selection": obj{"selectionType": "thermostats", "selectionMatch": id}})
		out, err := a.api.call("GET", "runtimeReport", url.Values{"format": {"json"}, "body": {string(b)}}, nil)
		if err != nil {
			return nil, err
		}
		for _, r := range list(out, "reportList") {
			rows, _ := r["rowList"].([]any)
			for _, row := range rows {
				line, _ := row.(string)
				f := strings.Split(line, ",")
				if len(f) < len(historyColumns)+2 || f[0] < from.Format("2006-01-02") || f[0] > to.Format("2006-01-02") {
					continue
				}
				s := sample{at: f[0] + " " + strings.TrimSuffix(f[1], ":00"), vals: map[string]string{}}
				for i, c := range historyColumns {
					s.vals[c] = f[i+2]
				}
				if _, ok := s.float("zoneAveTemp"); ok { // rows without data are in the future or offline
					byTime[s.at] = s
				}
			}
		}
	}
	out := make([]sample, 0, len(byTime))
	for _, s := range byTime {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].at < out[j].at })
	return out, nil
}

func summarize(samples []sample, celsius bool) obj {
	out := obj{"samples": len(samples)}
	stats := func(k string) any {
		var lo, hi, sum float64
		n := 0
		for _, s := range samples {
			if f, ok := s.float(k); ok {
				if n == 0 || f < lo {
					lo = f
				}
				if n == 0 || f > hi {
					hi = f
				}
				sum += f
				n++
			}
		}
		if n == 0 {
			return nil
		}
		return obj{"min": fromF(lo, celsius), "avg": fromF(sum/float64(n), celsius), "max": fromF(hi, celsius)}
	}
	out["indoor"], out["outdoor"] = stats("zoneAveTemp"), stats("outdoorTemp")
	var heat, cool, fan, hum float64
	n := 0
	for _, s := range samples {
		heat += s.heat()
		cool += s.cool()
		fan += s.seconds("fan")
		if f, ok := s.float("zoneHumidity"); ok {
			hum += f
			n++
		}
	}
	out["humidity"] = mean(hum, n)
	out["heat_minutes"], out["cool_minutes"], out["fan_minutes"] = minutes(heat), minutes(cool), minutes(fan)
	return out
}

func historyCommand() *command {
	return &command{name: "history", target: true, summary: "Show past temperatures and heating, cooling and fan runtime",
		help: `
Each entry covers one interval, labeled by its start in the thermostat's local time:
indoor and outdoor temperature, average humidity, and minutes of heat, cool and fan.
samples counts the 5-minute readings behind it; fewer than expected means missing data.
Heat includes every stage and type of heat.

With --interval 5m, entries are single readings and also show the setpoints, comfort
setting and any event (such as a hold) at the time. Keep the range short.

ecobee updates this data about every 15 minutes, with up to an hour's delay. Don't poll.

Examples:
  thermobee history                                        the last 7 days, by day
  thermobee history --from 2026-12-22 --to 2026-12-22 --interval hour`,
		setup: func(fs *flag.FlagSet) runFunc {
			from := fs.String("from", "", "first `DATE`, YYYY-MM-DD (default: 6 days before --to)")
			to := fs.String("to", "", "last `DATE`, inclusive (default: today)")
			interval := fs.String("interval", "day", "`SIZE` of each entry: day, hour or 5m")
			return func(a *app, _ []string) (any, error) {
				cut := map[string]int{"day": 10, "hour": 13, "5m": 16}[*interval]
				if cut == 0 {
					return nil, usage("--interval must be day, hour or 5m.")
				}
				return a.each(false, nil, func(t *thermostat) (obj, error) {
					now, err := t.localTime()
					if err != nil {
						return nil, err
					}
					last := now.Truncate(24 * time.Hour)
					if *to != "" {
						if last, err = time.Parse("2006-01-02", *to); err != nil {
							return nil, usage("--to must look like 2026-12-23.")
						}
					}
					first := last.AddDate(0, 0, -6)
					if *from != "" {
						if first, err = time.Parse("2006-01-02", *from); err != nil {
							return nil, usage("--from must look like 2026-12-23.")
						}
					}
					if first.After(last) || last.Sub(first) > 366*24*time.Hour {
						return nil, usage("--from must be before --to, and at most a year earlier.")
					}
					all, err := a.samples(t.id, first, last)
					if err != nil {
						return nil, err
					}
					out := []obj{}
					for i := 0; i < len(all); {
						j := i
						for j < len(all) && all[j].at[:cut] == all[i].at[:cut] {
							j++
						}
						var e obj
						if *interval == "5m" {
							s := all[i]
							t5 := func(k string) any {
								if f, ok := s.float(k); ok {
									return fromF(f, t.celsius)
								}
								return nil
							}
							e = obj{"indoor": t5("zoneAveTemp"), "outdoor": t5("outdoorTemp"), "heat_setpoint": t5("zoneHeatTemp"), "cool_setpoint": t5("zoneCoolTemp"),
								"mode": s.vals["hvacMode"], "comfort": s.vals["zoneClimate"], "event": s.vals["zoneCalendarEvent"],
								"heat_seconds": s.heat(), "cool_seconds": s.cool(), "fan_seconds": s.seconds("fan")}
						} else {
							e = summarize(all[i:j], t.celsius)
						}
						e["start"] = all[i].at[:cut]
						if cut == 13 {
							e["start"] = all[i].at[:cut] + ":00"
						}
						out = append(out, e)
						i = j
					}
					return obj{"history": out, "unit": t.unit()}, nil
				})
			}
		}}
}
