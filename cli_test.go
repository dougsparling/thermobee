package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// fakeEcobee stands in for both the API and the login host.
type fakeEcobee struct {
	*httptest.Server
	thermostats []obj
	valid       string // the access token it accepts
	refreshes   int
	posts       []obj
	ignore      bool   // accept writes but don't store them
	reject      string // thermostat ID whose writes fail
	mfa         string // path of the MFA challenge, if any
}

func fakeThermostat(id, name string) obj {
	week := make([]any, 7)
	for i := range week {
		day := make([]any, 48)
		for j := range day {
			day[j] = "home"
			if j < 14 {
				day[j] = "sleep"
			}
		}
		week[i] = day
	}
	climate := func(ref, name string, heat, cool int) any {
		return obj{"climateRef": ref, "name": name, "heatTemp": heat, "coolTemp": cool, "heatFan": "auto", "coolFan": "auto", "vent": "off"}
	}
	return clone(obj{"identifier": id, "name": name, "thermostatTime": "2026-12-23 12:00:00",
		"settings": obj{"useCelsius": true, "hvacMode": "heat", "heatStages": 1, "coolStages": 0, "heatRangeLow": 450, "heatRangeHigh": 790,
			"coolRangeLow": 650, "coolRangeHigh": 920, "heatMinTemp": 450, "coolMaxTemp": 1200, "disablePreHeating": false},
		"runtime": obj{"connected": true, "actualTemperature": 700, "desiredHeat": 716, "desiredCool": 780, "desiredFanMode": "auto"},
		"events":  []any{},
		"notificationSettings": obj{"equipment": []any{obj{"type": "ac", "enabled": false, "filterLastChanged": "2014-01-06", "filterLife": 3,
			"filterLifeUnits": "month", "remindMeDate": "2014-04-06"}}},
		"program": obj{"currentClimateRef": "home", "schedule": week, "climates": []any{
			climate("home", "Home", 716, 780), climate("away", "Away", 640, 820), climate("sleep", "Sleep", 640, 800)}}})
}

