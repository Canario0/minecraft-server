# Jugadores

[English](../players.md) · [Volver al README](../../README.es.md)

Cámbialos en la pestaña Jugadores, o con [comandos](#comandos).

## La pestaña Jugadores

Ábrela con `mcsctl` y la tecla 3. Enseña cómo está la whitelist, quién está jugando, quién está en la
whitelist, los administradores con su [nivel](#niveles) y los baneados.

1. Elige a alguien y pulsa Enter: se abre lo que puedes hacer con esa persona. **Añadir…** es para quien no está en la lista.
2. Lo que eliges solo queda marcado, en amarillo. No se hace nada hasta que pulsas **Aplicar…**.
3. **Aplicar…** enseña todos los cambios, y dice si hay que reiniciar Minecraft. Se hacen cuando confirmas.

Lo que falla sigue marcado, y la pestaña dice por qué: pulsa **Aplicar…** otra vez cuando esté resuelto, o
**Descartar…**. Las marcas se pierden si sales de la interfaz; pregunta antes.

**Expulsar…** no se marca: desconecta a esa persona en cuanto confirmas. Solo sale para quien está jugando.

## La whitelist

Con ella puesta, solo entran quienes están en ella y los administradores. Con ella quitada, entra cualquiera
que no esté baneado. Entonces la lista no dice quién está en la whitelist y la pestaña no la cambia, pero
puedes seguir haciendo administradores y baneando.

Ponla o quítala en la pestaña Ajustes, con **Solo con invitación (whitelist)**, o con
`mcsctl config set white-list true` (o `false`); se aplica cuando Minecraft vuelve a arrancar. Al ponerla
así, los administradores también se añaden a la whitelist, justo antes de ese arranque.

Si alguien que está jugando se quedaría fuera, la pestaña dice quién y pregunta antes de guardar, y
`config set` dice quién después de guardar. Editar `server.properties` en un editor no pregunta ni lo dice.

Para hacerlo al momento, usa `mcsctl cmd "whitelist on"` o `"whitelist off"`. Eso no añade a los
administradores: pueden entrar, pero Minecraft puede desconectarlos cuando la whitelist cambie.

## Comandos

| Comando | Qué hace |
|---|---|
| `mcsctl players` | enseña la whitelist, los administradores, los baneados y quién está jugando; `--json` para programas |
| `mcsctl players whitelist add NOMBRES` | añade a la whitelist |
| `mcsctl players whitelist remove NOMBRES` | quita de ella |
| `mcsctl players op NOMBRES` | hace administradores; `--level 1` a `4` elige [el nivel](#niveles) |
| `mcsctl players deop NOMBRES` | dejan de ser administradores |
| `mcsctl players kick NOMBRES` | los expulsa de la partida; `--reason "TEXTO"` dice por qué |
| `mcsctl players ban NOMBRES` | los expulsa y no los deja volver a entrar; también con `--reason` |
| `mcsctl players pardon NOMBRES` | deja entrar otra vez a los baneados |

`NOMBRES` es uno o varios, separados por espacios o comas: `Ana Luis` o `Ana,Luis`.

Cada cambio se hace al momento. Si falla para alguien, dice para quién, y los demás se hacen. `ban`
pregunta antes de hacerlo, salvo con `--yes`.

`--offline`, en todos menos `kick`, es para [servidores sin cuentas de Mojang](#sin-cuentas-de-mojang).

Con la whitelist quitada, la lista enseña también hasta 50 jugadores que el servidor conoce.

Los nombres que no son de 3 a 16 letras sin tilde, números o guiones bajos, como puede pasar con los de Bedrock,
no salen en la lista: solo dice cuántos hay. Cámbialos desde la consola, como en `mcsctl cmd "deop .Amigo"`.

Con ella puesta, `op` también los añade a la whitelist, menos durante el
[mantenimiento](#mantenimiento). `deop` los deja en ella. Un administrador puede entrar sin estar en ella, así
que para que no entre no basta con `whitelist remove`: usa también `deop`. La pestaña hace lo mismo.

## Niveles

| Nivel | Qué es |
|---|---|
| 1 | moderador |
| 2 | comandos de juego |
| 3 | gestión de jugadores |
| 4 | todo |

Sin `--level`, un administrador nuevo recibe el nivel de `/op`, al momento, y quien ya lo era conserva el
suyo. Otro nivel, o cambiar el de un administrador, necesita reiniciar Minecraft: antes pregunta, y avisa
a los jugadores. Si dices que no, no cambia nada. `--yes` no pregunta, y `--now` no espera a los
jugadores.

Un mod o plugin de permisos puede cambiar lo que permite cada nivel.

## Sin cuentas de Mojang

Con `online-mode=false`, un jugador tiene otra cuenta que la de Mojang con el mismo nombre. Hasta que entra
por primera vez, Minecraft elige la de Mojang, si existe: está en la whitelist y no puede entrar, o está
baneado y sí puede.

- En la pestaña, esos dicen `Mojang`. Ábrelos y elige **Marcar como offline**, o usa **Añadir como offline** en **Añadir…**, que ahí es lo que hace Enter.
- Con comandos, añade `--offline`: `mcsctl players whitelist add Notch --offline`.

Con `--offline`, escribe el nombre tal como lo usa, con sus mayúsculas: `Notch` y `notch` son dos cuentas.

Sin `--offline`, `whitelist remove`, `deop` y `pardon` buscan así en su lista, y se quedan con lo primero que encuentran:

1. La cuenta que Minecraft usa para ese nombre, con cualquier mayúscula.
2. La cuenta offline con el nombre exacto. Si los comandos de Minecraft no llegan a ella, te piden `--offline`.
3. Si solo hay cuentas offline con otras mayúsculas, dicen cuáles y no cambian nada.

La whitelist cambia al momento. Para los administradores y los baneos, Minecraft tiene que reiniciarse si
nunca han entrado: antes pregunta, como con los niveles. Si ya han entrado, se hace al momento.

Al marcar a alguien como offline, su cuenta offline sustituye a la de Mojang en la whitelist y entre los
administradores. En los baneos, la de Mojang sigue baneada.

Si dos cuentas tienen el mismo nombre, cada una tiene su fila.

Detrás de un proxy que comprueba las cuentas, como Velocity, las de Mojang son las correctas.

## Con Minecraft parado

Los cambios también se hacen, menos `kick`. Solo Minecraft puede buscar una cuenta, así que arráncalo antes
para alguien que no está en ninguna lista y que el servidor no conoce, o buscó por última vez hace más de un mes.

## Mantenimiento

Cierra el servidor a todos menos a los administradores mientras trabajas en él, y al terminar lo deja como
estaba.

```bash
mcsctl maintenance on Disco nuevo, vuelvo a las 8   # lo cierra; el motivo es opcional
mcsctl maintenance off                              # lo termina
```

También está en el menú del servidor (Ctrl+S), como **Mantenimiento…**.

> [!WARNING]
> Termina el mantenimiento antes de instalar una versión más antigua de mcsctl: no lo conoce, y podrías perder
> tu whitelist.

- Se avisa a los jugadores, con el motivo, y tienen el mismo tiempo que antes de una parada (`server.warn_players`). `--warn 1m` les da otro tiempo, y `--now` no espera. Se puede cancelar durante la cuenta atrás.
- Después se desconecta a quien no es administrador, que lee el motivo. No puede llevar `@a` ni parecidos, que Minecraft cambiaría por nombres.
- Con Minecraft parado también funciona: arrancará cerrado. Un reinicio no lo abre.
- Pregunta antes si no hay ningún administrador, o si al terminar se podría desconectar a alguno. `--yes` no pregunta.

Mientras dura, una fila amarilla lo dice en todas las pestañas, y `mcsctl status` también.

Quien deja entrar es siempre Minecraft, con su propia whitelist: mcsctl pone en ella a los administradores
mientras tanto, y al terminar te devuelve la tuya, puesta o quitada como estaba.

| Durante el mantenimiento | |
|---|---|
| Los cambios de la whitelist con mcsctl, y **Solo con invitación (whitelist)** | valen al terminar. Pero si quitas a alguien que se añadió con `/whitelist add` mientras tanto, sale al momento |
| Las actualizaciones automáticas | esperan a que termine; las que pides tú, no |
| Los baneos, las expulsiones y los administradores | al momento: un administrador nuevo puede entrar, y a quien deja de serlo con mcsctl se le desconecta |
| Los [backups](backups.md) | siguen, y llevan tu whitelist de verdad |
| Restaurar un backup | el servidor sigue cerrado, y al terminar tiene la whitelist del backup |

### En el juego

- `/whitelist add NOMBRE` deja entrar a alguien al momento, y sigue en la whitelist al terminar.
- `/whitelist off` abre el servidor a todos. La fila lo dice en rojo, y mcsctl no lo vuelve a cerrar solo: usa `mcsctl maintenance on`, u `off` para terminarlo.
- Para dejar entrar a alguien que ya no es administrador, usa `mcsctl players deop NOMBRE` y luego `/whitelist add NOMBRE`. Con `/deop` también deja de serlo al momento, pero sigue dentro y puede entrar hasta que Minecraft vuelva a arrancar: entonces mcsctl lo saca de la lista temporal, aunque lo hayas añadido tú.

### Si algo queda a medias

Tras un corte de luz, el servicio termina de cerrar o de abrir cuando arranca. Si no puede, la fila dice `a medio cerrar` o `a medio abrir`, y `mcsctl status` dice qué hacer: `mcsctl maintenance on` sigue cerrando, y `off` abre.

### Sin mcsctl

Tu whitelist está en `/var/lib/mcsctl/minecraft/.mcsctl/maintenance.json`, también si quitas el paquete. Para
devolverla a mano, con Minecraft parado y `jq` instalado:

```bash
sudo -u minecraft sh -c 'cd /var/lib/mcsctl/minecraft &&
  jq .whitelist .mcsctl/maintenance.json >whitelist.json &&
  sed -i "s/^white-list=.*/white-list=$(jq .on .mcsctl/maintenance.json)/" server.properties &&
  rm .mcsctl/maintenance.json'
```

No lleva a quien se añadió en el juego mientras tanto. Cambiar a mano la carpeta entera del servidor por un
backup también termina el mantenimiento.
