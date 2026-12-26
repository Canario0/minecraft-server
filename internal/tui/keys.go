// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"runtime"
	"strings"
)

// action is something that can be done with a key or with the mouse.
type action int

const (
	none        action = iota
	openSummary        // these open each tab, in the order of the screens
	openConsole
	openPlayers
	openMods
	openBackups
	openUpdates
	openSettings
	// The number keys open the tab in that place, which depends on whether there is Mods.
	numberKey1
	numberKey2
	numberKey3
	numberKey4
	numberKey5
	numberKey6
	numberKey7
	askStart
	openMenu       // of the server
	seeMaintenance // with a click on its row
	goToTabs
	previousTab
	nextTab
	enterTab
	leaveTabs
	previousButton
	nextButton
	pressButton  // with a click: which one is the button of its zone
	pressFocused // the button with the focus
	toggleBox    // of the pop-up; on its buttons, press the one with the focus
	closePopup
	pickItem // with a click on a row of the list of a pop-up: which one is the button of its zone
	clearNote
	toggleMouse
	quit
	suspend
	sendLine
	previousLine
	nextLine
	editFilter
	clearFilter
	nextLevel
	scrollUp
	scrollDown
	rowsUp
	rowsDown
	scrollToEnd
	completeLine    // the word under the cursor, or the next candidate
	chooseCandidate // with a click: which one is the button of its zone
	undoCompletion  // the word as it was before Tab
	// In the settings.
	settingUp     // the setting before
	settingDown   // the setting after
	settingPageUp // a page of settings before, or the first
	settingPageDn // a page of settings after, or the last
	settingLess   // the value before; on the buttons, the one at the left
	settingMore   // the value after; on the buttons, the one at the right
	settingEnter  // edit a text or a number, turn a box on or off, or press a button
	settingToggle // turn a box on or off, or press a button
	keepSetting   // what is being written: to the draft
	cancelSetting // what is being written: as it was
	selectText    // what is being written: all of it
	settingsZone  // Tab: from the settings to the buttons of the draft, and along them
	settingsBack  // Shift+Tab: along the buttons back to the settings, and from them to the tabs
	saveDraft     // all of the draft, at once
	draftButton   // with a click: which one is the button of its zone
	leaveButtons  // back to the setting that the focus came from
	editFile      // server.properties, in the editor
	pickSetting   // with a click: which one is the button of its zone
	// In the backups.
	backupUp           // the backup before
	backupDown         // the backup after
	backupPageUp       // a page of backups before
	backupPageDn       // a page of backups after
	backupHome         // the newest
	backupEnd          // the last that is loaded
	backupLeft         // on the buttons, the one at the left
	backupRight        // on the buttons, the one at the right
	backupEnter        // open the menu of a backup, or press a button
	backupPress        // press a button
	backupsZone        // Tab: from the list to the buttons, and along them
	backupsBack        // Shift+Tab: along the buttons back to the list, and from it to the tabs
	leaveBackupButtons // back to the backup that the focus came from
	pickBackup         // with a click: which one is the button of its zone
	backupButton       // with a click: which one is the button of its zone
	// In the updates, where only the buttons take the focus.
	updatesUp     // the text a row up
	updatesDown   // the text a row down
	updatesPageUp // the text a page up
	updatesPageDn // the text a page down
	updatesLeft   // the button at the left
	updatesRight  // the button at the right
	updatesEnter  // press the button
	updatesZone   // Tab: along the buttons
	updatesBack   // Shift+Tab: along the buttons back, and from the first to the tabs
	updateButton  // with a click: which one is the button of its zone
	// In the mods.
	modUp           // the mod before
	modDown         // the mod after
	modPageUp       // a page of mods before
	modPageDn       // a page of mods after
	modHome         // the first
	modEnd          // the last
	modLeft         // on the buttons, the one at the left
	modRight        // on the buttons, the one at the right
	modEnter        // open the actions of a mod, or press a button
	modToggle       // mark the mod to turn on or off, or press a button
	modUpdate       // mark the update of the mod, or take that mark out
	modDelete       // mark the mod to be deleted, or take that mark out
	modFilter       // write in the filter of the mods
	modFilterBack   // Esc: empty the filter, or leave it if it is empty
	modsZone        // Tab: from the list to the buttons, and along them
	modsBack        // Shift+Tab: along the buttons back to the list, and from it to the tabs
	leaveModButtons // back to the mod that the focus came from
	pickMod         // with a click: which one is the button of its zone
	markMod         // with a click on its mark: which one is the button of its zone
	modButton       // with a click: which one is the button of its zone
	// In the players.
	playerUp           // the person before
	playerDown         // the person after
	playerPageUp       // a page of people before
	playerPageDn       // a page of people after
	playerHome         // the first
	playerEnd          // the last
	playerLeft         // on the buttons, the one at the left
	playerRight        // on the buttons, the one at the right
	playerEnter        // open the actions of a person, or press a button
	playerPress        // press a button
	playersZone        // Tab: from the list to the buttons, and along them
	playersBack        // Shift+Tab: along the buttons back to the list, and from it to the tabs
	leavePlayerButtons // back to the person that the focus came from
	pickPlayer         // with a click: which one is the button of its zone
	playerButton       // with a click: which one is the button of its zone
	// The text of the summary, which has nothing that takes the focus.
	summaryUp
	summaryDown
	summaryPageUp
	summaryPageDn
	// In the onboarding.
	setupUp     // what is above in the step
	setupDown   // what is below in the step
	setupLess   // a smaller value, or a box; on the buttons, the one at the left
	setupMore   // a bigger value, or a box; on the buttons, the one at the right
	setupToggle // mark or unmark a box, choose an option, or press the button
	setupNext   // choose and go on to the next step, or press the button
	setupBack   // the step before
	setupZone   // Tab: from the step to its buttons, and along them
	setupUnzone // Shift+Tab: along the buttons back to the step
	setupPageUp // the text a page up, whatever has the focus
	setupPageDn // the text a page down
	setupHome   // the first of the step, or of its list
	setupEnd    // the last of the step, or of its list
	setupClick  // with a click: which one is the button of its zone
)

