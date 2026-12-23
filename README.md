# thermobee: an ecobee CLI for AI agents

Let agents control your ecobee thermostat and fix its schedule, with **no developer API key**.

thermobee is an unofficial ecobee command-line tool and agent skill for Claude Code, Codex, OpenCode, and anything else that can run shell commands. ecobee [no longer accepts new API developers](https://www.ecobee.com/en-us/developers/), so it signs in with your normal ecobee account instead. You don't need Home Assistant or an MCP server either: it's a single binary that talks directly to ecobee.

I built it because scheduling in ecobee's app is surprisingly painful. With thermobee, a whole week's schedule is one line, and you can preview it, back it up and undo it. Install it, log in once, then ask your agent for things like:

- "Heat to 22 from 10am to 1am every day, and keep it off overnight."
- "We're in Hawaii February 1st to 10th. Set the thermostat accordingly."
- "How long did the furnace run last night, and how cold did it get?"

It can edit your weekly schedule and comfort settings, and covers holds, vacations, HVAC mode, settings, alerts, filter reminders, and temperature and runtime history. It detects what your thermostat supports, and handles accounts with several thermostats.

**This is unofficial and not affiliated with ecobee.** It uses the same login as ecobee's website, so it could stop working if ecobee changes that. Your schedule is stored by ecobee, not thermobee, and keeps running either way.

## Install

### Automatic

Paste this into your coding agent of choice:

```text
set up https://github.com/dougsparling/thermobee for me, passing interactive auth back to me
```

### Manual

On macOS and Linux:

```sh
mkdir -p ~/.local/bin
curl -fsSL "https://github.com/dougsparling/thermobee/releases/latest/download/thermobee_$(uname -s)_$(uname -m).tar.gz" | tar xz -C ~/.local/bin thermobee
```

Make sure `~/.local/bin` is on your `PATH`. For Windows, download the zip from [Releases](https://github.com/dougsparling/thermobee/releases). With Go 1.26 or later, you can also run `go install github.com/dougsparling/thermobee@latest`.

Then sign in. Do this yourself, in a terminal, so your password never goes through an agent:

```sh
thermobee login
```

Authenticator app and SMS verification codes work. Push and email verification don't.

Finally, install the skill for whichever agent you use:

```sh
thermobee skill install claude     # Claude Code
thermobee skill install codex      # Codex
thermobee skill install opencode   # OpenCode
```

The skill is tiny. It tells the agent when to reach for thermobee, and `thermobee --help` teaches it the rest. Any other agent that can run shell commands can use thermobee the same way: tell it to start with `thermobee --help`.

## Use it yourself

```sh
thermobee status
thermobee schedule get
thermobee schedule set mon-fri="06:30 Home, 08:30 Away, 17:00 Home, 22:30 Sleep" --dry-run
thermobee hold set --heat 22 --until 3h
```

Output is JSON.

## Safety

- `--dry-run` works on every thermostat change and shows exactly what would happen.
- Schedule and comfort setting changes save a backup first. `thermobee backup restore latest` undoes the last one.
- Most changes are read back from ecobee to confirm that they stuck.
- Your password is never saved. The login token is stored in `~/.config/thermobee`, readable only by you. Treat it like a password, and delete it with `thermobee logout`.
- Installer settings such as wiring and compressor protection are off limits.

## Why not skip the cloud and use HomeKit?

Most recent ecobees can also be controlled over your local network with HomeKit. For some people, that's the better choice:

- It keeps working when your internet or ecobee's cloud is down.
- There's no ecobee password or login token involved.
- It doesn't depend on ecobee's website login staying the same.

The catch is that HomeKit only covers what the thermostat is doing now: temperature, mode, fan, and switching between Home, Away and Sleep. It has no concept of ecobee's weekly schedule, so it can't read or edit it. You also can't create comfort settings, or get at vacations, runtime history, and most of the settings thermobee covers.

You could imitate a schedule by sending changes from a computer that's always on. thermobee edits the real one instead, which keeps running when your computer is off. Scheduling is the reason thermobee exists, so it uses ecobee's cloud.

If staying fully local matters more to you, try one of these:

- [ThermoSlop](https://github.com/martellj/thermoslop): a CLI and MCP server, also built with agents in mind
- [ecobee-local](https://github.com/addition-official/ecobee-local): a Python library, CLI and small GUI

An ecobee can only be paired with one HomeKit home at a time, so you'd need to remove it from Apple Home first. thermobee doesn't use HomeKit, so it can run alongside either of them.

## What's been tested

Everything was tested on one real thermostat, with a furnace and air conditioner. Multiple thermostats are only tested against a simulated ecobee, and heat pumps, room sensors and air quality readings haven't been tested on real hardware. There are no controls for humidifiers, dehumidifiers or ventilators, because I don't have any to test with. If something's off with your setup, please [open an issue](https://github.com/dougsparling/thermobee/issues).

## Credits

The login flow follows the one worked out by [python-ecobee-api](https://github.com/nkgilley/python-ecobee-api), the library behind Home Assistant's ecobee integration.

MIT licensed.
