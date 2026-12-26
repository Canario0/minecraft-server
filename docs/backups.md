# Backups

[Español](es/backups.md) · [Back to the README](../README.md)

A backup is the whole server folder in a `.tar.gz`, except `logs/`, `crash-reports/` and
`.mcsctl/`. It is made while Minecraft runs, and checked after it is written. A link to a place
outside the server folder stops it: a backup cannot keep what is there.

[During maintenance](players.md#maintenance) it has your true whitelist, and a restore leaves the server closed.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/backups.en.dark.svg">
  <img src="images/backups.en.light.svg" alt="The Backups tab: temporary and permanent backups">
</picture>

```bash
mcsctl backup create                         # one that only you delete
mcsctl backup create --name "Before the wedding"
mcsctl backup list                           # newest first; --json for scripts
mcsctl backup restore ID --backup-first
mcsctl backup keep ID                        # makes a temporary one permanent
mcsctl backup rename ID "Before the wedding" # --clear takes the name away
mcsctl backup delete ID --yes
```

The ID is the UTC date and time and five letters, like `20261216-093000-K3QZP`. A name has up to 60
characters, and does not make a temporary backup permanent.

## Which ones are kept

| Kind | When it is made | Kept |
|---|---|---|
| `automatic` | every `backups.every` (24h), or with `backup create --temp` | temporary |
| `before-restore` | before a restore, with `--backup-first` | temporary |
| `before-change` | before an update, a change of version or of mods | temporary |
| `manual` | with `backup create` | until you delete it |
| `before-delete` | before `delete-server` | until you delete it |

Of all the temporary ones together, the newest `backups.keep` (3) are kept. Old ones are deleted only
after a new backup goes well, and never the last valid one or the one being restored. None is
deleted while `config.toml` cannot be read.

## Automatic backups

They are made only while Minecraft runs. If the machine was off, one is made when it comes back,
not one for each time missed. One that fails is tried again an hour later, or after `backups.every`
if that is sooner, and `mcsctl status` says why it failed.

If somebody is playing, they are told `backups.warn_players` (30s) before. With
`backups.stop_server = true` Minecraft is stopped for the backup instead, with warnings at 5
minutes, 1 minute and 10 seconds.

To choose the hour yourself, set `backups.every = "0s"` and use cron:

```cron
0 4 * * * mcsctl backup create --temp --now
```

`--now` does not wait for the players; without it, Ctrl+C cancels while it waits.

## Restore

A restore stops Minecraft, puts the backup in place and starts Minecraft again, even if it was
stopped. `logs/`, `crash-reports/` and `.mcsctl/` stay as they are.

> [!WARNING]
> What there was before **is lost once the restored server starts**. Add `--backup-first`, or mark
> the box in the interface, to make a backup of it first.

- **Another game version or loader:** it changes the game, so you have to type the version, in a
  terminal or with `--confirm VERSION`. `--yes` is not enough.
- **Minecraft does not start after it:** nothing is undone by itself. What there was stays set
  aside, and `mcsctl status` says where, until Minecraft runs or the server is deleted. If no
  readable backup has it, a later restore, update, `upgrade` or `delete-server` names its folder
  before deleting it.
- **A power cut:** the service finishes or cleans up the restore when it starts.

## Disk space

A backup never fills the disk. It needs free the size of its file, 64 MiB, and a reserve of 5% of the
disk (at least 1 GiB). If there is not enough, nothing starts and the message says how much is
missing, and if deleting old temporary backups would be enough.

<details>
<summary>How it is counted</summary>

- The size of a backup is estimated from how much the last one compressed, plus 10%. The first one
  counts the whole size of the server.
- A backup that grows past that and reaches the reserve stops and its file is removed. The next
  one counts the whole size.
- A restore needs the size of what it extracts, with the same margin and reserve, on the disk of the
  server; with `--backup-first`, also the room of that backup.
- An update needs room to put its backup back too. Only that may use the reserve, down to 64 MiB free.
- If the backup before an update or a restore comes out larger than estimated and leaves no room to
  go on, nothing changes, Minecraft runs again and that backup stays.

</details>

## Use another folder

Only for a folder that you chose yourself: Minecraft, its mods and everyone in the `minecraft` group can
change `backups.dir`, so do not do this just because a message names a folder.

The folder must exist, belong to `minecraft`, and nobody else may write in it:

```bash
sudo install -d -o minecraft -g minecraft -m 0750 /mnt/backups
sudo systemctl edit mcsctl
```

Let the service write there, in the editor that opens:

```ini
[Service]
ReadWritePaths=-/mnt/backups
```

Then run `sudo systemctl restart mcsctl`, and set `backups.dir` with `mcsctl config edit`. It is not
in the Settings tab.

Each folder above it must belong to root or `minecraft`, and nobody else may write in it unless it is
sticky: what is restored from there runs as `minecraft`. Everyone in the `minecraft` group can read
the backups, with all that the server has.

The first backup leaves a `.mcsctl-backups` file there. If it is missing later, no backup is made: the
disk may not be mounted, and the backups would fill the main one.
