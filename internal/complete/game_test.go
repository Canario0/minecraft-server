// SPDX-License-Identifier: GPL-3.0-only

package complete

import (
	"archive/zip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// classStrings returns the string constants of a class file.
func classStrings(t *testing.T, b []byte) []string {
	t.Helper()
	if len(b) < 10 || binary.BigEndian.Uint32(b) != 0xCAFEBABE {
		t.Fatal("not a class")
	}
	n := int(binary.BigEndian.Uint16(b[8:]))
	utf := map[int]string{}
	var refs []int
	at := 10
	for k := 1; k < n; k++ {
		switch tag := b[at]; tag {
		case 1:
			l := int(binary.BigEndian.Uint16(b[at+1:]))
			utf[k] = string(b[at+3 : at+3+l])
			at += 3 + l
		case 3, 4, 9, 10, 11, 12, 17, 18:
			at += 5
		case 5, 6:
			at += 9
			k++
		case 7, 16, 19, 20:
			at += 3
		case 8:
			refs = append(refs, int(binary.BigEndian.Uint16(b[at+1:])))
			at += 3
		case 15:
			at += 4
		default:
			t.Fatalf("constant of tag %d", tag)
		}
	}
	var all []string
	for _, r := range refs {
		all = append(all, utf[r])
	}
	slices.Sort(all)
	return slices.Compact(all)
}

func readEntry(t *testing.T, z *zip.ReadCloser, name string) []byte {
	t.Helper()
	f, err := z.Open(name)
	must(t, err)
	defer f.Close()
	b, err := io.ReadAll(f)
	must(t, err)
	return b
}

// gameValues are where the game has the values that fixedValues has for each parser,
// and which of the strings of that class are values.
var gameValues = map[string]struct {
	class string
	value *regexp.Regexp
	upper bool // the class has them as names of constants, in capitals
}{
	"minecraft:gamemode":          {"net/minecraft/world/level/GameType.class", regexp.MustCompile(`^[a-z]+$`), false},
	"minecraft:entity_anchor":     {"net/minecraft/commands/arguments/EntityAnchorArgument$Anchor.class", regexp.MustCompile(`^[a-z]+$`), false},
	"minecraft:template_mirror":   {"net/minecraft/world/level/block/Mirror.class", regexp.MustCompile(`^[a-z_]+$`), false},
	"minecraft:template_rotation": {"net/minecraft/world/level/block/Rotation.class", regexp.MustCompile(`^[a-z0-9_]+$`), false},
	"minecraft:team_color":        {"net/minecraft/world/scores/TeamColor.class", regexp.MustCompile(`^[a-z_]+$`), false},
	"minecraft:scoreboard_slot":   {"net/minecraft/world/scores/DisplaySlot.class", regexp.MustCompile(`^[a-z_.]+$`), false},
	"minecraft:operation":         {"net/minecraft/commands/arguments/OperationArgument.class", regexp.MustCompile(`^[^a-z]+$`), false},
	"minecraft:swing_animation":   {"net/minecraft/world/item/SwingAnimationType.class", regexp.MustCompile(`^[a-z]+$`), false},
	"minecraft:heightmap":         {"net/minecraft/world/level/levelgen/Heightmap$Types.class", regexp.MustCompile(`^[A-Z_]+$`), true},
}

// The values that are written in mcsctl, and the selectors, are those of the game: of
// each game jar in MCSCTL_REAL_GAME_JAR, apart with commas, as the generator extracts
// it to versions/VERSION/server-VERSION.jar.
func TestValuesAreTheGames(t *testing.T) {
	jars := os.Getenv("MCSCTL_REAL_GAME_JAR")
	if jars == "" {
		t.Skip("MCSCTL_REAL_GAME_JAR is not set")
	}
	for jar := range strings.SplitSeq(jars, ",") {
		z, err := zip.OpenReader(jar)
		must(t, err)
		defer z.Close()
		for parser, where := range gameValues {
			found := classStrings(t, readEntry(t, z, where.class))
			var game []string
			for _, s := range found {
				if where.value.MatchString(s) {
					if where.upper {
						s = strings.ToLower(s)
					}
					if strings.HasSuffix(s, "_wg") {
						continue // of the generation of worlds, which the argument leaves out
					}
					game = append(game, s)
				}
			}
			slices.Sort(game)
			if ours := fixedValues[parser]; !slices.Equal(ours, game) {
				t.Errorf("%s %s: ours %q, the game's %q", jar, parser, ours, game)
			}
		}
		// Each selector is described in the language of the game, and each one that
		// is described is offered.
		var lang map[string]string
		must(t, json.Unmarshal(readEntry(t, z, "assets/minecraft/lang/en_us.json"), &lang))
		described := map[string]string{"nearestPlayer": "@p", "allPlayers": "@a", "randomPlayer": "@r", "self": "@s", "allEntities": "@e", "nearestEntity": "@n"}
		notSelectors := []string{"missing", "not_allowed", "unknown"}
		var game []string
		for key := range lang {
			name, ok := strings.CutPrefix(key, "argument.entity.selector.")
			if !ok || strings.Contains(name, ".") || slices.Contains(notSelectors, name) {
				continue
			}
			s, ok := described[name]
			if !ok {
				t.Errorf("%s: a selector that is not known: %s", jar, key)
			}
			game = append(game, s)
		}
		if ours := slices.Sorted(slices.Values(Selectors)); !slices.Equal(ours, slices.Sorted(slices.Values(game))) {
			t.Errorf("%s: ours %q, the game's %q", jar, ours, game)
		}
		if f, err := z.Open("net/minecraft/commands/arguments/selector/EntitySelectorParser.class"); err == nil {
			b, _ := io.ReadAll(f)
			f.Close()
			if !strings.Contains(string(b), "SELECTOR_NEAREST_ENTITY") {
				t.Errorf("%s: @n is not in the parser of selectors", jar)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	}
}
