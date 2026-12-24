# Mods and updates

[Español](es/mods.md) · [Back to the README](../README.md)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/mods.en.dark.svg">
  <img src="images/mods.en.light.svg" alt="The Mods tab, with an update and a mod to enable marked but not applied">
</picture>

## Mods

| Command | What it does |
|---|---|
| `mcsctl mods` | lists the mods and the updates found |
| `mcsctl mods search TEXT... [--page N]` | looks on Modrinth for mods for this game and loader |
| `mcsctl mods show NAME [--unstable]` | the card of a mod and its versions; betas with `--unstable` |
| `mcsctl mods add NAME\|FILE.jar...` | adds mods from Modrinth with those they need, or your own jars |
| `mcsctl mods enable NAME...` | enables them, and the mods that they need |
| `mcsctl mods disable NAME...` | disables them, and the mods that need them |
| `mcsctl mods remove NAME...` | deletes them, and disables the mods that need them |
| `mcsctl mods update NAME...` | updates them to the newest version for this game |
| `mcsctl mods update NAME --version X` | takes one to that version, even an older one |
| `mcsctl mods check NAME...` | asks Modrinth now for a new version |

`NAME` is the name of the mod, its id or its file. If it could be more than one, nothing is done and
they are listed: use the file. A jar copied in by hand is listed and changed like any other.

### How a change is applied

`add`, `enable`, `disable`, `remove` and `update` show the plan, ask, make a backup, and apply it all
with one restart. The plan warns of mods that do not go together or lack another ("may" when it is
not sure), and of blocks and items that would go from the world.

| Option | |
|---|---|
| `--yes` | does not ask |
| `--now` | does not wait for the players |
| `--no-backup` | makes no backup |

> [!WARNING]
> If a mod that adds blocks or items goes, Minecraft takes them out of the world, and only a backup
> brings them back.

If the plan is different by the time it is applied, it is shown again and you are asked again; with
`--yes`, it ends with an error. Without a terminal and without `--yes`, it only shows the plan.

### If Minecraft does not start with the new mods

It stays stopped, and **nothing is put back by itself**. `mcsctl mods` and `mcsctl status` name the
mods to blame and the commands that fix it:

```bash
mcsctl logs                   # what went wrong
mcsctl mods disable NAME      # take the mod out
mcsctl backup restore ID      # or go back to the backup made first
```

Removing the mod or changing its version fixes it too. Paper starts even if a plugin does not load:
the change stays, and `mcsctl status` names the plugin.

<details>
<summary>Limits and details</summary>

- Only the first 500 jars of the folder, by name, are read. With more, `mcsctl mods`, the plan and
  the interface say so.
- "Not read whole" means that some jars inside a mod could not be read. The plan then says that it may
  have what another mod lacks.
- Disabling a mod that a change of version disabled only keeps it disabled, with no restart.
- Minecraft is started with `-Duser.language=en -Duser.country=US`, to recognise the errors of Fabric.
  If `JDK_JAVA_OPTIONS` or `JAVA_TOOL_OPTIONS` already set one of them, that one is respected.

</details>

## Updates

```bash
mcsctl updates          # what the last look found
mcsctl updates check    # look now
mcsctl updates apply    # show what would change, ask, and apply it
```

The service looks every `updates.check_every` (12h). Applying them makes a backup, stops Minecraft for
a moment and starts it again. **If it does not start, the backup is put back by itself.**

To apply them without being asked, in the hours of `updates.window`:

```bash
mcsctl config set updates.auto_mods true
```

- Only the mods and the loader are updated, never the version of the game.
- A mod that you disabled is never enabled.
- If the updates are no longer those you were shown, nothing is touched and you are asked again; with
  `--yes` or `--confirm`, it ends with an error.
- A new version of a mod with a lower number than the installed one is marked, and the updates wait
  for you to apply them by hand.

## Change the game version

```bash
mcsctl upgrade --list            # the versions there are; also test ones with --unstable
mcsctl upgrade 26.2 --check      # what it would change, without changing it
mcsctl upgrade 26.2              # shows it, and asks you to type 26.2
mcsctl upgrade 26.2 --confirm 26.2   # the same without a terminal
```

It makes a backup and changes the game, the loader and the mods that have a version for it. If
Minecraft does not start, the backup is put back.

> [!WARNING]
> The mods without a version for the new game are disabled, and going to an older version may break the
> world. Both are shown first.

The game never changes without being asked, not even for a hotfix such as 26.4.1 for 26.4, which can
break mods too. When there is one, `mcsctl updates`, `mcsctl status` and the Updates tab say so.
The old setting `updates.auto_hotfix` is ignored with a warning: delete its line from `config.toml`.
