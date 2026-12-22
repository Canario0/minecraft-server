// SPDX-License-Identifier: GPL-3.0-only

package config

import "time"

// InWindow reports whether t, in local time, is inside window (updates.window).
func InWindow(window string, t time.Time) bool { return inWindow(window, t, time.Local) }

// inWindow compares the minutes of the day of t in loc. The end is not inside;
// an end before the start crosses midnight, and an equal one is the whole day.
// An invalid window is never inside.
func inWindow(window string, t time.Time, loc *time.Location) bool {
	if !windowRe.MatchString(window) {
		return false
	}
	start, end := minutes(window[:5]), minutes(window[6:])
	t = t.In(loc)
	now := t.Hour()*60 + t.Minute()
	switch {
	case start == end:
		return true
	case start < end:
		return now >= start && now < end
	}
	return now >= start || now < end
}

// minutes is the minute of the day of a valid "HH:MM".
func minutes(hhmm string) int {
	return int(hhmm[0]-'0')*600 + int(hhmm[1]-'0')*60 + int(hhmm[3]-'0')*10 + int(hhmm[4]-'0')
}
