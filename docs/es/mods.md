# Mods y actualizaciones

[English](../mods.md) · [Volver al README](../../README.es.md)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../images/mods.es.dark.svg">
  <img src="../images/mods.es.light.svg" alt="La pestaña Mods, con una actualización y un mod por activar marcados sin aplicar">
</picture>

## Mods

| Comando | Qué hace |
|---|---|
| `mcsctl mods` | lista los mods y las actualizaciones encontradas |
| `mcsctl mods search TEXTO... [--page N]` | busca en Modrinth mods para este juego y loader |
| `mcsctl mods show NOMBRE [--unstable]` | la ficha de un mod y sus versiones; betas con `--unstable` |
| `mcsctl mods add NOMBRE\|FICHERO.jar...` | añade mods de Modrinth con los que necesitan, o tus propios jars |
| `mcsctl mods enable NOMBRE...` | los activa, y los mods que necesitan |
| `mcsctl mods disable NOMBRE...` | los desactiva, y los mods que los necesitan |
| `mcsctl mods remove NOMBRE...` | los borra, y desactiva los mods que los necesitan |
| `mcsctl mods update NOMBRE...` | los actualiza a la versión más nueva para este juego |
| `mcsctl mods update NOMBRE --version X` | lleva uno a esa versión, aunque sea más antigua |
| `mcsctl mods check NOMBRE...` | pregunta ahora a Modrinth por una versión nueva |

`NOMBRE` es el nombre del mod, su id o su fichero. Si puede ser más de uno, no se hace nada y se listan:
usa el fichero. Un jar copiado a mano se lista y se cambia como cualquier otro.

### Cómo se aplica un cambio

`add`, `enable`, `disable`, `remove` y `update` enseñan el plan, preguntan, hacen un backup y lo aplican
todo con un solo reinicio. El plan avisa de los mods que no van juntos o a los que les falta otro
("puede" cuando no es seguro), y de los bloques y objetos que desaparecerían del mundo.

| Opción | |
|---|---|
| `--yes` | no pregunta |
| `--now` | no espera a los jugadores |
| `--no-backup` | no hace backup |

> [!WARNING]
> Si se va un mod que añade bloques u objetos, Minecraft los quita del mundo, y solo un backup los
> recupera.

Si el plan ha cambiado al ir a aplicarlo, se enseña y se pregunta otra vez; con `--yes`, acaba con un
error. Sin una terminal y sin `--yes`, solo enseña el plan.

### Si Minecraft no arranca con los mods nuevos

Se queda parado, y **nada se deshace solo**. `mcsctl mods` y `mcsctl status` nombran los mods culpables y
los comandos que lo arreglan:

```bash
mcsctl logs                   # qué ha fallado
mcsctl mods disable NOMBRE    # quita el mod de en medio
mcsctl backup restore ID      # o vuelve al backup que se hizo antes
```

Borrar el mod o cambiar su versión también lo arregla. Paper arranca aunque un plugin no cargue: el
cambio se queda, y `mcsctl status` nombra el plugin.

<details>
<summary>Límites y detalles</summary>

- Solo se leen los primeros 500 jars de la carpeta, por nombre. Si hay más, lo dicen `mcsctl mods`, el
  plan y la interfaz.
- Si no se pueden leer todos los jars que un mod lleva dentro, se avisa, y el plan dice que puede tener
  lo que le falta a otro mod.
- Desactivar un mod que ya desactivó un cambio de versión solo lo mantiene desactivado, sin reiniciar.
- Minecraft arranca con `-Duser.language=en -Duser.country=US`, para reconocer los errores de Fabric. Si
  `JDK_JAVA_OPTIONS` o `JAVA_TOOL_OPTIONS` ya fijan uno de ellos, ese se respeta.

</details>

## Actualizaciones

```bash
mcsctl updates          # lo que encontró la última búsqueda
mcsctl updates check    # busca ahora
mcsctl updates apply    # enseña qué cambiaría, pregunta y lo aplica
```

El servicio busca cada `updates.check_every` (12h). Aplicarlas hace un backup, para Minecraft un momento
y lo vuelve a arrancar. **Si no arranca, el backup se devuelve solo.**

Para aplicarlas sin que pregunte, en las horas de `updates.window`:

```bash
mcsctl config set updates.auto_mods true
```

- Solo se actualizan los mods y el loader, nunca la versión del juego.
- Un mod que has desactivado tú nunca se activa.
- Si las actualizaciones ya no son las que viste, no se toca nada y se pregunta otra vez; con `--yes` o
  `--confirm`, acaba con un error.
- Una versión nueva de un mod con un número menor que la instalada se marca, y las actualizaciones
  esperan a que las apliques a mano.

## Cambiar la versión del juego

```bash
mcsctl upgrade --list            # las versiones que hay; con --unstable, también las de prueba
mcsctl upgrade 26.2 --check      # qué cambiaría, sin cambiarlo
mcsctl upgrade 26.2              # lo enseña, y te pide teclear 26.2
mcsctl upgrade 26.2 --confirm 26.2   # lo mismo sin una terminal
```

Hace un backup y cambia el juego, el loader y los mods que tienen versión para él. Si Minecraft no
arranca, se devuelve el backup.

> [!WARNING]
> Los mods sin versión para el juego nuevo se desactivan, y pasar a una versión más antigua puede romper
> el mundo. Las dos cosas se enseñan antes.

El juego nunca cambia sin que lo pidas, ni siquiera por un parche como 26.4.1 para 26.4, que también
puede romper mods. Cuando hay uno, lo dicen `mcsctl updates`, `mcsctl status` y la pestaña Updates. El
ajuste antiguo `updates.auto_hotfix` se ignora con un aviso: borra su línea de `config.toml`.
