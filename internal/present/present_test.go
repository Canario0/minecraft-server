// SPDX-License-Identifier: GPL-3.0-only

package present

import (
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

func TestOlderVersion(t *testing.T) {
	for _, tt := range []struct {
		service, cli string
		want         bool
	}{
		{"1.2.3", "1.2.4", true}, {"v1.2.3", "1.10.0", true}, {"1.9.0", "v2.0.0", true},
		{"1.2.3", "1.2.3", false}, {"v1.2.3", "1.2.3", false}, {"1.3.0", "1.2.9", false}, {"1.10.0", "1.9.0", false},
		{"dev", "1.2.3", false}, {"1.2.3", "dev", false}, {"", "1.2.3", false}, {"1.2.3", "bbe96c2", false},
		{"v1.2.3", "v1.2.3-4-gbbe96c2", false}, {"v1.2.3", "v1.2.4-dirty", false}, {"v1.2.3-4-gbbe96c2", "v1.2.4", false},
		{"1.2", "1.3", false}, {"1.2.3", "1.2.-4", false}, {"1.2.3", "1.2.+4", false}, {"1.2.3", "1.2.99999999999999999999", false},
	} {
		if got := OlderVersion(tt.service, tt.cli); got != tt.want {
			t.Errorf("%s and %s: %v", tt.service, tt.cli, got)
		}
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Hour: "0s", 59 * time.Second: "59s", time.Minute: "1m", 59*time.Minute + 59*time.Second: "59m",
		time.Hour: "1h", 25*time.Hour + time.Minute: "1d 1h", 48 * time.Hour: "2d", 400 * 24 * time.Hour: "400d",
	} {
		if got := Duration(d, ""); got != want {
			t.Errorf("%v: %s", d, got)
		}
	}
	if got := Duration(76*time.Hour, " "); got != "3 d 4 h" {
		t.Errorf("with spaces: %s", got)
	}
}

// Something is never shown as nothing.
func TestGigabytes(t *testing.T) {
	for n, want := range map[uint64]string{
		6 << 30: "6", 31 * (1 << 30) / 10: "3,1", 512 << 20: "0,5", 5 << 20: "<0,1", 1: "<0,1", 0: "0",
	} {
		if got := Gigabytes(i18n.New("es"), n); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
}

// Sizes are in binary units, MB under a gigabyte and GB with one decimal, with the
// decimal mark of the language.
func TestBytes(t *testing.T) {
	en, es := i18n.New("en"), i18n.New("es")
	for _, tt := range []struct {
		n      int64
		en, es string
	}{
		{412 << 20, "412 MB", "412 MB"}, {1288490189, "1.2 GB", "1,2 GB"}, {0, "0 MB", "0 MB"},
		{1, "<1 MB", "<1 MB"}, {-5, "0 MB", "0 MB"}, {2 << 30, "2 GB", "2 GB"}, {(1 << 30) - 1, "1 GB", "1 GB"},
		{100 << 30, "100 GB", "100 GB"}, {1023<<20 + 1<<19, "1 GB", "1 GB"}, {1023 << 20, "1023 MB", "1023 MB"},
	} {
		if got := en.Bytes(tt.n); got != tt.en {
			t.Errorf("%d in English: %q, want %q", tt.n, got, tt.en)
		}
		if got := es.Bytes(tt.n); got != tt.es {
			t.Errorf("%d in Spanish: %q, want %q", tt.n, got, tt.es)
		}
	}
}

// A size that the service puts in a message is written in the language of whoever reads it.
func TestBytesInAMessage(t *testing.T) {
	m := i18n.Message{Key: "error.other", Args: []string{i18n.Size(1288490189)}}
	if got := i18n.New("es").M(m); !strings.Contains(got, "1,2 GB") {
		t.Errorf("%q", got)
	}
	if n, ok := i18n.SizeOf(m.Args[0]); !ok || n != 1288490189 {
		t.Errorf("%d %v", n, ok)
	}
	if _, ok := i18n.SizeOf("12"); ok {
		t.Error("a plain number is not a size")
	}
}

func TestDiffering(t *testing.T) {
	for _, c := range []struct {
		version, other string
		width          int
		want           string
	}{
		{"0.6.13+1.21.4", "0.6.14+1.21.4", 20, "0.6.13+1.21.4"},
		{"mc1.21.4-0.6.13-fabric", "mc1.21.4-0.6.14-fabric", 14, "…13-fabric"},
		{"mc1.21.4-0.6.13-fabric", "mc1.21.4-0.6.14-fabric", 8, "…13-fab…"},
		{"mc1.21.4-0.6.13", "mc1.21.4-0.6.13", 6, "…13"},
		{"abcdefgh", "zzz", 5, "abcd…"},
		{"abcdefgh", "zzz", 0, ""},
	} {
		if got := Differing(c.version, c.other, c.width); got != c.want {
			t.Errorf("Differing(%q, %q, %d) = %q, want %q", c.version, c.other, c.width, got, c.want)
		}
	}
}

// An update that leaves the jar disabled says whether it was on.
func TestModLineOfADisabledUpdate(t *testing.T) {
	for _, tt := range []struct {
		lang, file, want string
	}{
		{"en", "lithium.jar", "Lithium 0.1 → 0.2, disabled"},
		{"es", "lithium.jar", "Lithium 0.1 → 0.2, desactivado"},
		{"en", "lithium.jar.disabled", "Lithium 0.1 → 0.2, stays disabled"},
		{"es", "lithium.jar.disabled", "Lithium 0.1 → 0.2, sigue desactivado"},
	} {
		m := state.ModUpdate{File: tt.file, Name: "Lithium", From: "0.1", To: "0.2", Disabled: true}
		if got := ModLine(i18n.New(tt.lang), m); got != tt.want {
			t.Errorf("%s %s: %q", tt.lang, tt.file, got)
		}
	}
}

// A plan that goes back to an older version warns of it, and a mod added says so.
func TestModsPlanLinesDowngrade(t *testing.T) {
	for _, lang := range []string{"en", "es"} {
		p := i18n.New(lang)
		plan := api.ModsPlan{Downgrade: true, Updates: []state.ModUpdate{
			{Project: "AaAa", Name: "Alpha", To: "3.0", Added: true},
			{Project: "BbBb", Name: "Beta", To: "1.0", Dependency: true},
		}}
		lines, warnings := ModsPlanLines(p, plan)
		if want := []string{p.T("cli.mods_added", "Alpha", "3.0"), p.T("cli.update_dependency", "Beta")}; strings.Join(lines, "|") != strings.Join(want, "|") {
			t.Errorf("%s lines %q", lang, lines)
		}
		if len(warnings) != 1 || warnings[0] != p.T("mods.downgrade") {
			t.Errorf("%s warnings %q", lang, warnings)
		}
	}
	if got := i18n.New("es").T("mods.downgrade"); got != "Bajar de versión puede romper lo que el mod guardó en el mundo" {
		t.Errorf("es %q", got)
	}
	if got := i18n.New("es").T("cli.mods_added", "A", "1"); got != "añadir A 1" {
		t.Errorf("es %q", got)
	}
}

// A jar sent up says its version, and the jar it replaces.
func TestModLineOfAnUpload(t *testing.T) {
	for _, tt := range []struct {
		lang, file, to, want string
	}{
		{"es", "foo-1.0.0.jar", "2.0.0", "añadir Foo 2.0.0, en lugar de foo-1.0.0.jar"},
		{"en", "foo-1.0.0.jar", "2.0.0", "add Foo 2.0.0, instead of foo-1.0.0.jar"},
		{"es", "", "2.0.0", "añadir Foo 2.0.0"},
		{"en", "", "", "add Foo"},
		{"es", "foo-1.0.0.jar", "", "añadir Foo, en lugar de foo-1.0.0.jar"},
	} {
		m := state.ModUpdate{File: tt.file, Name: "Foo", To: tt.to, Added: true}
		if got := ModLine(i18n.New(tt.lang), m); got != tt.want {
			t.Errorf("%s %q %q: %q", tt.lang, tt.file, tt.to, got)
		}
	}
}

// An add of a mod that is there, disabled, says so.
func TestWhyAlreadyOff(t *testing.T) {
	for lang, want := range map[string]string{"en": "it is there already, disabled", "es": "ya está, desactivado"} {
		if got := Why(i18n.New(lang), "already_off", ""); got != want {
			t.Errorf("%s %q", lang, got)
		}
	}
}

func TestDownloads(t *testing.T) {
	for _, tt := range []struct {
		n      int64
		en, es string
	}{
		{-5, "0", "0"}, {0, "0", "0"}, {999, "999", "999"}, {1000, "1.0K", "1,0K"}, {1234, "1.2K", "1,2K"}, {45600, "45K", "45K"}, {45450, "45K", "45K"}, {999_500, "999K", "999K"}, {999_999, "999K", "999K"}, {999_999_999, "999M", "999M"},
		{999_400, "999K", "999K"}, {1_234_567, "1.2M", "1,2M"}, {250_000_000, "250M", "250M"}, {3_400_000_000, "3.4G", "3,4G"},
	} {
		if got := Downloads(i18n.New("en"), tt.n); got != tt.en {
			t.Errorf("%d en: %q", tt.n, got)
		}
		if got := Downloads(i18n.New("es"), tt.n); got != tt.es {
			t.Errorf("%d es: %q", tt.n, got)
		}
	}
}

// A service of another version may not say how many are kept.
func TestScheduleWithoutHowManyAreKept(t *testing.T) {
	l := api.BackupList{Every: 24 * time.Hour}
	if got := Schedule(i18n.New("en"), l, time.Now()); got != "Every 1 d" {
		t.Errorf("%q", got)
	}
	l.Keep = 3
	if got := Schedule(i18n.New("en"), l, time.Now()); got != "Every 1 d · 3 temporary kept" {
		t.Errorf("%q", got)
	}
}
