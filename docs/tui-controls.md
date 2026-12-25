# TUI controls

Every screen has three zones: tabs at the top, content in the middle and, when it needs them, a row of buttons at the bottom. Moving around never changes anything. No key ever does something dangerous by surprise. Keys are written out, and they are the same in every language. Everything works without colour (NO_COLOR) and in a 40x10 window. On a larger terminal a box is at most 90 columns wide, as tall as its content and centred, with the keys at the foot; only the Console takes the whole screen.

The tabs are 1 Summary, 2 Console, 3 Players, 4 Mods, 5 Backups, 6 Updates and 7 Settings. With Vanilla, Mods is not there: then the tabs are 1 Summary, 2 Console, 3 Players, 4 Backups, 5 Updates and 6 Settings. A number key opens the tab in that place.

## Rules

- **↑↓ move inside the content.** They never land on a button, so overshooting is harmless. Past the first or the last item that takes the focus they scroll the rest of the content, and the next other key only brings the focus back into view.
- **Tab and Shift+Tab move between zones,** and along a row of buttons. One key covers the long distances, and the arrows stay short and predictable.
- **Number keys 1…N open tabs,** unless a text field has the focus. Shift+Tab reaches the tab bar from anywhere. It is direct, and it needs no chord.
- **←→ change the value under focus, Space toggles, Enter acts.** On a button Space presses it, like Enter. Changing a value is always a deliberate key, never a side effect of moving.
- **Esc undoes one step.** It never changes tab, quits or discards, so pressing it is always safe.
- **Letters are never commands.** Whoever types a letter may be writing, and a stray key must not act. The one exception is `u` on the list of Mods, which only marks, and the same key takes the mark out; in a text field a letter is always text.
- **A focused text field takes what you type** at once, digits too. ↑↓ and Tab still move, Shift+Tab is never written, and Esc first undoes what was written there. Ctrl+A selects all of it: what is typed or pasted then takes its place, Backspace and Delete empty it, and any other key only drops the selection.
- **Dangerous actions happen only in pop-ups,** with the focus on Cancel, or on the field of a pop-up that asks to type a word. Pop-ups do not wrap, so one key too many never reaches the dangerous button.
- **A pop-up that asks to type a word begins on its field.** Enter there goes to Cancel and never confirms, and the dangerous button does nothing until the word is typed.
- **A pop-up that asks for a name begins on its field too,** which takes any text. Enter there presses the button that the bar names, such as Save or Back up now, and Esc closes the pop-up without saving. If the name is refused or cannot be saved, the pop-up stays with what was written and says why. ←→ move the cursor, and Tab goes to the buttons.
- **A box in a pop-up is above the place where the focus begins:** Shift+Tab, ← or ↑ goes to it, and Space, Enter or a click marks it. Space on a button presses the button, and on a field for a word does nothing.
- **Pop-ups are modal.** Only their own keys work, and the bar names only those: even Ctrl+C waits until the pop-up is answered.
- **A pop-up waits a moment before it takes an answer,** as a key or a click may have been for something else: 0.7 s if it came by itself, or has a button that is red, loses something (old backups, a draft) or lets in more people. Any other that the person opened waits only for the double click (0.4 s) or for the key that opened it to be released. A click too soon does not make the wait longer; what is typed or held down does.
- **Clicking on and on does not answer what comes under the pointer:** such a button takes no click on the place where the clicks began before the pop-up came, until 0.7 s go by without one.
- **"Too soon" is said in the lower edge of the pop-up,** so nothing moves.
- **Buttons look the same everywhere:** `[ Label ]` with focus. Red means it acts on the server (stop, restart, force, restore, delete the server); dropping unsaved edits is not red. Learned once, read everywhere.
- **The mouse is optional,** and Ctrl+T turns it on and off. Every click has a keyboard path, and a click does what focus plus Enter would.
- **Mac labels name the keys a Mac has:** PgUp is Fn+↑, Home is Fn+←, End is Fn+→ and Alt is Option. Ctrl stays Ctrl.
- **The key bar shows the key for the focus first and, outside pop-ups, Ctrl+C last.** Those two never drop off, so nobody is left without a way on or out. Two keys that do the same are named once.
- **The content scrolls to keep the focus visible.** A key never acts on something that cannot be seen.

## The Console, the one exception

The Console is a shell, so it follows bash: Tab completes, ↑↓ recall earlier commands, Ctrl+A goes to the start of the line and digits are text.
Its log scrolls only with keys that do not type: PgUp/PgDn, Shift+↑↓ and Ctrl+End.
Tab completes the word under the cursor, command or argument, as the installed game allows: its values and registry ids, and the players it knows with the selectors @p @a @r @s, and @e @n where any entity goes.
Where nothing can complete what goes there, such as a number or coordinates, Tab writes nothing and the row above the line says what goes there, such as `<x> <y> <z>` or `<count>`, until the next key.
While candidates are shown, Enter keeps the one written and the next Enter sends the line, as shown.
The bar always names Shift+Tab, the way out to the tabs, beside Enter and Ctrl+C; where there is no room, by the keys alone.

## Updates

Only its buttons take the focus: Check now, Apply…, Change version… and, after an update that lacked room, Delete old backups…. ←→ and Tab go along them, Shift+Tab from the first goes to the tabs, and ↑↓ PgUp PgDn scroll what was found.
Apply… and Change version… only ask, in a pop-up. Changing the version is chosen from a list, a page at a time, and asks to type the version: no key alone changes it.

## Players

