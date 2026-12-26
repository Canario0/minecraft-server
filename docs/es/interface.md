# Interfaz

[English](../interface.md) · [Volver al README](../../README.es.md)

Escribe `mcsctl` para abrirla. Las pestañas están arriba, el contenido en medio, y la barra de abajo
siempre dice qué teclas funcionan en ese momento. También funciona el ratón.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../images/summary.es.dark.svg">
  <img src="../images/summary.es.light.svg" alt="La pestaña Resumen: el servidor en marcha, con sus jugadores, memoria, backups, actualizaciones y mods">
</picture>

## Teclas

| Tecla | Qué hace |
|---|---|
| 1 … 7 | abren una pestaña (1 … 6 con Vanilla, que no tiene Mods) |
| ↑ ↓ | se mueven por el contenido |
| ← → | cambian un valor, o eligen una pestaña o un botón |
| Tab, Shift+Tab | van a la zona siguiente o a la anterior; Shift+Tab llega a las pestañas desde cualquier sitio |
| Enter | actúa: pulsa, edita, elige |
| Space | marca una casilla, elige una opción o pulsa un botón |
| Esc | un paso atrás; nunca sale ni descarta |
| PgUp, PgDn | se mueven una página |
| Ctrl+S | el menú del servidor: arrancar, parar, reiniciar, [mantenimiento](players.md#mantenimiento) |
| Ctrl+T | suelta el ratón para seleccionar texto, y lo vuelve a coger |
| Ctrl+A | en un campo, lo selecciona entero |
| Ctrl+Z | suspende |
| Ctrl+C | sale; pregunta antes si hay cambios sin guardar o sin aplicar |

En un Mac, PgUp es Fn+↑, PgDn es Fn+↓, Home es Fn+← y End es Fn+→.

El rojo es para lo que actúa sobre el servidor, y siempre pregunta antes. Una parada dice a quién va a
desconectar, y se puede cancelar durante la cuenta atrás. Mientras se hace algo, todas las pestañas dicen
qué es y cuánto lleva. Durante un mantenimiento, lo dice una fila debajo de las pestañas. Todas las reglas están en [TUI controls](../tui-controls.md) (en inglés).

## Jugadores

Enter abre lo que se puede hacer con alguien. Lo que eliges solo queda marcado, en amarillo, y nada cambia
hasta **Aplicar…**. Más en [Jugadores](players.md).

## Mods

| Tecla | Qué hace |
|---|---|
| Space | activa o desactiva el mod |
| u | marca la actualización encontrada |
| Delete o Backspace | lo marca para borrarlo |
| / | filtra la lista |
| Enter | abre lo que se puede hacer con él |

Estas teclas solo marcan, en amarillo. Nada cambia hasta **Aplicar y reiniciar…**, que enseña antes el
plan. Las marcas se pierden si sales de la interfaz; pregunta antes. Más en [Mods](mods.md).

## Consola

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../images/console.es.dark.svg">
  <img src="../images/console.es.light.svg" alt="La pestaña Consola: el log en vivo y una línea para escribir comandos">
</picture>

Funciona como una shell. Aquí los números son texto: sal con Shift+Tab.

| Tecla | Qué hace |
|---|---|
| Tab | completa el comando, sus valores, ids y jugadores; otra vez, el siguiente |
| Enter | se queda con lo completado; el siguiente envía la línea |
| Esc | deshace lo completado |
| ↑ ↓ | comandos anteriores |
| PgUp, PgDn, Shift+↑ ↓ | desplazan el log |
| Ctrl+End | vuelve a las líneas más nuevas |
| Ctrl+F | filtra el log |
| Ctrl+L | elige el nivel |
| Ctrl+A | va al principio de la línea |

Donde Tab no puede completar, como en unas coordenadas, dice qué va ahí: `<x> <y> <z>`.

Tab conoce los comandos de tu versión del juego, pero no los que añaden los mods o plugins: esos se pueden
escribir igualmente. El servicio los aprende unos segundos después de que Minecraft arranque por primera
vez con esa versión. Usa hasta 1 GB de memoria un momento, así que con menos libre espera a otro arranque.

## Ajustes

Un cambio se marca con ● y no se guarda hasta que pulsas **Guardar** o Ctrl+O. Se guardan todos los
cambios, o ninguno si un valor no es válido o un fichero ha cambiado entretanto. Esc deshace lo que estás
escribiendo, y Ctrl+E abre `server.properties` en el editor. Más en [Ajustes](settings.md).

## Crear un servidor

Las versiones van de la más nueva a la más antigua, con la estable más nueva elegida. Las antiguas
aparecen al bajar; Home y End van a la más nueva y a la más antigua.

## Copiar texto

Arrastra por encima, o haz doble clic para una palabra y triple para una línea. Si tu terminal no lo
permite, pulsa Ctrl+T y selecciona como siempre, o mantén Shift (la mayoría de terminales), Option
(iTerm2) o Fn (Terminal de Apple).

## Problemas con la terminal

- **tmux no copia:** añade `set -g set-clipboard on` a `~/.tmux.conf`.
- **Ctrl+S no hace nada en GNU screen:** haz clic en el estado del servidor, o ejecuta
  `screen -X flow off`.
- **Sin colores:** define `NO_COLOR`.