// binding is a key. Keys are the same in every language: only the words next to them
// are translated.
type binding struct {
	key   string // as Bubble Tea calls it
	shown string
	do    action
}

type keymap []binding

var (
	// Whatever there is on the screen.
	alwaysKeys = keymap{
		{"ctrl+c", "Ctrl+C", quit},
		{"ctrl+z", "Ctrl+Z", suspend},
	}
	// In every tab, also while something is being written. A pop-up gets its own keys and
	// none of the following.
	everywhereKeys = keymap{
		{"ctrl+s", "Ctrl+S", openMenu},
		{"ctrl+t", "Ctrl+T", toggleMouse},
	}
	// In a pop-up, which is modal: only these, and the mouse. No letter does anything:
	// whoever presses one may be writing, and neither does Ctrl+C. None goes round from the
	// last button to the first, or back: the first is the harmless one.
	popupKeys = keymap{
		{"left", "←", previousButton},
		{"right", "→", nextButton},
		{"up", "↑", previousButton},
		{"down", "↓", nextButton},
		{"shift+tab", "Shift+Tab", previousButton},
		{"tab", "Tab", nextButton},
		{"enter", "Enter", pressFocused},
		{"space", "Space", toggleBox},
		{"esc", "Esc", closePopup},
		{"ctrl+t", "Ctrl+T", toggleMouse},
	}
	// While the focus is on the tabs, the first zone. After the last tab comes the state
	// of the server, whose menu Enter opens. Tab goes down to what the tab shows, and
	// never to another tab. The rest of the keys do nothing.
	tabKeys = keymap{
		{"left", "←", previousTab},
		{"right", "→", nextTab},
		{"tab", "Tab", leaveTabs},
		{"\t", "Tab", leaveTabs},
		{"enter", "Enter", enterTab},
		{"up", "↑", summaryUp}, // the summary has nothing to focus: they move its text
		{"down", "↓", summaryDown},
		{"pgup", "PgUp", summaryPageUp},
		{"pgdown", "PgDn", summaryPageDn},
		{"1", "1", numberKey1},
		{"2", "2", numberKey2},
		{"3", "3", numberKey3},
		{"4", "4", numberKey4},
		{"5", "5", numberKey5},
		{"6", "6", numberKey6},
		{"7", "7", numberKey7},
	}
	// The rest of the keys of the console are text: it is a shell, the one exception.
	// Tab completes and the arrows go through the commands sent, as in bash. The log only
	// moves with keys that do not write: End is the end of the line.
	consoleKeys = keymap{
		{"enter", "Enter", sendLine},
		{"up", "↑", previousLine},
		{"down", "↓", nextLine},
		{"ctrl+f", "Ctrl+F", editFilter},
		{"ctrl+l", "Ctrl+L", nextLevel},
		{"pgup", "PgUp", scrollUp},
		{"pgdown", "PgDn", scrollDown},
		{"shift+up", "Shift+↑", rowsUp},
		{"shift+down", "Shift+↓", rowsDown},
		{"ctrl+end", "Ctrl+End", scrollToEnd},
		{"shift+tab", "Shift+Tab", goToTabs},
		{"tab", "Tab", completeLine}, // it never leaves the Console: Shift+Tab does
	}
	// The keys of the settings, while nothing is being written. None changes the server,
	// and no letter does anything. The arrows stay among the settings, and only Tab goes
	// to the buttons of the draft.
	settingsKeys = keymap{
		{"1", "1", numberKey1},
		{"2", "2", numberKey2},
		{"3", "3", numberKey3},
		{"4", "4", numberKey4},
		{"5", "5", numberKey5},
		{"6", "6", numberKey6},
		{"7", "7", numberKey7},
		{"up", "↑", settingUp},
		{"down", "↓", settingDown},
		{"pgup", "PgUp", settingPageUp},
		{"pgdown", "PgDn", settingPageDn},
		{"left", "←", settingLess},
		{"right", "→", settingMore},
		{"enter", "Enter", settingEnter},
		{"space", "Space", settingToggle},
		{"tab", "Tab", settingsZone},
		{"shift+tab", "Shift+Tab", settingsBack},
		{"ctrl+o", "Ctrl+O", saveDraft},
		{"ctrl+e", "Ctrl+E", editFile},
	}
	// While a setting is being written the rest of the keys are text, and Esc leaves it
	// as it was. Ctrl+O saves it with the rest; Ctrl+E is the end of the line there.
	editKeys = keymap{
		{"enter", "Enter", keepSetting},
		{"ctrl+o", "Ctrl+O", saveDraft},
		{selectAllKey, "Ctrl+A", selectText},
	}

	// The keys of the players, while no pop-up is open. None changes anything: Enter opens
	// the actions of a person, which only mark changes.
	playersKeys = keymap{
		{"1", "1", numberKey1},
		{"2", "2", numberKey2},
		{"3", "3", numberKey3},
		{"4", "4", numberKey4},
		{"5", "5", numberKey5},
		{"6", "6", numberKey6},
		{"7", "7", numberKey7},
		{"up", "↑", playerUp},
		{"down", "↓", playerDown},
		{"pgup", "PgUp", playerPageUp},
		{"pgdown", "PgDn", playerPageDn},
		{"home", "Home", playerHome},
		{"end", "End", playerEnd},
		{"left", "←", playerLeft},
		{"right", "→", playerRight},
		{"enter", "Enter", playerEnter},
		{"space", "Space", playerPress},
		{"tab", "Tab", playersZone},
		{"shift+tab", "Shift+Tab", playersBack},
	}

	// The keys of the backups, while no pop-up is open. None changes anything: what does
	// is asked in a pop-up, with the focus on what undoes it.
	backupsKeys = keymap{
		{"1", "1", numberKey1},
		{"2", "2", numberKey2},
		{"3", "3", numberKey3},
		{"4", "4", numberKey4},
		{"5", "5", numberKey5},
		{"6", "6", numberKey6},
		{"7", "7", numberKey7},
		{"up", "↑", backupUp},
		{"down", "↓", backupDown},
		{"pgup", "PgUp", backupPageUp},
		{"pgdown", "PgDn", backupPageDn},
		{"home", "Home", backupHome},
		{"end", "End", backupEnd},
		{"left", "←", backupLeft},
		{"right", "→", backupRight},
		{"enter", "Enter", backupEnter},
		{"space", "Space", backupPress},
		{"tab", "Tab", backupsZone},
		{"shift+tab", "Shift+Tab", backupsBack},
	}

	// The keys of the updates, while no pop-up is open. None changes anything: what does
	// is asked in a pop-up. Only the buttons take the focus; the arrows up and down move
	// the text.
	updatesKeys = keymap{
		{"1", "1", numberKey1},
		{"2", "2", numberKey2},
		{"3", "3", numberKey3},
		{"4", "4", numberKey4},
		{"5", "5", numberKey5},
		{"6", "6", numberKey6},
		{"7", "7", numberKey7},
		{"up", "↑", updatesUp},
		{"down", "↓", updatesDown},
		{"pgup", "PgUp", updatesPageUp},
		{"pgdown", "PgDn", updatesPageDn},
		{"left", "←", updatesLeft},
		{"right", "→", updatesRight},
		{"enter", "Enter", updatesEnter},
		{"space", "Space", updatesEnter},
		{"tab", "Tab", updatesZone},
		{"shift+tab", "Shift+Tab", updatesBack},
	}

	// The keys of the mods, while no pop-up is open. Space, u, Delete and Enter only mark
	// changes, which are applied in a pop-up. While the filter has the focus, only ↑↓,
	// Enter, Tab and Shift+Tab are not written in it.
	modsKeys = keymap{
		{"1", "1", numberKey1},
		{"2", "2", numberKey2},
		{"3", "3", numberKey3},
		{"4", "4", numberKey4},
		{"5", "5", numberKey5},
		{"6", "6", numberKey6},
		{"7", "7", numberKey7},
		{"up", "↑", modUp},
		{"down", "↓", modDown},
		{"pgup", "PgUp", modPageUp},
		{"pgdown", "PgDn", modPageDn},
		{"home", "Home", modHome},
		{"end", "End", modEnd},
		{"left", "←", modLeft},
		{"right", "→", modRight},
		{"enter", "Enter", modEnter},
		{"space", "Space", modToggle},
		{"u", "u", modUpdate},
		{"delete", "Delete", modDelete},
		{"backspace", "Backspace", modDelete},
		{"/", "/", modFilter},
		{"tab", "Tab", modsZone},
		{"shift+tab", "Shift+Tab", modsBack},
	}

	// The keys of the onboarding. What is not here is text, if a field takes it. No
	// letter does anything else: whoever presses one may be writing a name.
	setupKeys = keymap{
		{"up", "↑", setupUp},
		{"down", "↓", setupDown},
		{"left", "←", setupLess},
		{"right", "→", setupMore},
		{"space", "Space", setupToggle},
		{"enter", "Enter", setupNext},
		{"esc", "Esc", setupBack},
		{"tab", "Tab", setupZone},
		{"shift+tab", "Shift+Tab", setupUnzone},
		{"pgup", "PgUp", setupPageUp},
		{"pgdown", "PgDn", setupPageDn},
		{"home", "Home", setupHome},
		{"end", "End", setupEnd},
		{"ctrl+t", "Ctrl+T", toggleMouse},
	}
)

