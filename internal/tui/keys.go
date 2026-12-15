package tui

// action is something that can be done with a key or with the mouse.
type action int

const (
	none action = iota
	openSummary
	openConsole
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
		{"ctrl+c", "^C", quit},
		{"ctrl+z", "^Z", suspend},
	}
	// In every tab, also while something is being written. A pop-up gets its own keys and
	// none of the following.
	everywhereKeys = keymap{
		{"ctrl+s", "^S", openMenu},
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
		{"enter", "↵", pressButton},
		{"esc", "Esc", closePopup},
	}
	// While the focus is on the tabs. The rest of the keys do nothing.
	tabKeys = keymap{
		{"left", "←", previousTab},
		{"right", "→", nextTab},
		{"shift+tab", "Shift+Tab", nextTab},
		{"tab", "Tab", leaveTabs},
		{"\t", "Tab", leaveTabs},
		{"enter", "↵", enterTab},
		{"1", "1", openSummary},
		{"2", "2", openConsole},
	}
	// The keys of a tab. Shift+Tab is here, and not in the ones for everywhere, because in
	// a form it is the field before, and only from the first one the tabs.
	summaryKeys = keymap{
		{"1", "1", openSummary},
		{"2", "2", openConsole},
		{"a", "a", askStart},
		{"s", "s", askStop},
		{"r", "r", askRestart},
		{"m", "m", toggleMouse},
		{"q", "q", quit},
		{"shift+tab", "Shift+Tab", goToTabs},
	}
	// The rest of the keys of the console are text.
	consoleKeys = keymap{
		{"enter", "↵", sendLine},
		{"up", "↑", previousLine},
		{"down", "↓", nextLine},
		{"ctrl+f", "^F", editFilter},
		{"ctrl+l", "^L", nextLevel},
		{"ctrl+t", "^T", toggleMouse},
		{"pgup", "PgUp", scrollUp},
		{"pgdown", "PgDn", scrollDown},
		{"shift+up", "Shift+↑", rowsUp},
		{"shift+down", "Shift+↓", rowsDown},
		{"end", "End", scrollToEnd},
		{"ctrl+end", "^End", scrollToEnd},
		{"shift+tab", "Shift+Tab", goToTabs},
		{"tab", "Tab", completeLine}, // it never leaves the Console: Shift+Tab does
		{"\t", "Tab", completeLine},  // the same, if the terminal sends its text
	}

	// The keys of the onboarding. What is not here is text, if a field takes it. No
	// letter does anything else: whoever presses one may be writing a name.
	setupKeys = keymap{
		{"up", "↑", setupUp},
		{"down", "↓", setupDown},
		{"left", "←", setupLess},
		{"right", "→", setupMore},
		{"space", "Space", setupToggle},
		{"enter", "↵", setupNext},
		{"esc", "Esc", setupBack},
		{"tab", "Tab", nextField},
		{"\t", "Tab", nextField}, // the same, if the terminal sends its text
		{"shift+tab", "Shift+Tab", previousField},
		{"ctrl+t", "^T", toggleMouse},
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
			return b.shown
		}
	}
	return ""
}

// of is how a key is shown.
func (k keymap) of(key string) string {
	for _, b := range k {
		if b.key == key {
			return b.shown
		}
	}
	return ""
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
}

func (k keymap) hint(do action, label string) hint { return hint{k.shown(do), label, do} }
