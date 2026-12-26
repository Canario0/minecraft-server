# Interface

[Español](es/interface.md) · [Back to the README](../README.md)

Type `mcsctl` to open it. The tabs are at the top, the content in the middle, and the bar at the
bottom always says which keys work now. The mouse works too.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/summary.en.dark.svg">
  <img src="images/summary.en.light.svg" alt="The Summary tab: the server is running, with its players, memory, backups, updates and mods">
</picture>

## Keys

| Key | What it does |
|---|---|
| 1 … 7 | open a tab (1 … 6 with Vanilla, which has no Mods) |
| ↑ ↓ | move inside the content |
| ← → | change a value, or choose a tab or a button |
| Tab, Shift+Tab | go to the next zone or the one before; Shift+Tab reaches the tabs from anywhere |
| Enter | act: press, edit, choose |
| Space | mark a box, choose an option or press a button |
| Esc | one step back; it never quits or discards |
| PgUp, PgDn | move a page |
| Ctrl+S | the server menu: start, stop, restart, [maintenance](players.md#maintenance) |
| Ctrl+T | free the mouse to select text, and take it again |
| Ctrl+A | in a field, select all of it |
| Ctrl+Z | suspend |
| Ctrl+C | quit; it asks first if there are changes not saved or not applied |

On a Mac, PgUp is Fn+↑, PgDn is Fn+↓, Home is Fn+← and End is Fn+→.

Red is for what acts on the server, and always asks first. A stop says who will be disconnected, and
can be cancelled during the countdown. While something is being done, every tab says what and for how
long. During maintenance, a row under the tabs says so. All the rules are in [TUI controls](tui-controls.md).

## Players

Enter opens what can be done with somebody. What you choose is only marked, in yellow, and nothing changes
until **Apply…**. More in [Players](players.md).

## Mods

| Key | What it does |
|---|---|
| Space | enables or disables the mod |
| u | marks the update found |
| Delete or Backspace | marks it to be deleted |
| / | filters the list |
| Enter | opens what can be done with it |

These keys only mark, in yellow. Nothing changes until **Apply and restart…**, which shows the plan
first. The marks are lost if you leave the interface; it asks first. More in [Mods](mods.md).

## Console

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/console.en.dark.svg">
  <img src="images/console.en.light.svg" alt="The Console tab: the live log and a line to write commands">
</picture>

It works like a shell. Here the numbers are text: leave with Shift+Tab.

| Key | What it does |
|---|---|
| Tab | completes the command, its values, ids and players; again for the next one |
| Enter | keeps what was completed; the next one sends the line |
| Esc | undoes what was completed |
| ↑ ↓ | earlier commands |
| PgUp, PgDn, Shift+↑ ↓ | scroll the log |
| Ctrl+End | back to the newest lines |
| Ctrl+F | filters the log |
| Ctrl+L | chooses the level |
| Ctrl+A | goes to the start of the line |

Where Tab cannot complete, as with coordinates, it says what goes there: `<x> <y> <z>`.

Tab knows the commands of your version of the game, but not those that mods or plugins add: those can
still be typed. The service learns them a few seconds after Minecraft first starts with that version.
It uses up to 1 GB of memory for a moment, so with less free it waits for a later start.

## Settings

A change is marked with ● and is not saved until you press **Save** or Ctrl+O. All the changes are
saved, or none if a value is not valid or a file has changed meanwhile. Esc undoes what you are typing,
and Ctrl+E opens `server.properties` in the editor. More in [Settings](settings.md).

## Create a server

The versions are listed newest first, with the newest stable one chosen. Older ones appear as you go
down; Home and End go to the newest and the oldest.

## Copy text

Drag over it, or double click for a word and triple click for a line. If your terminal does not allow
it, press Ctrl+T and select as usual, or hold Shift (most terminals), Option (iTerm2) or Fn (Apple's
Terminal).

## Problems with the terminal

- **tmux does not copy:** add `set -g set-clipboard on` to `~/.tmux.conf`.
- **Ctrl+S does nothing in GNU screen:** click the state of the server, or run `screen -X flow off`.
- **Without colours:** set `NO_COLOR`.
