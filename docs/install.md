# Install

[Español](es/install.md) · [Back to the README](../README.md)

## Requirements

- Debian 13 or newer, or Ubuntu 24.04 or newer, with systemd.
- amd64 or arm64.
- Java 25 or newer. If there is none, apt installs `openjdk-25-jre-headless` with the package.

## Install the last release

```bash
curl -fsSL https://raw.githubusercontent.com/Canario0/minecraft-server/main/scripts/install.sh | sh
sudo usermod -aG minecraft $USER
```

[install.sh](../scripts/install.sh) downloads the package, checks its checksum and installs it with
apt. People in the `minecraft` group can use every command. Log in again for the group to apply;
until then, `mcsctl` uses `sg` to get it by itself.

Type `mcsctl` to create the server, or use [`mcsctl setup`](commands.md#create-the-server).
Players connect on TCP 25565: open it on your firewall.

### By hand

Download the package for your machine and `checksums.txt` from the
[releases](https://github.com/Canario0/minecraft-server/releases/latest), and:

```bash
sha256sum -c --ignore-missing checksums.txt
sudo apt install ./mcsctl_<version>_linux_<arch>.deb
```

## Where things are

| Path | What it has |
|---|---|
| `/var/lib/mcsctl/minecraft` | the server: world, mods and logs |
| `/var/lib/mcsctl/backups` | the backups |
| `/etc/mcsctl/config.toml` | the settings of mcsctl |

The service `mcsctl` runs as the user `minecraft`, without root access. The package also installs
completion for bash, zsh and fish; bash needs the package `bash-completion`.

## Update mcsctl

Run `install.sh` again, or install the newer package by hand. The new version takes over from the
running one and nobody is disconnected. If Minecraft is starting or stopping, it takes over as soon
as it can, and `mcsctl status` says how it goes.

## Remove mcsctl

| Command | What it does |
|---|---|
| `sudo apt remove mcsctl` | stops the service and Minecraft, and keeps everything else |
| `sudo apt purge mcsctl` | also removes the settings of mcsctl |

Neither deletes the server, the world, the backups or the user `minecraft`. To delete the server,
see [Delete the server](commands.md#delete-the-server).
