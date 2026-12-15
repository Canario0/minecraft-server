# TUI controls

Every screen has three zones: tabs at the top, content in the middle and, when it needs them, a row of buttons at the bottom. Moving around never changes anything. No key ever does something dangerous by surprise. Keys are written out, and they are the same in every language. Everything works without colour (NO_COLOR) and in a 40x10 window.

## Rules

- **↑↓ move inside the content.** They stop at the ends and never land on a button, so overshooting is harmless.
- **Tab and Shift+Tab move between zones.** One key covers the long distances, and the arrows stay short and predictable.
- **Number keys 1…N open tabs,** unless a text field has the focus. Shift+Tab reaches the tab bar from anywhere. It is direct, and it needs no chord.
- **←→ change the value under focus, Space toggles, Enter acts.** Changing a value is always a deliberate key, never a side effect of moving.
- **Esc undoes one step.** It never changes tab, quits or discards, so pressing it is always safe.
- **Letters are never commands.** Whoever types a letter may be writing, and a stray key must not act.
- **Dangerous actions happen only in pop-ups,** with the focus on Cancel. Pop-ups do not wrap, so one key too many never reaches the dangerous button.
- **Buttons look the same everywhere:** `[ Label ]` with focus, red when dangerous. Learned once, read everywhere.
- **The mouse is optional,** and Ctrl+T turns it on and off. Every click has a keyboard path, and a click does what focus plus Enter would.
- **Mac labels name the keys a Mac has:** PgUp is Fn+↑, End is Fn+→ and Alt is Option. Ctrl stays Ctrl.
- **The key bar shows the key for the focus first and Ctrl+C last.** Those two never drop off, so nobody is left without a way on or out.
- **The content scrolls to keep the focus visible.** A key never acts on something that cannot be seen.

## The Console, the one exception

The Console is a shell, so it follows bash: Tab completes, ↑↓ recall earlier commands and digits are text.
Its log scrolls only with keys that do not type: PgUp/PgDn, Shift+↑↓ and Ctrl+End.

## Keys

| Key | Everywhere | Where it differs |
|---|---|---|
| ↑ ↓ | Move inside the content | Console: earlier commands. Pop-up: buttons |
| ← → | Change the value under focus | Tab bar, button row, pop-up: choose. Text: cursor |
| Space | Toggle a box, or choose an option | Text: a space |
| Enter | Act: press, edit, choose and go on | Console: send |
| Tab | Next zone | Console: complete |
| Shift+Tab | Previous zone, up to the tab bar | |
| 1…N | Open a tab | Text and Console: text |
| Esc | Undo one step | Pop-up: Cancel. Onboarding: the step before |
| Ctrl+S | Server menu | Not in the onboarding |
| Ctrl+O | | Settings: save |
| Ctrl+E | | Settings: edit server.properties |
| Ctrl+F / Ctrl+L | | Console: filter / level |
| PgUp PgDn | Page through long content | Console: scroll the log |
| Ctrl+T | Mouse on/off | |
| Ctrl+Z | Suspend | |
| Ctrl+C | Quit (asks first if a draft is unsaved) | |

---

New screens follow these rules, and a change to any key updates this file in the same commit.
