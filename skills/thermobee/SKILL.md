---
name: thermobee
description: Read and control the user's ecobee thermostat with the thermobee CLI, including schedules, comfort settings, holds, vacations, HVAC mode, settings, and temperature and runtime history. Use when the user asks about their thermostat, ecobee, heating, cooling, or home temperature.
---

# thermobee

`thermobee` is a command-line tool that documents itself. Start with:

```sh
thermobee --help                # workflow, output format, all commands
thermobee capabilities          # what this user's thermostat supports
thermobee <command> --help      # flags and examples
```

- Before a change, run it with `--dry-run` and show the user the result. Skip this only if they asked for that exact change.
- Login is interactive, so always direct the user to run `thermobee login` themselves, in their own terminal. Never run it for them, and never ask for their password or verification code. This applies during setup and whenever the error code is `auth_required`.
- If `thermobee` isn't installed, point the user to https://github.com/dougsparling/thermobee#install.
