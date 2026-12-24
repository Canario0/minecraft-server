# Development

[Back to the README](../README.md)

You need git and the version of Go in [go.mod](../go.mod). Those marked with * need Docker.

| Command | What it does |
|---|---|
| `make build` | builds `./mcsctl` |
| `make test` | the tests, with the race detector |
| `make fuzz` | new inputs for what reads the files and answers of others |
| `make test-linux` * | the tests in a Linux container, as a normal user and as root |
| `make deb` | the packages for amd64 and arm64, in `dist/` |
| `make deb-check` * | the scripts of the package, in a Debian container |
| `make e2e` * | a real server of each type under a real systemd, in a container |
| `make e2e-package` * | the package installed, upgraded and purged in Debian and Ubuntu |
| `make screenshots` | the pictures of the interface, in `docs/images` |

`make deb` runs [GoReleaser](https://goreleaser.com) with `go run`; the first time takes about a
minute. `make e2e` and `make e2e-package` need the network and accept the Minecraft EULA for their
test servers. They remove their containers and images; `docker builder prune` removes the build cache.

`make screenshots` draws the real interface with example data. Run it when the interface changes, and
commit the result. How the interface has to behave is in [TUI controls](tui-controls.md).

The manual is in `docs/`, and in Spanish in `docs/es/`: change both.

## Install a build of your own

Put it next to the old one and rename it, so that the running one is never half written:

```bash
sudo install -m 755 ./mcsctl /usr/bin/mcsctl.new
sudo mv /usr/bin/mcsctl.new /usr/bin/mcsctl
sudo systemctl reload mcsctl
```

The new version takes over and nobody is disconnected. If it cannot, the old one keeps running and
`mcsctl status` says why.

## Try it on macOS

The service also runs on macOS, in a terminal, for development only. Use the same variables for every
command:

```bash
export MCSCTL_SERVER_DIR=~/mc/server MCSCTL_CONFIG=~/mc/config.toml \
       MCSCTL_STATE_DIR=~/mc/state MCSCTL_SOCKET=~/mc/mcsctl.sock
mkdir -p ~/mc/state
./mcsctl serve &                         # needs the Java version the game asks for
./mcsctl setup --accept-eula --memory 2G
./mcsctl
kill %1                                  # ends the service; Minecraft saves and stops
```
