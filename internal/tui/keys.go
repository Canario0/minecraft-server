package tui

import (
	"runtime"
	"strings"
)

// action is something that can be done with a key or with the mouse.
type action int

const (
	none action = iota
	openSummary
	openConsole
	openSettings
	askStart
	askStop
	askRestart
	openMenu // of the server
	goToTabs
	previousTab
	nextTab
	enterTab
	leaveTabs
	previousButton
	nextButton
	pressButton
	closePopup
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
	settingUp       // the setting before
	settingDown     // the setting after
	previousSetting // the one before, or from the first one the tabs
	settingLess     // the value before
	settingMore     // the value after
	settingEnter    // edit a text or a number, or turn a box on or off
	settingToggle   // turn a box on or off
	keepSetting     // what is being written: to the draft
	cancelSetting   // what is being written: as it was
	saveSettings    // the whole draft
	discardSettings // the whole draft
	editFile        // server.properties, in the editor
	pickSetting     // with a click: which one is the button of its zone
	// In the onboarding.
	setupUp       // the option before
	setupDown     // the option after
	setupLess     // a smaller value
	setupMore     // a bigger value
	setupToggle   // mark or unmark a box
	setupNext     // the next step, or what the focus is on
	setupBack     // the step before
	nextField     // within a step
	previousField // within a step
	setupClick    // with a click: which one is the button of its zone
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
	}
	// In a pop-up. No letter does anything: whoever presses one may be writing.
	popupKeys = keymap{
		{"left", "←", previousButton},
		{"right", "→", nextButton},
		{"up", "↑", previousButton},
		{"down", "↓", nextButton},
		{"shift+tab", "Shift+Tab", previousButton},
		{"tab", "Tab", nextButton},
		{"\t", "Tab", nextButton}, // the same, if the terminal sends its text
		{"enter", "Enter", pressButton},
		{"esc", "Esc", closePopup},
	}
	// While the focus is on the tabs. The rest of the keys do nothing.
	tabKeys = keymap{
		{"left", "←", previousTab},
		{"right", "→", nextTab},
		{"shift+tab", "Shift+Tab", nextTab},
		{"tab", "Tab", leaveTabs},
		{"\t", "Tab", leaveTabs},
		{"enter", "Enter", enterTab},
		{"1", "1", openSummary},
		{"2", "2", openConsole},
		{"3", "3", openSettings},
	}
	// The keys of a tab. Shift+Tab is here, and not in the ones for everywhere, because in
	// a form it is the field before, and only from the first one the tabs.
	summaryKeys = keymap{
		{"1", "1", openSummary},
		{"2", "2", openConsole},
		{"3", "3", openSettings},
		{"a", "a", askStart},
		{"s", "s", askStop},
		{"r", "r", askRestart},
		{"m", "m", toggleMouse},
		{"q", "q", quit},
		{"shift+tab", "Shift+Tab", goToTabs},
	}
	// The rest of the keys of the console are text.
	consoleKeys = keymap{
		{"enter", "Enter", sendLine},
		{"up", "↑", previousLine},
		{"down", "↓", nextLine},
		{"ctrl+f", "Ctrl+F", editFilter},
		{"ctrl+l", "Ctrl+L", nextLevel},
		{"ctrl+t", "Ctrl+T", toggleMouse},
		{"pgup", "PgUp", scrollUp},
		{"pgdown", "PgDn", scrollDown},
		{"shift+up", "Shift+↑", rowsUp},
		{"shift+down", "Shift+↓", rowsDown},
		{"end", "End", scrollToEnd},
		{"ctrl+end", "Ctrl+End", scrollToEnd},
		{"shift+tab", "Shift+Tab", goToTabs},
		{"tab", "Tab", completeLine}, // it never leaves the Console: Shift+Tab does
		{"\t", "Tab", completeLine},  // the same, if the terminal sends its text
	}
	// The keys of the settings, while nothing is being written. None changes the server.
	settingsKeys = keymap{
		{"1", "1", openSummary},
		{"2", "2", openConsole},
		{"3", "3", openSettings},
		{"up", "↑", settingUp},
		{"down", "↓", settingDown},
		{"left", "←", settingLess},
		{"right", "→", settingMore},
		{"enter", "Enter", settingEnter},
		{"space", "Space", settingToggle},
		{"e", "e", editFile},
		{"tab", "Tab", settingDown},
		{"\t", "Tab", settingDown}, // the same, if the terminal sends its text
		{"shift+tab", "Shift+Tab", previousSetting},
		{"q", "q", quit},
	}
	// While a setting is being written the rest of the keys are text, and Esc leaves it
	// as it was.
	editKeys = keymap{
		{"enter", "Enter", keepSetting},
	}
	// What has been changed in the settings and is not saved, also while a setting is
	// being written. Discarding is not undone with a key: it is not a letter either.
	draftKeys = keymap{
		{"ctrl+o", "Ctrl+O", saveSettings},
		{"ctrl+r", "Ctrl+R", discardSettings},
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
		{"tab", "Tab", nextField},
		{"\t", "Tab", nextField}, // the same, if the terminal sends its text
		{"shift+tab", "Shift+Tab", previousField},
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
	do         action
	keep       bool // it is what the focus is on: it is never left out
}

// kept is a hint that is never left out of the bar.
func (h hint) kept() hint { h.keep = true; return h }

// stays is whether a hint is never left out: how to leave, the server, and what the
// focus is on.
func (h hint) stays() bool { return h.keep || h.do == quit || h.do == openMenu }

func (k keymap) hint(do action, label string) hint {
	return hint{key: k.shown(do), label: label, do: do}
}
