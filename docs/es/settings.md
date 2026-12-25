# Ajustes

[English](../settings.md) · [Volver al README](../../README.es.md)

Cámbialos en la pestaña Ajustes, o con:

```bash
mcsctl config get                  # todos, con sus claves
mcsctl config set max-players 10
mcsctl config edit                 # config.toml en tu editor
mcsctl config edit --properties    # server.properties
```

`config set` y `config edit` guardan al momento; en la pestaña, un cambio espera a **Guardar**. Los
marcados con ↻ se aplican cuando Minecraft vuelve a arrancar (`mcsctl restart`); hasta entonces lo dicen
la pestaña y `config get`. Lo que se cambia fuera de mcsctl, en el juego o a mano, también se conserva.

## Servidor

| Clave | En la pestaña | Por defecto | Valores |
|---|---|---|---|
| `server.memory` ↻ | Memoria | la de la máquina o su contenedor menos 2 GB, al menos 1 GB | como `512M` o `6G`, como mucho lo que tiene la máquina |
| `server.stop_timeout` | Espera antes de ofrecer forzar | `1m` | como mucho `1h` |
| `server.warn_players` | Avisar a los jugadores antes de parar | `10s` | `0s` no avisa |
| `logs.keep_days` | Días que se guardan los logs antiguos | `14` | de 0 a 3650; `0` los guarda todos |

## Backups

| Clave | En la pestaña | Por defecto | Valores |
|---|---|---|---|
| `backups.every` | Hacer un backup cada | `24h` | `0s` desactiva los automáticos |
| `backups.keep` | Backups temporales que se guardan | `3` | de 1 a 100 |
| `backups.warn_players` | Avisar a los jugadores antes de un backup | `30s` | `0s` no avisa |
| `backups.stop_server` | Parar el servidor en los automáticos | `false` | `true` o `false` |
| `backups.dir` | no está | `/var/lib/mcsctl/backups` | mira [Usar otra carpeta](backups.md#usar-otra-carpeta) |

## Actualizaciones

| Clave | En la pestaña | Por defecto | Valores |
|---|---|---|---|
| `updates.auto_mods` | Actualizar mods y loader solos | `false` | `true` o `false` |
| `updates.check_every` | Buscar actualizaciones cada | `12h` | al menos `1h`; `0s` no busca solo |
| `updates.window` | Horas para actualizar solos | `04:00-06:00` | `HH:MM-HH:MM`, hora local; puede cruzar la medianoche |
| `updates.start_timeout` | Deshacer actualización si no arranca en | `30m` | de `1m` a `24h` |

Si un `config.toml` antiguo tiene menos de `1h` en `updates.check_every`, se usa `1h` y `mcsctl status` lo
dice.

## Minecraft

| Clave | En la pestaña | Por defecto | Valores |
|---|---|---|---|
| `max-players` ↻ | Jugadores máximos | `20` | de 1 a 1000 |
| `white-list` ↻ | Solo con invitación (whitelist) | `true` después de `setup`, salvo con `--no-whitelist` | `true` o `false` |
| `motd` ↻ | Mensaje de la lista de servidores | `A Minecraft Server` | una línea, como mucho 120 caracteres |
| `difficulty` ↻ | Dificultad | `easy` | `peaceful`, `easy`, `normal`, `hard` |
| `gamemode` ↻ | Modo de juego | `survival` | `survival`, `creative`, `adventure`, `spectator` |
| `server-port` ↻ | Puerto | `25565` | de 1024 a 65535 |
| `online-mode` ↻ | Comprobar cuentas con Mojang (online-mode) | `true` | `true` o `false` |
| `view-distance` ↻ | Distancia de visión (chunks) | `10` | de 3 a 32 |
| `simulation-distance` ↻ | Distancia de simulación (chunks) | `10` | de 3 a 32 |

> [!WARNING]
> Sin `online-mode`, cualquiera puede entrar con el nombre de otra persona.

Al poner `white-list`, los administradores también se añaden a la [whitelist](players.md#la-whitelist).

Si `server.properties` no tiene la línea `white-list`, la pestaña muestra `false`, pero Minecraft toma el
valor por defecto de su versión (`true` desde 26.4) y lo escribe en su siguiente arranque.

## Interfaz

| Clave | En la pestaña | Por defecto | Valores |
|---|---|---|---|
| `ui.language` | Idioma | `auto` | `auto`, `en`, `es` |
| `ui.mouse` | Ratón | `true` | `true` o `false` |
