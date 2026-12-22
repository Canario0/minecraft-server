// SPDX-License-Identifier: GPL-3.0-only

package instance

import "regexp"

var nameRe = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)

// ValidPlayerName reports whether name can be a Minecraft player name.
func ValidPlayerName(name string) bool { return nameRe.MatchString(name) }
