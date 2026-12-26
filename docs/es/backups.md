# Backups

[English](../backups.md) · [Volver al README](../../README.es.md)

Un backup es toda la carpeta del servidor en un `.tar.gz`, menos `logs/`, `crash-reports/` y
`.mcsctl/`. Se hace con Minecraft en marcha, y se comprueba después de escribirlo. Un enlace a un sitio
fuera de la carpeta del servidor lo impide: un backup no puede guardar lo que hay allí.

[Durante un mantenimiento](players.md#mantenimiento) lleva tu whitelist de verdad, y restaurar deja el servidor cerrado.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../images/backups.es.dark.svg">
  <img src="../images/backups.es.light.svg" alt="La pestaña Backups: backups temporales y permanentes">
</picture>

```bash
mcsctl backup create                       # uno que solo borras tú
mcsctl backup create --name "Antes de la boda"
mcsctl backup list                         # primero el más nuevo; --json para scripts
mcsctl backup restore ID --backup-first
mcsctl backup keep ID                      # hace permanente uno temporal
mcsctl backup rename ID "Antes de la boda" # --clear le quita el nombre
mcsctl backup delete ID --yes
```

El ID es la fecha y hora UTC y cinco letras, como `20261216-093000-K3QZP`. Un nombre tiene hasta 60
caracteres, y no hace permanente un backup temporal.

## Cuáles se guardan

| Tipo | Cuándo se hace | Se guarda |
|---|---|---|
| `automatic` | cada `backups.every` (24h), o con `backup create --temp` | temporal |
| `before-restore` | antes de restaurar, con `--backup-first` | temporal |
| `before-change` | antes de actualizar o de cambiar la versión o los mods | temporal |
| `manual` | con `backup create` | hasta que lo borres |
| `before-delete` | antes de `delete-server` | hasta que lo borres |

De todos los temporales juntos, se guardan los `backups.keep` (3) más nuevos. Los antiguos solo se
borran cuando un backup nuevo va bien, y nunca el último válido ni el que se está restaurando. No se
borra ninguno mientras no se pueda leer `config.toml`.

## Backups automáticos

Solo se hacen con Minecraft en marcha. Si la máquina estaba apagada, se hace uno cuando vuelve, no uno
por cada vez perdida. El que falla se intenta otra vez una hora después, o tras `backups.every` si es
menos, y `mcsctl status` dice por qué falló.

Si alguien está jugando, se le avisa `backups.warn_players` (30s) antes. Con
`backups.stop_server = true`, en cambio, se para Minecraft para el backup, con avisos a los 5 minutos,
1 minuto y 10 segundos.

Para elegir tú la hora, pon `backups.every = "0s"` y usa cron:

```cron
0 4 * * * mcsctl backup create --temp --now
```

`--now` no espera a los jugadores; sin él, Ctrl+C lo cancela mientras espera.

## Restaurar

Restaurar para Minecraft, pone el backup en su sitio y vuelve a arrancar Minecraft, aunque estuviera
parado. `logs/`, `crash-reports/` y `.mcsctl/` se quedan como están.

> [!WARNING]
> Lo que había antes **se pierde cuando arranca el servidor restaurado**. Añade `--backup-first`, o
> marca la casilla en la interfaz, para hacer antes un backup de ello.

- **Otra versión del juego u otro loader:** cambia el juego, así que tienes que teclear la versión, en
  una terminal o con `--confirm VERSIÓN`. `--yes` no basta.
- **Minecraft no arranca después:** nada se deshace solo. Lo que había queda apartado, y
  `mcsctl status` dice dónde, hasta que Minecraft funcione o se borre el servidor. Si no está en ningún
  backup que se pueda leer, otra restauración, una actualización, `upgrade` o `delete-server` dicen
  cuál es su carpeta antes de borrarla.
- **Un corte de luz:** el servicio termina o limpia la restauración cuando arranca.

## Espacio en disco

Un backup nunca llena el disco. Necesita libres el tamaño de su fichero, 64 MiB y una reserva del 5 %
del disco (al menos 1 GiB). Si no hay bastante, no empieza nada, y el mensaje dice cuánto falta y si
bastaría con borrar backups temporales antiguos.

<details>
<summary>Cómo se cuenta</summary>

- El tamaño de un backup se estima por lo que comprimió el último, más un 10 %. El primero cuenta todo
  el tamaño del servidor.
- Un backup que crece más de lo previsto y llega a la reserva se detiene, y su fichero se borra. El
  siguiente cuenta todo el tamaño.
- Restaurar necesita el tamaño de lo que extrae, con el mismo margen y la misma reserva, en el disco del
  servidor; con `--backup-first`, también el sitio de ese backup.
- Una actualización necesita además sitio para devolver su backup. Solo eso puede usar la reserva,
  hasta dejar 64 MiB libres.
- Si el backup previo a una actualización o a una restauración ocupa más de lo estimado y no deja sitio
  para seguir, no cambia nada, Minecraft vuelve a funcionar y ese backup se queda.

</details>

## Usar otra carpeta

Solo para una carpeta que hayas elegido tú: Minecraft, sus mods y todo el grupo `minecraft` pueden cambiar
`backups.dir`, así que no lo hagas solo porque un mensaje nombre una carpeta.

La carpeta tiene que existir y ser de `minecraft`, y nadie más puede escribir en ella:

```bash
sudo install -d -o minecraft -g minecraft -m 0750 /mnt/backups
sudo systemctl edit mcsctl
```

En el editor que se abre, deja que el servicio escriba ahí:

```ini
[Service]
ReadWritePaths=-/mnt/backups
```

Luego ejecuta `sudo systemctl restart mcsctl`, y pon `backups.dir` con `mcsctl config edit`. No está en
la pestaña Ajustes.

Cada carpeta por encima tiene que ser de root o de `minecraft`, y nadie más puede escribir en ella salvo
que tenga el sticky bit: lo que se restaura de ahí se ejecuta como `minecraft`. Todo el grupo
`minecraft` puede leer los backups, con todo lo que tiene el servidor.

El primer backup deja ahí un fichero `.mcsctl-backups`. Si más tarde falta, no se hace ningún backup:
puede que el disco no esté montado, y los backups llenarían el principal.
