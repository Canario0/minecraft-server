<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/logo.dark.svg">
  <img src="docs/images/logo.light.svg" alt="mcsctl" width="300">
</picture>

**A simple CLI to manage your Minecraft server.**

[![Release](https://img.shields.io/github/v/release/Canario0/minecraft-server?color=2f7a1c)](https://github.com/Canario0/minecraft-server/releases/latest)
[![CI](https://github.com/Canario0/minecraft-server/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/Canario0/minecraft-server/actions/workflows/ci.yml)
[![License: GPL-3.0-only](https://img.shields.io/badge/license-GPL--3.0--only-2f7a1c)](LICENSE)

**English** · [Español](README.es.md)

</div>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/summary.en.dark.svg">
  <img src="docs/images/summary.en.light.svg" alt="The Summary tab: the server is running, with its players, memory, backups, updates and mods">
</picture>

`mcsctl` installs a Minecraft Java server (Fabric, Paper or Vanilla) on Debian or Ubuntu and
looks after it. Use it from the command line, or type `mcsctl` and do everything in the terminal
interface.

- **Create a server in minutes.** Choose the type, version and memory; it does the rest.
- **Add and update mods.** Search Modrinth, or bring your own jars.
- **Back up and restore.** Automatic backups while people play.
- **Update with a way back.** If the server does not start after an update, its backup is put back.
- **Leave it running.** It is a systemd service, and warns the players before a stop.
- **In English and Spanish.**

## Install

You need Debian 13+ or Ubuntu 24.04+, on amd64 or arm64.

```bash
curl -fsSL https://raw.githubusercontent.com/Canario0/minecraft-server/main/scripts/install.sh | sh
sudo usermod -aG minecraft $USER   # then log in again
mcsctl
```

The last command opens the setup of your server. Players connect on TCP port 25565: open it on
your firewall. [More about installing](docs/install.md).

## Everyday commands

```bash
mcsctl status                     # how the server is
mcsctl players whitelist add Ana  # let a player in
mcsctl cmd "time set day"         # send a command to Minecraft
mcsctl mods add lithium           # add a mod, and those it needs
mcsctl backup create              # back up now
mcsctl updates apply              # update the mods and the loader
```

## A look inside

**Mods:** mark what you want, see the plan, and apply it with one restart.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/mods.en.dark.svg">
  <img src="docs/images/mods.en.light.svg" alt="The Mods tab, with an update and a mod to enable marked but not applied">
</picture>

<details>
<summary><b>Console</b> and <b>Backups</b></summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/console.en.dark.svg">
  <img src="docs/images/console.en.light.svg" alt="The Console tab: the live log and a line to write commands">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/backups.en.dark.svg">
  <img src="docs/images/backups.en.light.svg" alt="The Backups tab: temporary and permanent backups">
</picture>

</details>

## Documentation

| | |
|---|---|
| [Install](docs/install.md) | install, update and remove mcsctl |
| [Commands](docs/commands.md) | set up, start, stop and delete the server |
| [Interface](docs/interface.md) | tabs, keys and the console |
| [Players](docs/players.md) | the whitelist, administrators, bans and maintenance |
| [Mods and updates](docs/mods.md) | mods, updates and changing the game version |
| [Backups](docs/backups.md) | make, keep and restore them |
| [Settings](docs/settings.md) | every setting and its default |
| [Development](docs/development.md) | build and test mcsctl |

mcsctl is in development (`0.x`) and follows [semantic versioning](https://semver.org).

## License

[GPL-3.0-only](LICENSE) © 2026 Canario0. Not affiliated with Mojang or Microsoft.
