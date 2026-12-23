# Working on thermobee

A single static Go binary that lets agents control ecobee thermostats. To learn how it's used, run `go run . --help`.

## Principles

- **The CLI is the documentation.** An agent must be able to do everything from `--help` alone. When behavior changes, update the help text in the same commit. Keep `skills/thermobee/SKILL.md` thin.
- **Only ship what's been verified on a real thermostat.** Fields existing in the API doesn't mean that writing them works. If you can't test a change on hardware, say so in the PR.
- **One thermostat is a set of one.** Commands go through `app.each`, and output is always `{"thermostats": [...]}`.
- **Stay small.** Standard library plus `golang.org/x/term`.

## Layout

| File | Contents |
| --- | --- |
| `main.go` | Command tree, flag parsing, help output, exit codes |
| `api.go` | HTTP client and loosely typed JSON helpers |
| `auth.go` | Login, token storage and refresh |
| `thermostat.go` | Thermostat selection, and `apply`, which sends and verifies changes |
| `program.go` | Schedule, comfort settings, backups |
| `settings.go` | Table of writable settings |
| `history.go` | Runtime reports |
| `commands.go` | Everything else |
| `skill.go` | Installs the embedded skill |

## Checks

```sh
gofmt -l . && go vet ./... && go test -race ./...
```

Tests run against a fake ecobee server in `cli_test.go` and never touch the network. Set `THERMOBEE_HOME` to keep a development login separate from your real one.

## Testing on real hardware

This changes someone's home, so get the owner's OK first. Save `raw Settings Program Events` before you start, restore everything, and compare afterwards. Before testing cooling in cold weather, set a hold with a high cool setpoint so the compressor can't start.

## ecobee API behavior worth knowing

- Temperatures are integer tenths of a degree Fahrenheit.
- Auth failures arrive as HTTP 500 with status code 1, 14 or 16 in the body.
- `program` must be sent whole, without `currentClimateRef`. The server assigns `climateRef` to new comfort settings, so one must exist before the schedule can use it.
- The thermostat syncs back a few seconds after a write. Its echo of one write can overwrite another sent right after, which is why `apply` waits before verifying. Never run live changes in parallel.
- Switching to auto mode permanently spreads any comfort setting whose heat/cool gap is under `heatCoolMinDelta`.
- Tightening a setpoint limit permanently moves comfort settings that fall outside it.
- Sending the whole `notificationSettings` section resets unrelated alert flags. Send only the entry you're changing.
- Enabling an overdue reminder emails the user immediately.
- Writing `audio` fails to deserialize. The deprecated volume fields in `settings` work.
- Messages, and dismissing them, can take a minute or more to show up.
- Runtime reports take UTC dates but label rows in thermostat time, and are limited to 31 days per request.

## Releasing

Update nothing by hand: the version comes from the tag.

```sh
git tag -a v1.2.3 -m v1.2.3 && git push origin v1.2.3
GITHUB_TOKEN=$(gh auth token) goreleaser release --clean
```
