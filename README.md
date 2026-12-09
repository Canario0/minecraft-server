# minecraft-server

Install and run a Fabric Minecraft Java server on Debian or Ubuntu with systemd, plus two
small console tools.

## Install

```bash
git clone <this repo> && cd minecraft-server
sudo ./install.sh --accept-eula
```

| Option | Default |
|---|---|
| `--version V` | Newest stable game version that Fabric and every mod support |
| `--heap SIZE` | Total RAM minus 2 GB (at least `1G`) |
| `--mods "a b c"` | `fabric-api lithium ferrite-core easyauth skinrestorer essential-commands` (Modrinth slugs) |
| `--no-defaults` | Skip the baseline settings below |

The script installs the Java version the game needs, creates a `minecraft` user, downloads
the Fabric launcher and the mods (each checked against its Modrinth SHA-512), installs the
units and the CLI, starts the server once to generate its configs, then applies:

- `server.properties`: whitelist on and enforced, no RCON or query, online players hidden
  from the server list, `op-permission-level=2`.
- EasyAuth: premium players log in automatically; non-premium players need a password
  created by an admin; a non-premium client cannot use a premium player's name.
- Essential Commands: only `/tpa` and its companions are enabled.

It checks every mod before downloading anything, so a mod without a build for the chosen
version stops the install before it changes the system.

## CLI

```bash
mc list                       # send a console command, print its output
mc whitelist add <name>
mc-update check               # show available mod / loader / game updates
mc-update apply               # mods only, with confirmation
mc-update apply --loader      # mods + Fabric loader
mc-update apply --patch       # mods + loader + game patch (e.g. 26.3 -> 26.3.1)
mc-update check 26.4          # can all mods move to 26.4 yet?
```

`mc-update apply` backs up the whole server to `/opt/minecraft-backups` (keeps 3), swaps the
files, starts the server and rolls back by itself if it does not reach `Done`. Root only
runs `systemctl` and `journalctl`; downloads and file changes run as `minecraft`.

## systemd

| Unit | What it does |
|---|---|
| `minecraft.service` | Runs the server as `minecraft`, sandboxed (`ProtectSystem=strict`, only `/opt/minecraft` writable) |
| `minecraft.socket` | FIFO at `/run/minecraft.stdin` wired to the server's stdin; `mc` writes to it |
| `minecraft.service.d/console.conf` | Connects the FIFO, sends output to the journal, treats exit 143 (SIGTERM) as a clean stop |

Java heap: `MC_HEAP` in `/etc/default/minecraft` (for example `MC_HEAP=4G`), then
`systemctl restart minecraft`.

Players connect on TCP 25565; open it on your firewall.
