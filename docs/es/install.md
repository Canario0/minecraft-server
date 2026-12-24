# Instalación

[English](../install.md) · [Volver al README](../../README.es.md)

## Requisitos

- Debian 13 o posterior, o Ubuntu 24.04 o posterior, con systemd.
- amd64 o arm64.
- Java 25 o posterior. Si no hay, apt instala `openjdk-25-jre-headless` con el paquete.

## Instalar la última versión

```bash
curl -fsSL https://raw.githubusercontent.com/Canario0/minecraft-server/main/scripts/install.sh | sh
sudo usermod -aG minecraft $USER
```

[install.sh](../../scripts/install.sh) descarga el paquete, comprueba su suma y lo instala con apt.
Quien está en el grupo `minecraft` puede usar todos los comandos. Vuelve a iniciar sesión para que el
grupo se aplique; hasta entonces, `mcsctl` usa `sg` para obtenerlo por su cuenta.

Escribe `mcsctl` para crear el servidor, o usa [`mcsctl setup`](commands.md#crear-el-servidor).
Los jugadores se conectan por TCP 25565: ábrelo en tu cortafuegos.

### A mano

Descarga el paquete para tu máquina y `checksums.txt` de las
[releases](https://github.com/Canario0/minecraft-server/releases/latest), y:

```bash
sha256sum -c --ignore-missing checksums.txt
sudo apt install ./mcsctl_<version>_linux_<arch>.deb
```

## Dónde está cada cosa

| Ruta | Qué tiene |
|---|---|
| `/var/lib/mcsctl/minecraft` | el servidor: mundo, mods y logs |
| `/var/lib/mcsctl/backups` | los backups |
| `/etc/mcsctl/config.toml` | los ajustes de mcsctl |

El servicio `mcsctl` funciona con el usuario `minecraft`, sin acceso de root. El paquete también
instala el autocompletado para bash, zsh y fish; bash necesita el paquete `bash-completion`.

## Actualizar mcsctl

Ejecuta otra vez `install.sh`, o instala a mano el paquete nuevo. La versión nueva toma el relevo de
la que está en marcha y no se desconecta a nadie. Si Minecraft está arrancando o parando, lo hace en
cuanto puede, y `mcsctl status` dice cómo va.

## Quitar mcsctl

| Comando | Qué hace |
|---|---|
| `sudo apt remove mcsctl` | para el servicio y Minecraft, y conserva todo lo demás |
| `sudo apt purge mcsctl` | además, borra los ajustes de mcsctl |

Ninguno borra el servidor, el mundo, los backups ni el usuario `minecraft`. Para borrar el servidor,
mira [Borrar el servidor](commands.md#borrar-el-servidor).
