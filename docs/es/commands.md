# Comandos

[English](../commands.md) · [Volver al README](../../README.es.md)

`mcsctl` a secas abre la [interfaz](interface.md). `mcsctl help COMANDO` explica cualquier comando.

| Comando | Qué hace |
|---|---|
| `mcsctl setup` | [crea el servidor](#crear-el-servidor) |
| `mcsctl status` | dice cómo está; sale con 0 si está en marcha, 3 si no, 4 si ha fallado |
| `mcsctl start`, `stop`, `restart` | lo [arrancan y paran](#arrancar-y-parar) |
| `mcsctl console` | abre la interfaz en la Consola |
| `mcsctl cmd "COMANDO"` | envía un comando y enseña lo que Minecraft dice justo después |
| `mcsctl logs` | [enseña el log](#logs) |
| `mcsctl config` | enseña y cambia los [ajustes](settings.md) |
| `mcsctl players` | enseña y cambia los [jugadores](players.md): whitelist, administradores y baneos |
| `mcsctl maintenance on`, `off` | cierra el servidor a todos menos a los administradores, [por mantenimiento](players.md#mantenimiento), y lo vuelve a abrir |
| `mcsctl mods` | enseña y cambia los [mods](mods.md) |
| `mcsctl updates`, `upgrade` | [actualizaciones](mods.md#actualizaciones) y [versión del juego](mods.md#cambiar-la-versión-del-juego) |
| `mcsctl backup` | hace y restaura [backups](backups.md) |
| `mcsctl delete-server` | [borra el servidor](#borrar-el-servidor), después de un backup |

El servicio hace una sola cosa a la vez. Lo que se pida mientras tanto se rechaza, y dice más o menos
cuándo acabará si puede saberlo.

## Crear el servidor

`mcsctl setup` sin opciones lo pregunta todo, paso a paso. Con opciones no pregunta, y necesita
`--accept-eula`: con ella aceptas la [EULA de Minecraft](https://aka.ms/MinecraftEULA).

```bash
mcsctl setup --accept-eula      # Fabric, con el Minecraft más nuevo
mcsctl setup --accept-eula --loader paper --version 26.3 --memory 4G --admin Ana
```

| Opción | Por defecto |
|---|---|
| `--loader TIPO` | `fabric`, para mods. También `paper`, para plugins (solo builds marcadas `STABLE`), y `vanilla`, el juego tal cual. No se puede cambiar una vez que existe el mundo |
| `--version V` | el Minecraft estable más nuevo que tiene el tipo |
| `--memory TAMAÑO` | la memoria de Java (heap), como `512M` o `6G`: la de la máquina o su contenedor menos 2 GB, y al menos 1 GB |
| `--mods NOMBRES` | ninguno: mods o plugins de Modrinth que instalar antes del primer arranque, como `lithium,ferrite-core` |
| `--admin JUGADOR` | nadie: el jugador que será administrador (op) |
| `--no-whitelist` | con whitelist: solo entra quien está en ella. Sin ella, entra cualquiera que tenga la dirección |
| `--hardcore` | no: quien muere solo puede mirar. Se fija al crear el mundo |
| `--unstable` | no: también snapshots, pre-releases, release candidates y las builds beta de Paper |
| `--backups-every TIEMPO` | lo que diga `config.toml`, o `24h`; `0s` desactiva los backups automáticos |
| `--backups-keep NÚMERO` | lo que diga `config.toml`, o `3`: backups temporales que se guardan, de 1 a 100 |
| `--recover` | no: se queda con el servidor que hay, al que le faltan los ajustes de mcsctl, y solo los escribe. Admite solo `--memory`, y no necesita `--accept-eula` |

`/var/lib/mcsctl/minecraft` tiene que estar vacío, salvo con `--recover`.

## Arrancar y parar

`stop` guarda antes el mundo. Si alguien está jugando, se le avisa en el juego y tiene 10 segundos
(`server.warn_players`), y Ctrl+C lo cancela durante esa cuenta atrás. Después, Ctrl+C solo sale y la
parada sigue. `restart` hace lo mismo. Con `--now` se avisa a los jugadores, pero no se espera a nadie.

Después de un `stop`, Minecraft sigue parado hasta que alguien lo arranque o la máquina se reinicie.

> [!WARNING]
> `mcsctl stop --force` cierra Minecraft al momento **sin guardar el mundo**: se pierde lo ocurrido
> desde la última vez que se guardó. Prueba antes un `stop` normal. Pregunta antes de hacerlo, salvo
> con `--yes`.

También funciona durante otra operación, y Minecraft se queda parado. Si la operación aún no ha empezado a
cambiar archivos, se cancela y no cambia nada. Si ya ha empezado, un cambio de mods se queda con los nuevos,
sin comprobar que Minecraft arranque con ellos; una actualización o un cambio de versión devuelve su backup;
una restauración termina.

Al final, una parada forzada dice si se ha forzado Minecraft, si ya había parado o si aún no se sabe;
en ese caso, mira `mcsctl status`.

Cuando para el propio servicio, como al apagar la máquina, da a Minecraft al menos 5 minutos para
guardar el mundo, o `server.stop_timeout` si es más. Nada se fuerza solo.

## Logs

```bash
mcsctl logs                              # las últimas 50 líneas
mcsctl logs -n 200 -f                    # las últimas 200, y luego las nuevas hasta Ctrl+C
mcsctl logs --level warn --grep joined   # solo algunas líneas
```

Minecraft los guarda en `/var/lib/mcsctl/minecraft/logs`. Una vez al día el servicio borra los
antiguos (`*.log.gz`) pasados `logs.keep_days`, y nunca toca `latest.log`.

## Borrar el servidor

```bash
mcsctl delete-server                        # te pide teclear la palabra confirmar
mcsctl delete-server --confirm confirmar    # lo mismo sin una terminal
```

Avisa a los jugadores, para Minecraft y hace un backup permanente; si no se puede hacer, no se borra
nada. Luego borra el mundo, los mods y los ajustes de Minecraft, y `mcsctl` vuelve a ofrecer crear un
servidor. Solo borra un servidor creado por mcsctl.

Conserva los backups, `config.toml` (un nuevo `setup` escribe en él lo que elijas) y los logs, que van a
`/var/lib/mcsctl/minecraft.logs-FECHA`. Se quedan ahí aunque el borrado se deshaga.

<details>
<summary>Si borras las carpetas a mano</summary>

No hace falta. Si se borra `/var/lib/mcsctl/minecraft` con Minecraft en marcha, el servicio vuelve a
crearla cuando Minecraft para. Lo que Minecraft escribió al parar va a
`/var/lib/mcsctl/minecraft.written-after-removal-FECHA`, que puedes borrar.

Si se borra todo `/var/lib/mcsctl`, el servicio tiene que arrancar otra vez para poder escribir ahí. Lo
hace solo cuando Minecraft no está en marcha; si lo está, `mcsctl status` dice que ejecutes
`sudo systemctl restart mcsctl`.

</details>
