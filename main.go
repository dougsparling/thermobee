// Command thermobee lets agents (and people) control ecobee thermostats.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"
	"time"
)

// version is set by release builds.
var version = "dev"

const (
	exitFailure     = 1
	exitUsage       = 2
	exitAuth        = 3
	exitUnsupported = 4
	exitUnverified  = 5
)

type cliError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	exit    int
}

func (e *cliError) Error() string { return e.Message }

func fail(exit int, code, msg, hint string) *cliError {
	return &cliError{Code: code, Message: msg, Hint: hint, exit: exit}
}

func usage(format string, a ...any) *cliError {
	return fail(exitUsage, "usage", fmt.Sprintf(format, a...), "")
}

func asCLIError(err error) *cliError {
	var ce *cliError
	if errors.As(err, &ce) {
		return ce
	}
	return fail(exitFailure, "error", err.Error(), "")
}

type runFunc func(a *app, args []string) (any, error)

// command is a node in the CLI tree. Leaves have setup, which declares flags
// and returns the function to run.
type command struct {
	name    string
	args    string
	summary string
	help    string
	target  bool // accepts --thermostat
	write   bool // changes the thermostat: accepts --dry-run
	subs    []*command
	setup   func(fs *flag.FlagSet) runFunc
}

type app struct {
	api        *client
	dir        string
	now        func() time.Time
	poll       time.Duration
	selector   string
	dryRun     bool
	unverified bool
	partial    *cliError
}

func main() {
	if version == "dev" {
		if bi, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(bi.Main.Version, "v") {
			version = strings.TrimPrefix(bi.Main.Version, "v")
		}
	}
	dir, err := configDir()
	if err != nil {
		os.Exit(report(os.Stderr, err))
	}
	h := newHTTPClient()
	a := &app{dir: dir, now: time.Now, poll: time.Second,
		api: &client{http: h, base: apiBase, auth: &authStore{http: h, base: authBase, dir: dir}}}
	os.Exit(run(a, os.Args[1:], os.Stdout, os.Stderr))
}

func report(w io.Writer, err error) int {
	ce := asCLIError(err)
	writeJSON(w, obj{"error": ce})
	return ce.exit
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func run(a *app, args []string, stdout, stderr io.Writer) int {
	cmd, path := root(), []string{"thermobee"}
	for len(cmd.subs) > 0 {
		if len(args) == 0 {
			printHelp(stdout, cmd, path, nil)
			if cmd.name == "thermobee" {
				return 0
			}
			return exitUsage
		}
		switch args[0] {
		case "--help", "-h", "-help":
			printHelp(stdout, cmd, path, nil)
			return 0
		case "help":
			args = append(append([]string{}, args[1:]...), "--help")
			continue
		case "--version", "-v":
			args[0] = "version"
		}
		var next *command
		for _, s := range cmd.subs {
			if s.name == args[0] {
				next = s
			}
		}
		if next == nil {
			return report(stderr, fail(exitUsage, "usage", fmt.Sprintf("Unknown command %q.", args[0]),
				"Run `"+strings.Join(path, " ")+" --help`."))
		}
		cmd, path, args = next, append(path, next.name), args[1:]
	}

	fs := flag.NewFlagSet(cmd.name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	exec := cmd.setup(fs)
	if cmd.target {
		fs.StringVar(&a.selector, "thermostat", "", "thermostat `ID or name`, a comma-separated list, or \"all\"")
	}
	if cmd.write {
		fs.BoolVar(&a.dryRun, "dry-run", false, "show what would change without sending it")
	}
	helpHint := "Run `" + strings.Join(path, " ") + " --help`."
	var positional []string
	for rest := args; ; { // the flag package stops at the first positional; keep going
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				printHelp(stdout, cmd, path, fs)
				return 0
			}
			return report(stderr, fail(exitUsage, "usage", err.Error(), helpHint))
		}
		if fs.NArg() == 0 {
			break
		}
		positional, rest = append(positional, fs.Arg(0)), fs.Args()[1:]
	}
	if cmd.args == "" && len(positional) > 0 {
		return report(stderr, fail(exitUsage, "usage", fmt.Sprintf("Unexpected argument %q.", positional[0]), helpHint))
	}
	out, err := exec(a, positional)
	if err != nil {
		ce := *asCLIError(err)
		if ce.exit == exitUsage && ce.Hint == "" {
			ce.Hint = helpHint
		}
		return report(stderr, &ce)
	}
	writeJSON(stdout, out)
	switch {
	case a.partial != nil:
		return report(stderr, a.partial)
	case a.unverified:
		return report(stderr, fail(exitUnverified, "unverified",
			"ecobee accepted the change, but reading it back did not show it yet.",
			"Check the current state before retrying."))
	}
	return 0
}

func printHelp(w io.Writer, c *command, path []string, fs *flag.FlagSet) {
	p := func(f string, a ...any) { fmt.Fprintf(w, f+"\n", a...) }
	full := strings.Join(path, " ")
	p("%s\n", c.summary)
	if len(c.subs) > 0 {
		p("Usage: %s <command> [flags]\n\nCommands:", full)
		var walk func(c *command, prefix string)
		walk = func(c *command, prefix string) {
			for _, s := range c.subs {
				if len(s.subs) > 0 {
					walk(s, prefix+s.name+" ")
					continue
				}
				p("  %-20s %s", prefix+s.name, s.summary)
			}
		}
		walk(c, "")
	} else {
		line := "Usage: " + full
		if c.args != "" {
			line += " " + c.args
		}
		p("%s [flags]", line)
	}
	if c.help != "" {
		p("\n%s", strings.TrimSpace(c.help))
	}
	if fs != nil {
		first := true
		fs.VisitAll(func(f *flag.Flag) {
			if first {
				p("\nFlags:")
				first = false
			}
			name, text := flag.UnquoteUsage(f)
			def := ""
			if f.DefValue != "" && f.DefValue != "false" && f.DefValue != "0" {
				def = " (default " + f.DefValue + ")"
			}
			p("  --%s\n        %s%s", strings.TrimSpace(f.Name+" "+name), text, def)
		})
	}
	if len(c.subs) > 0 {
		p("\nRun `%s <command> --help` for flags and examples.", full)
	}
}
