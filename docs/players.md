# Players

[Español](es/players.md) · [Back to the README](../README.md)

| Command | What it does |
|---|---|
| `mcsctl players` | lists the whitelist, the administrators, the banned and who is playing; `--json` for programs |
| `mcsctl players whitelist add NAMES` | adds to the whitelist |
| `mcsctl players whitelist remove NAMES` | removes from it |
| `mcsctl players op NAMES` | makes administrators; `--level 1` to `4` chooses [the level](#levels) |
| `mcsctl players deop NAMES` | they stop being administrators |
| `mcsctl players kick NAMES` | disconnects them; `--reason "TEXT"` says why |
| `mcsctl players ban NAMES` | disconnects them and does not let them in again; also `--reason` |
| `mcsctl players pardon NAMES` | lets the banned in again |

`NAMES` is one or more, separated by spaces or commas: `Ana Luis` or `Ana,Luis`.

Every change is made at once. If it fails for somebody, it says for whom, and the others are done.
`ban` asks before doing it, unless you add `--yes`.

With the whitelist off, anybody who is not banned can join, and the list also shows up to 50 players that
the server knows. Turn it on or off with `mcsctl cmd "whitelist on"` or `"whitelist off"`.

With it on, `op` also adds them to the whitelist, and `deop` leaves them there. An administrator can join
without being in it, so to keep one out `whitelist remove` is not enough: use `deop` too.

## Levels

| Level | In Minecraft |
|---|---|
| 1 | moderator |
| 2 | game master |
| 3 | admin |
| 4 | owner |

Without `--level`, a new administrator gets the level of `/op`, at once, and who already is one keeps
theirs. Another level, or changing the level of an administrator, needs a restart of Minecraft: it asks
first, and warns the players. If you say no, nothing changes. `--yes` does not ask, and `--now` does
not wait for the players.

A permissions mod or plugin may change what each level allows.

## With Minecraft stopped

The changes are made too, except `kick`. Only Minecraft can look for an account, so start it first for
somebody who is in no list and whom the server does not know, or last looked up more than a month ago.