The list of people takes the focus, and its buttons under it: Apply… and Discard… while something is marked, Add…, and See why… when the reasons of what failed do not fit over the list. Tab goes from the list to the buttons and along them, and Esc on a button goes back to the list. The rows of the buttons are kept where there is room, so the list does not move when something is marked.
Enter on a person, or a click on their row, opens what is known of them and what can be marked: add to the whitelist or remove from it, make them an administrator, change their level, remove them as administrator, ban or pardon, and undo each mark. Only what makes sense for them is there; with the whitelist off, nothing about it. A person has at most one mark of each kind, access, level and ban, in yellow at the end of their row, and a ban takes the place of the others. No letter marks anything.
Add… asks for a name, completed with those known. With the whitelist on it marks them to be added; with it off, it opens their actions.
Nothing changes until Apply…, which shows every change in a pop-up, and who is playing if a level needs a restart. What fails stays marked, with why over the list. What is already so when the list is read again is taken out, and the row of the marks says whose it was. Leaving the panel with marks asks first.
Kick… is the one that is not marked, as it is for now: it is there only for who is playing, while nothing else is being done. Its pop-up begins on the reason, which can be left empty; Enter there only goes to the button Kick, and another Enter presses it.

## Mods

The list of mods takes the focus, and its buttons under it: Apply and restart… (Apply and start… while Minecraft is stopped), Discard…, and Disable those named (Disable and the name, for one mod that a failed start blames). They are always in the same rows, with the one row of the changes marked over them, so the list never moves when something is marked. When the list is read again, a mark whose file changed or is gone is taken out, and that row says which.
/ opens the filter, a text field in the row under the list, where the file of the mod with the focus is said otherwise: the list shows only the mods whose name or file has what is written, the title says it, and the focus goes to the first of them if its mod is not shown. ↑↓ and Enter go back to the list with the filter on; Esc empties it, and once it is empty, closes it, and on the list Esc empties it too. Marks on mods it hides stay, and are applied with the rest. At the right of that row it says which of the mods shown are seen, as "1–20 of 57". Where the box is wide enough for every other column, a last one gives the oldest and the newest game that the version of each jar is for, with a yellow ! if none is the server's; elsewhere they are in the actions of the mod.
Each mod is a row with a box, `[x]` if it will be enabled once the marks are applied, and the marks not applied are yellow: the box, and `[update]` or `[delete]` after the version.
Space ticks or unticks the box of the mod with the focus, `u` marks it to be updated where a new version is known, and Delete or Backspace marks it to be deleted. The same key again takes its mark out; Space does too, as the box comes back to what the mod is now. A mod can have the box and the update marked at once; a deletion takes the place of both, and Space or `u` on a mod marked to be deleted takes the deletion out: the latest mark wins. Enter opens its actions: what it is now, enabled or disabled, in words; check for an update now, its compatible versions, enable or disable it, update it when a new version is known, and delete it. A click on the box of a mod, or just before it, is Space; on the rest of its row, Enter.
Nothing changes, and no plan is asked for, until Apply and restart… (or start…), which shows the whole plan in a pop-up with who is playing and the backup as a box, marked at first. Unticked, the pop-up warns in yellow: "No backup: if something goes wrong, you will not be able to get the world back". Delete and Discard lose something, and leaving the panel with changes not applied asks first: only the panel has them. Where a backup lacks room, it says to delete old backups in the Backups tab, or to untick the box where the change fits without it. If Minecraft does not start with the change, it stays stopped with it, and the tab names the mods to blame until Minecraft runs again.


| Key | Everywhere | Where it differs |
|---|---|---|
| ↑ ↓ | Move inside the content | Past the first or last focus, or nothing to focus: scroll. Console: earlier commands. Pop-up: its box, its field and its buttons |
| ← → | Change the value under focus | Tab bar, button row, pop-up: choose. Text, also the name in a pop-up: cursor |
| Space | Toggle a box, choose an option, or press a button | Text: a space. Mods: tick or untick the box of the mod |
| Enter | Act: press, edit, toggle, choose and go on | Console: send; with candidates shown, keep the one written. Name in a pop-up: save it, or make the backup. Mods: the actions of the mod. Players: the actions of the person |
| Tab | Next zone | Console: complete |
| Shift+Tab | Previous zone, up to the tab bar | |
| 1…7 | Open a tab | Text and Console: text |
| Esc | Undo one step | Pop-up: Cancel. Typed-word field: clears the text first, then closes the pop-up. Mods: empties the filter first, then closes it. Players and Mods: from a button, back to the list. Onboarding: the step before, from its buttons too |
| / | | Mods: filter the list |
| u | | Mods: mark the update, or take it out. Text: a letter |
| Delete / Backspace | | Text: delete. Mods: mark the mod to be deleted, or take it out |
| Ctrl+A | Select all that is in a field | Console: the start of the line; in its filter, select all |
| Ctrl+S | Server menu | Not in the onboarding |
| Ctrl+O | | Settings: save |
| Ctrl+E | | Settings: edit server.properties |
| Ctrl+F / Ctrl+L | | Console: filter / level |
| PgUp PgDn | Move the focus a page | Past the first or last focus, or nothing to focus: scroll. Console: scroll the log |
| Home End | | Onboarding: the first and the last, as of the versions. Backups: the newest, and the last that is loaded. Mods and Players: the first and the last |
| Ctrl+T | Mouse on/off | |
| Ctrl+Z | Suspend | |
| Ctrl+C | Quit (asks first if a draft is unsaved, or changes to mods or players are not applied) | Pop-up: nothing |

---

New screens follow these rules, and a change to any key updates this file in the same commit.
