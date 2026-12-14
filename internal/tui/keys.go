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
	askForce
	yes
	no
	clearNote
	toggleMouse
	quit
	suspend
	sendLine
	previousLine
	nextLine
	editFilter
	nextLevel
	scrollUp
	scrollDown
	rowUp
	rowDown
	scrollToEnd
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
	everywhereKeys = keymap{
		{"ctrl+c", "^C", quit},
		{"ctrl+z", "^Z", suspend},
	}
	summaryKeys = keymap{
		{"1", "1", openSummary},
		{"2", "2", openConsole},
		{"a", "a", askStart},
		{"s", "s", askStop},
		{"r", "r", askRestart},
		{"f", "f", askForce},
		{"m", "m", toggleMouse},
		{"q", "q", quit},
		{"esc", "Esc", clearNote},
	}
	// While something is being asked, any other key takes the question away and does
	// nothing else: whoever presses it may be writing.
	questionKeys = keymap{
		{"y", "y", yes},
		{"n", "n", no},
		{"esc", "Esc", no},
	}
	// The rest of the keys of the console are text.
	consoleKeys = keymap{
		{"enter", "↵", sendLine},
		{"up", "↑", previousLine},
		{"down", "↓", nextLine},
		{"ctrl+f", "^F", editFilter},
		{"ctrl+l", "^L", nextLevel},
		{"pgup", "PgUp", scrollUp},
		{"pgdown", "PgDn", scrollDown},
		{"shift+up", "⇧↑", rowUp},
		{"shift+down", "⇧↓", rowDown},
		{"end", "End", scrollToEnd},
		{"ctrl+end", "^End", scrollToEnd},
		{"esc", "Esc", openSummary},
	}
	// While the filter is being written they come before those of the console.
	filterKeys = keymap{
		{"enter", "↵", sendLine},
		{"esc", "Esc", editFilter},
	}
)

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

// hint is a key of the bottom bar.
type hint struct {
	key, label string
	do         action
}

func (k keymap) hint(do action, label string) hint { return hint{k.shown(do), label, do} }
