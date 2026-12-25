# Players

[Español](es/players.md) · [Back to the README](../README.md)

Change them in the Players tab, or with [commands](#commands).

## The Players tab

Open it with `mcsctl` and the key 3. It shows how the whitelist is, who is playing, who is in the
whitelist, the administrators with their [level](#levels), and the banned.

1. Choose somebody and press Enter: it opens what you can do with them. **Add…** is for who is not in the list.
2. What you choose is only marked, in yellow. Nothing is done until you press **Apply…**.
3. **Apply…** shows all the changes, and says if Minecraft has to restart. They are done when you confirm.

What fails stays marked, and the tab says why: press **Apply…** again when it is solved, or **Discard…**.
The marks are lost if you leave the interface; it asks first.

**Kick…** is not marked: it disconnects them as soon as you confirm. It is only there for who is playing.

## The whitelist

With it on, only who is in it and the administrators can join. With it off, anybody who is not banned can.
Then the list does not say who is in the whitelist and the tab does not change it, but you can still make
administrators and ban.

Turn it on or off in the Settings tab, with **Invite only (whitelist)**, or with
`mcsctl config set white-list true` (or `false`); it applies when Minecraft starts again. Turning it on this
way also puts the administrators in the whitelist, just before that start.

If somebody who is playing would be left out, the tab says who and asks before saving, and `config set` says
who after saving. Editing `server.properties` in an editor neither asks nor says it.

To do it at once, use `mcsctl cmd "whitelist on"` or `"whitelist off"`. That does not put the administrators
in it: they can join, but Minecraft may disconnect them when the whitelist changes.

## Commands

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

`--offline`, in all but `kick`, is for [servers without Mojang accounts](#without-mojang-accounts).

With the whitelist off, the list also shows up to 50 players that the server knows.

With it on, `op` also adds them to the whitelist, and `deop` leaves them there. An administrator can join
without being in it, so to keep one out `whitelist remove` is not enough: use `deop` too. The tab does the
same.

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

## Without Mojang accounts

With `online-mode=false`, a player has another account than the one of Mojang with the same name. Until they
join for the first time, Minecraft takes the one of Mojang, if there is one: they are in the whitelist and
cannot join, or banned and can.

- In the tab, those say `Mojang`. Open them and choose **Mark as offline**, or use **Add as offline** in **Add…**, which is what Enter does there.
- With commands, add `--offline`: `mcsctl players whitelist add Notch --offline`.

Marking somebody as offline puts their offline account in place of the Mojang one in the whitelist and among
the administrators. In the bans, the Mojang one stays banned.

With `--offline`, write the name as they use it, capitals included: `Notch` and `notch` are two accounts.

Without `--offline`, `whitelist remove`, `deop` and `pardon` look in their list like this, and take the first that they find:

1. The account that Minecraft uses for that name, in any capitals.
2. The offline account with exactly that name. If the commands of Minecraft do not reach it, they ask for `--offline`.
3. If there are only offline accounts in other capitals, they say which and change nothing.

The whitelist changes at once. For the administrators and the bans Minecraft has to restart if they have never
joined: it asks first, as with the levels. If they have, it is done at once.

If two accounts have one name, each has its row.

Behind a proxy that checks the accounts, such as Velocity, those of Mojang are the right ones.

## With Minecraft stopped

The changes are made too, except `kick`. Only Minecraft can look for an account, so start it first for
somebody who is in no list and whom the server does not know, or last looked up more than a month ago.
