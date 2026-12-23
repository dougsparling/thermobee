package main

import (
	_ "embed"
	"flag"
	"os"
	"path/filepath"
	"strings"
)

//go:embed skills/thermobee/SKILL.md
var skillText string

var skillDirs = map[string]string{
	"claude":   ".claude/skills",
	"codex":    ".agents/skills",
	"opencode": ".config/opencode/skills",
}

func skillCommand() *command {
	const agents = "claude|codex|opencode"
	target := func(args []string) (string, string, error) {
		if len(args) != 1 || skillDirs[args[0]] == "" {
			return "", "", usage("Expected one of claude, codex or opencode.")
		}
		home, err := os.UserHomeDir()
		return home, filepath.Join(home, filepath.FromSlash(skillDirs[args[0]]), "thermobee", "SKILL.md"), err
	}
	return &command{name: "skill", summary: "Teach a coding agent when to use thermobee", subs: []*command{
		{name: "install", args: agents, summary: "Install the skill for an agent, for the current user",
			help: `
Writes SKILL.md to ~/.claude/skills (Claude Code), ~/.agents/skills (Codex) or
~/.config/opencode/skills (OpenCode). OpenCode also reads the other two, so nothing is
written if it can already see the skill. Run again after upgrading; restart the agent
if the skill doesn't show up.`,
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, args []string) (any, error) {
					home, path, err := target(args)
					if err != nil {
						return nil, err
					}
					if args[0] == "opencode" {
						for _, other := range []string{"claude", "codex"} {
							p := filepath.Join(home, filepath.FromSlash(skillDirs[other]), "thermobee", "SKILL.md")
							if _, err := os.Stat(p); err == nil {
								path = p // refresh the copy OpenCode already sees
								break
							}
						}
					}
					if old, err := os.ReadFile(path); err == nil && !strings.Contains(string(old), "name: thermobee") {
						return nil, fail(exitFailure, "exists", path+" already exists and isn't thermobee's.", "")
					}
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						return nil, err
					}
					return obj{"installed": path}, os.WriteFile(path, []byte(skillText), 0o644)
				}
			}},
		{name: "uninstall", args: agents, summary: "Remove the skill from an agent",
			setup: func(fs *flag.FlagSet) runFunc {
				return func(a *app, args []string) (any, error) {
					_, path, err := target(args)
					if err != nil {
						return nil, err
					}
					if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
						return nil, err
					}
					_ = os.Remove(filepath.Dir(path)) // only if now empty
					return obj{"removed": path}, nil
				}
			}},
	}}
}
