# Jugadores

[English](../players.md) · [Volver al README](../../README.es.md)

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

Con la whitelist quitada, entra cualquiera que no esté baneado, y la lista enseña también hasta 50 jugadores
que el servidor conoce. Ponla o quítala con `mcsctl cmd "whitelist on"` o `"whitelist off"`.

Con ella puesta, `op` también los añade a la whitelist, y `deop` los deja en ella. Un administrador puede
entrar sin estar en ella, así que para que no entre no basta con `whitelist remove`: usa también `deop`.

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

## Con Minecraft parado

Los cambios también se hacen, menos `kick`. Solo Minecraft puede buscar una cuenta, así que arráncalo antes
para alguien que no está en ninguna lista y que el servidor no conoce, o buscó por última vez hace más de un mes.