// Esc undoes one step, whichever it is now: see model.escape.
const escKey, escShown = "esc", "Esc"

func (k keymap) action(key string) action {
	for _, b := range k {
		if b.key == key {
			return b.do
		}
	}
	return none
}

// shown is the first key that does something, as it is shown.
func (k keymap) shown(do action) string {
	for _, b := range k {
		if b.do == do {
			return label(b.shown, onMac)
		}
	}
	return ""
}

// of is how a key is shown.
func (k keymap) of(key string) string {
	for _, b := range k {
		if b.key == key {
			return label(b.shown, onMac)
		}
	}
	return ""
}

// onMac is whether the keys are named as on a Mac.
var onMac = runtime.GOOS == "darwin"

// macKeys are the names on a Mac of the keys that its keyboards do not have, or call
// otherwise. Ctrl is Ctrl there too.
var macKeys = strings.NewReplacer(
	"Ctrl+End", "Ctrl+Fn+→",
	"PgUp", "Fn+↑",
	"PgDn", "Fn+↓",
	"End", "Fn+→",
	"Home", "Fn+←",
	"Alt+", "Option+",
)

// label is how a key is named: as on a Mac, or as on any other keyboard.
func label(shown string, mac bool) string {
	if mac {
		return macKeys.Replace(shown)
	}
	return shown
}

// pair is two keys that go one way and the other, shown together: ←→, or Shift+↑↓.
func (k keymap) pair(one, other action) string {
	a, b := []rune(k.shown(one)), []rune(k.shown(other))
	same := 0
	for same < min(len(a), len(b))-1 && a[same] == b[same] {
		same++
	}
	return string(a) + string(b[same:])
}

// span is from one key to another: 1-2.
func (k keymap) span(first, last action) string { return k.shown(first) + "-" + k.shown(last) }

// hint is a key of the bottom bar.
type hint struct {
	key, label string
	short      string // the label where the bar has no room for it, if it has a shorter one
	do         action
	keep       bool // it is what the focus is on: it is never left out
	bare       bool // where nothing else makes room, its key alone, as "Enter"
}

// kept is a hint that is never left out of the bar.
func (h hint) kept() hint { h.keep = true; return h }

// stays is whether a hint is never left out: how to leave, the server, and what the
// focus is on.
func (h hint) stays() bool { return h.keep || h.do == quit || h.do == openMenu }

func (k keymap) hint(do action, label string) hint {
	return hint{key: k.shown(do), label: label, do: do}
}