func newFake(t *testing.T, ts ...obj) (*fakeEcobee, *app) {
	t.Helper()
	f := &fakeEcobee{thermostats: ts, valid: "good"}
	mux := http.NewServeMux()
	mux.HandleFunc("/1/thermostat", f.thermostat)
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/u/login/identifier?state=s1", http.StatusFound)
	})
	mux.HandleFunc("/u/login/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			return
		}
		switch {
		case r.FormValue("state") != "s1":
			w.WriteHeader(http.StatusBadRequest)
		case strings.HasSuffix(r.URL.Path, "identifier"):
			http.Redirect(w, r, "/u/login/password?state=s1", http.StatusFound)
		case r.FormValue("password") != "hunter2":
			w.WriteHeader(http.StatusBadRequest)
		case f.mfa != "":
			http.Redirect(w, r, f.mfa+"?state=s2", http.StatusFound)
		default:
			http.Redirect(w, r, authRedirect+"?code=abc", http.StatusFound)
		}
	})
	mux.HandleFunc("/u/", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("code") == "123456" && r.FormValue("state") == "s2" {
			http.Redirect(w, r, authRedirect+"?code=abc", http.StatusFound)
		}
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		f.refreshes++
		if r.FormValue("grant_type") == "refresh_token" && r.FormValue("refresh_token") != "r1" {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		fmt.Fprintf(w, `{"access_token":%q,"refresh_token":"r1","expires_in":3600}`, f.valid)
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	dir := t.TempDir()
	h := f.Client()
	a := &app{dir: dir, now: time.Now, api: &client{http: h, base: f.URL + "/1/", auth: &authStore{http: h, base: f.URL, dir: dir}}}
	if err := a.api.auth.save(tokens{"r1", "good", time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return f, a
}

func (f *fakeEcobee) thermostat(w http.ResponseWriter, r *http.Request) {
	reply := func(status, code int, extra obj) {
		out := obj{"status": obj{"code": code, "message": ""}}
		for k, v := range extra {
			out[k] = v
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(out)
	}
	if r.Header.Get("Authorization") != "Bearer "+f.valid {
		reply(500, 14, nil)
		return
	}
	var req obj
	if r.Method == "GET" { // one thermostat per page, to exercise paging
		_ = json.Unmarshal([]byte(r.FormValue("json")), &req)
		var match []any
		for _, t := range f.thermostats {
			if m := str(sub(req, "selection"), "selectionMatch"); m == "" || m == str(t, "identifier") {
				match = append(match, t)
			}
		}
		page := num(sub(req, "page"), "page")
		reply(200, 0, obj{"thermostatList": match[page-1 : page], "page": obj{"page": page, "totalPages": len(match)}})
		return
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	id := str(sub(req, "selection"), "selectionMatch")
	if id == f.reject {
		reply(500, 3, nil)
		return
	}
	f.posts = append(f.posts, req)
	for _, t := range f.thermostats {
		if str(t, "identifier") != id || f.ignore {
			continue
		}
		for k, v := range sub(req, "thermostat") {
			if have := sub(t, k); have != nil && k != "program" {
				for field, val := range v.(obj) {
					have[field] = val
				}
			} else {
				t[k] = v
			}
		}
		n := 0
		for _, c := range list(sub(t, "program"), "climates") {
			if n++; str(c, "climateRef") == "" {
				c["climateRef"] = fmt.Sprintf("smart%d", n+len(f.posts))
			}
		}
	}
	reply(200, 0, nil)
}

func cli(t *testing.T, a *app, want int, args ...string) (stdout obj, stderr string) {
	t.Helper()
	a.selector, a.dryRun, a.unverified, a.partial = "", false, false, nil
	var o, e bytes.Buffer
	if got := run(a, args, &o, &e); got != want {
		t.Fatalf("%q exited %d, want %d\n%s%s", args, got, want, o.String(), e.String())
	}
	_ = json.Unmarshal(o.Bytes(), &stdout)
	return stdout, e.String()
}

func TestOneThermostatNeedsNoSelector(t *testing.T) {
	f, a := newFake(t, fakeThermostat("1", "Main"))
	cli(t, a, 0, "schedule", "set", "all=01:00 Sleep, 10:00 Home", "--dry-run")
	if len(f.posts) != 0 {
		t.Fatal("--dry-run sent a change")
	}
	out, _ := cli(t, a, 0, "schedule", "set", "all=01:00 Sleep, 10:00 Home")
	if r := list(out, "thermostats")[0]; !flagOn(r, "verified") || str(r, "backup") == "" {
		t.Errorf("want verified with a backup, got %v", r)
	}
	out, _ = cli(t, a, 0, "schedule", "get")
	if got := str(sub(list(out, "thermostats")[0], "schedule"), "tue"); got != "00:00 Home, 01:00 Sleep, 10:00 Home" {
		t.Errorf("schedule carries over midnight wrong: %q", got)
	}
	if vent := str(list(sub(f.thermostats[0], "program"), "climates")[0], "vent"); vent != "off" {
		t.Error("fields thermobee doesn't manage must be sent back untouched")
	}
	cli(t, a, 0, "backup", "restore", "latest")
	out, _ = cli(t, a, 0, "schedule", "get")
	if got := str(sub(list(out, "thermostats")[0], "schedule"), "tue"); got != "00:00 Sleep, 07:00 Home" {
		t.Errorf("restore: %q", got)
	}
}

func TestSeveralThermostats(t *testing.T) {
	f, a := newFake(t, fakeThermostat("1", "Up"), fakeThermostat("2", "Down"), fakeThermostat("3", "down"))
	if out, _ := cli(t, a, 0, "status"); len(list(out, "thermostats")) != 3 {
		t.Error("reads should cover every thermostat")
	}
	if _, e := cli(t, a, exitUsage, "settings", "set", "preheat=off"); !strings.Contains(e, "Up (1)") {
		t.Errorf("error should list the thermostats: %s", e)
	}
	cli(t, a, exitUsage, "settings", "set", "preheat=off", "--thermostat", "Down") // ambiguous
	cli(t, a, exitUsage, "settings", "set", "preheat=off", "--thermostat", "Attic")
	if len(f.posts) != 0 {
		t.Fatal("nothing should have been sent")
	}
	cli(t, a, 0, "settings", "set", "preheat=off", "--thermostat", "up,2")
	if len(f.posts) != 2 || flagOn(sub(f.thermostats[2], "settings"), "disablePreHeating") {
		t.Error("only the chosen thermostats should change")
	}
	f.reject = "2"
	out, e := cli(t, a, exitFailure, "comfort", "set", "Home", "--heat", "20", "--thermostat", "all")
	r := list(out, "thermostats")
	if len(r) != 3 || !flagOn(r[0], "verified") || sub(r[1], "error") == nil || !flagOn(r[2], "verified") || !strings.Contains(e, "partial_failure") {
		t.Errorf("one failure shouldn't hide the others: %v %s", r, e)
	}
}

func TestRestoreRecreatesDeletedComfort(t *testing.T) {
	_, a := newFake(t, fakeThermostat("1", "Main"))
	cli(t, a, 0, "comfort", "create", "Movie night", "--heat", "23")
	cli(t, a, 0, "schedule", "set", "sat=20:00 movie night, 23:00 Sleep")
	cli(t, a, exitUsage, "comfort", "delete", "Movie night") // still scheduled
	cli(t, a, exitUsage, "comfort", "delete", "Home")
	cli(t, a, 0, "schedule", "set", "sat=07:00 Home, 23:00 Sleep")
	out, _ := cli(t, a, 0, "backup", "list")
	id := list(out, "thermostats")[0]["backups"].([]any)[0].(string)
	cli(t, a, 0, "comfort", "delete", "Movie night")
	cli(t, a, 0, "backup", "restore", id)
	out, _ = cli(t, a, 0, "schedule", "get")
	if got := str(sub(list(out, "thermostats")[0], "schedule"), "sat"); got != "00:00 Home, 20:00 Movie night, 23:00 Sleep" {
		t.Errorf("sat = %q", got)
	}
}

func TestGuards(t *testing.T) {
	f, a := newFake(t, fakeThermostat("1", "Main"))
	cli(t, a, exitUnsupported, "mode", "cool") // no cooling stages
	cli(t, a, exitUnsupported, "settings", "set", "fan-minutes=5")
	cli(t, a, exitUsage, "comfort", "set", "Home", "--heat", "40")
	cli(t, a, exitUsage, "hold", "set", "--heat", "21", "--until", "2020-01-01 00:00")
	cli(t, a, exitUsage, "hold", "set", "--heat", "21", "--comfort", "Away")
	cli(t, a, exitUsage, "reminders", "set", "ac", "--enabled", "on") // overdue: would email the user
	if len(f.posts) != 0 {
		t.Fatal("invalid changes must not be sent")
	}
	cli(t, a, 0, "reminders", "set", "ac", "--enabled", "on", "--last-changed", "2026-12-01")
	out, _ := cli(t, a, 0, "settings", "set", "heat-min=8")
	if str(list(out, "thermostats")[0], "backup") == "" { // ecobee may move comfort settings to fit
		t.Error("changing a setpoint limit should save a backup")
	}
	f.ignore = true
	cli(t, a, exitUnverified, "settings", "set", "preheat=off")
}

func TestTokens(t *testing.T) {
	f, a := newFake(t, fakeThermostat("1", "Main"))
	f.valid = "newer" // the saved token is revoked early
	cli(t, a, 0, "status")
	cli(t, a, 0, "status")
	if f.refreshes != 1 {
		t.Errorf("refreshed %d times, want 1", f.refreshes)
	}
	if st, err := os.Stat(a.api.auth.path()); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("tokens must be private: %v %v", st.Mode(), err)
	}
	_ = a.api.auth.save(tokens{Refresh: "revoked"})
	if _, e := cli(t, a, exitAuth, "status"); !strings.Contains(e, "thermobee login") {
		t.Errorf("should say how to log in: %s", e)
	}
	cli(t, a, 0, "logout")
	cli(t, a, exitAuth, "status")
}

func TestLogin(t *testing.T) {
	f, a := newFake(t, fakeThermostat("1", "Main"))
	var asked string
	try := func(answers ...string) error {
		return a.api.auth.login(func(label string, _ bool) (string, error) {
			asked = label
			if len(answers) == 0 {
				return "", io.EOF
			}
			next := answers[0]
			answers = answers[1:]
			return next, nil
		})
	}
	cli(t, a, 0, "logout")
	if err := try("me@example.com", "wrong"); asCLIError(err).Code != "login_failed" {
		t.Errorf("wrong password: %v", err)
	}
	if err := try("me@example.com", "hunter2"); err != nil {
		t.Fatal(err)
	}
	cli(t, a, 0, "status")
	for path, label := range map[string]string{"/u/mfa-otp-challenge": "authenticator", "/u/mfa-sms-challenge": "SMS"} {
		f.mfa = path
		if err := try("me@example.com", "hunter2", "000000"); asCLIError(err).Code != "login_failed" {
			t.Errorf("wrong code: %v", err)
		}
		if err := try("me@example.com", "hunter2", "123456"); err != nil {
			t.Error(err)
		}
		if !strings.Contains(asked, label) {
			t.Errorf("%s asked for %q", path, asked)
		}
	}
}

// Every command must explain itself: agents have no other documentation.
func TestHelp(t *testing.T) {
	_, a := newFake(t)
	var walk func(c *command, path []string)
	walk = func(c *command, path []string) {
		var o, e bytes.Buffer
		if code := run(a, append(append([]string{}, path...), "--help"), &o, &e); code != 0 || !strings.Contains(o.String(), "Usage: thermobee") {
			t.Errorf("%v --help: %d %s", path, code, e.String())
		}
		if c.summary == "" || (len(c.subs) == 0) == (c.setup == nil) {
			t.Errorf("%v is incomplete", path)
		}
		for _, s := range c.subs {
			walk(s, append(append([]string{}, path...), s.name))
		}
	}
	walk(root(), nil)
	cli(t, a, exitUsage, "schedul")
	cli(t, a, exitUsage, "status", "--bogus")
	cli(t, a, exitUsage, "status", "extra")
}
