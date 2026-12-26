<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/logo.dark.svg">
  <img src="docs/images/logo.light.svg" alt="mcsctl" width="300">
</picture>

**Una CLI sencilla para gestionar tu servidor de Minecraft.**

[![Release](https://img.shields.io/github/v/release/Canario0/minecraft-server?color=2f7a1c)](https://github.com/Canario0/minecraft-server/releases/latest)
[![CI](https://github.com/Canario0/minecraft-server/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/Canario0/minecraft-server/actions/workflows/ci.yml)
[![License: GPL-3.0-only](https://img.shields.io/badge/license-GPL--3.0--only-2f7a1c)](LICENSE)

[English](README.md) · **Español**

</div>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/summary.es.dark.svg">
  <img src="docs/images/summary.es.light.svg" alt="La pestaña Resumen: el servidor en marcha, con sus jugadores, memoria, backups, actualizaciones y mods">
</picture>

`mcsctl` instala un servidor de Minecraft Java (Fabric, Paper o Vanilla) en Debian o Ubuntu y
cuida de él. Úsalo desde la línea de comandos, o escribe `mcsctl` y hazlo todo en la interfaz de
terminal.

- **Crea un servidor en minutos.** Elige el tipo, la versión y la memoria; del resto se encarga él.
- **Añade y actualiza mods.** Búscalos en Modrinth o usa tus propios jars.
- **Haz backups y restáuralos.** Automáticos, mientras la gente juega.
- **Actualiza con vuelta atrás.** Si el servidor no arranca tras una actualización, se devuelve su backup.
- **Déjalo funcionando.** Es un servicio de systemd, y avisa a los jugadores antes de parar.
- **En español y en inglés.**

## Instalación

Necesitas Debian 13+ o Ubuntu 24.04+, en amd64 o arm64.

```bash
curl -fsSL https://raw.githubusercontent.com/Canario0/minecraft-server/main/scripts/install.sh | sh
sudo usermod -aG minecraft $USER   # después, vuelve a iniciar sesión
mcsctl
```

El último comando abre la creación de tu servidor. Los jugadores se conectan por el puerto TCP
25565: ábrelo en tu cortafuegos. [Más sobre la instalación](docs/es/install.md).

## Comandos del día a día

```bash
mcsctl status                     # cómo está el servidor
mcsctl players whitelist add Ana  # deja entrar a un jugador
mcsctl cmd "time set day"         # envía un comando a Minecraft
mcsctl mods add lithium           # añade un mod, y los que necesita
mcsctl backup create              # hace un backup ahora
mcsctl updates apply              # actualiza los mods y el loader
```

## Por dentro

**Mods:** marca lo que quieras, mira el plan y aplícalo con un solo reinicio.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/mods.es.dark.svg">
  <img src="docs/images/mods.es.light.svg" alt="La pestaña Mods, con una actualización y un mod por activar marcados sin aplicar">
</picture>

<details>
<summary><b>Consola</b> y <b>Backups</b></summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/console.es.dark.svg">
  <img src="docs/images/console.es.light.svg" alt="La pestaña Consola: el log en vivo y una línea para escribir comandos">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/backups.es.dark.svg">
  <img src="docs/images/backups.es.light.svg" alt="La pestaña Backups: backups temporales y permanentes">
</picture>

</details>

## Documentación

| | |
|---|---|
| [Instalación](docs/es/install.md) | instalar, actualizar y quitar mcsctl |
| [Comandos](docs/es/commands.md) | crear, arrancar, parar y borrar el servidor |
| [Interfaz](docs/es/interface.md) | pestañas, teclas y la consola |
| [Jugadores](docs/es/players.md) | la whitelist, los administradores, los baneos y el mantenimiento |
| [Mods y actualizaciones](docs/es/mods.md) | mods, actualizaciones y cambio de versión del juego |
| [Backups](docs/es/backups.md) | hacerlos, guardarlos y restaurarlos |
| [Ajustes](docs/es/settings.md) | todos los ajustes y su valor por defecto |
| [Desarrollo](docs/development.md) (en inglés) | compilar y probar mcsctl |

mcsctl está en desarrollo (`0.x`) y sigue el [versionado semántico](https://semver.org/lang/es/).

## Licencia

[GPL-3.0-only](LICENSE) © 2026 Canario0. Sin relación con Mojang ni Microsoft.
