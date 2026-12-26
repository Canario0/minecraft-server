// SPDX-License-Identifier: GPL-3.0-only

package i18n

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

var verbs = regexp.MustCompile(`%[^%a-zA-Z]*[a-zA-Z]`)

func TestLanguagesHaveSameKeys(t *testing.T) {
	for k, en := range catalogues["en"] {
		es, ok := catalogues["es"][k]
		if !ok {
			t.Errorf("key %q missing in es", k)
			continue
		}
		if a, b := len(verbs.FindAllString(en, -1)), len(verbs.FindAllString(es, -1)); a != b {
			t.Errorf("key %q: %d verbs in en, %d in es", k, a, b)
		}
	}
	for k := range catalogues["es"] {
		if _, ok := catalogues["en"][k]; !ok {
			t.Errorf("key %q missing in en", k)
		}
	}
}

func TestMessageEntriesUseOnlyStringVerbs(t *testing.T) {
	for lang, cat := range catalogues {
		for k, v := range cat {
			for _, verb := range verbs.FindAllString(v, -1) {
				if !strings.HasSuffix(verb, "s") {
					t.Errorf("%s/%s: verb %q is not %%s", lang, k, verb)
				}
			}
		}
	}
}

// minecraft can choose or replace the paths of these texts, so none gives root a command with one.
func TestNoRootCommandOnPathsOfMinecraft(t *testing.T) {
	asRoot := regexp.MustCompile(`sudo( -u minecraft| systemctl restart mcsctl)?`)
	for lang, cat := range catalogues {
		for _, key := range []string{"backup.link_outside", "backup.dir_missing", "backup.dir_read_only", "backup.dir_unsafe", "mods.stuck", "cli.status_root_jars", "tui.mods.root_note"} {
			for _, sudo := range asRoot.FindAllString(cat[key], -1) {
				if sudo == "sudo" {
					t.Errorf("%s: %s: %s", lang, key, cat[key])
				}
			}
		}
		for _, key := range []string{"mods.stuck", "cli.status_root_jars", "tui.mods.root_note"} {
			if !strings.Contains(cat[key], "sudo -u minecraft") {
				t.Errorf("%s: %s: %s", lang, key, cat[key])
			}
		}
	}
	// A message of a service from before, or that it saved, has more arguments.
	if got := New("en").T("backup.dir_missing", "/srv/b", "/srv/b", "/srv/b"); strings.Contains(got, "EXTRA") {
		t.Error(got)
	}
}

func TestDetect(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	tests := []struct {
		name    string
		setting string
		env     map[string]string
		want    string
	}{
		{"auto spanish", "auto", map[string]string{"LANG": "es_ES.UTF-8"}, "es"},
		{"LC_ALL beats LANG", "auto", map[string]string{"LC_ALL": "C", "LANG": "es_ES.UTF-8"}, "en"},
		{"fixed beats env", "es", map[string]string{"LC_ALL": "C"}, "es"},
		{"fixed en beats env", "en", map[string]string{"LANG": "es_ES.UTF-8"}, "en"},
		{"nothing set", "auto", nil, "en"},
		{"unknown setting acts as auto", "fr", map[string]string{"LANG": "es_ES.UTF-8"}, "es"},
	}
	for _, tt := range tests {
		if got := Detect(tt.setting, env(tt.env)); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestPrinter(t *testing.T) {
	catalogues["en"]["test.hello"] = "hello %s"
	catalogues["es"]["test.hello"] = "hola %s"
	defer delete(catalogues["en"], "test.hello")
	defer delete(catalogues["es"], "test.hello")

	if got := New("en").T("test.hello", "x"); got != "hello x" {
		t.Errorf("en: %q", got)
	}
	if got := New("es").M(Message{Key: "test.hello", Args: []string{"x"}}); got != "hola x" {
		t.Errorf("es: %q", got)
	}
	if got := New("en").M(Message{Key: "no.such.key"}); got != "no.such.key" {
		t.Errorf("unknown key: %q", got)
	}
	if got := New("zz").T("test.hello", "x"); got != "hello x" {
		t.Errorf("unknown language should fall back to en: %q", got)
	}
}

// Whether the whitelist is enforced is said next to the whitelist being on. In Spanish
// "se aplica" and "no se aplica" read as if the list itself were on or off.
func TestWhitelistNoteSaysTheListIsOn(t *testing.T) {
	for key, want := range map[string]string{"settings.enforced": "obligatoria", "settings.not_enforced": "no obligatoria"} {
		text := es[key]
		if !strings.HasPrefix(text, want+":") && !strings.HasPrefix(text, want+" ") || strings.Contains(text, "aplica") {
			t.Errorf("%s: %q", key, text)
		}
	}
}

// What a test version can do to the world is said exactly so.
func TestTestVersionWarning(t *testing.T) {
	for lang, want := range map[string]string{
		"en": "Test versions can have bugs that damage the world, and a world opened with one may not open again with a normal version.",
		"es": "Las versiones de prueba pueden tener fallos que estropeen el mundo, y un mundo abierto con una de ellas puede no abrirse luego con una versión normal.",
	} {
		if got := map[string]map[string]string{"en": en, "es": es}[lang]["tui.setup.test_warning"]; got != want {
			t.Errorf("%s: %q", lang, got)
		}
	}
}

func TestReasonTranslatesErrorsOfTheSystem(t *testing.T) {
	erofs := &fs.PathError{Op: "mkdir", Path: "/var/lib/mcsctl/minecraft/x", Err: syscall.EROFS}
	link := &os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.EACCES}
	tests := []struct {
		err    error
		en, es string
	}{
		{erofs, "the file system is read-only", "el sistema de archivos es de solo lectura"},
		{fmt.Errorf("install: %w", erofs), "the file system is read-only", "el sistema de archivos es de solo lectura"},
		{link, "permission denied", "permiso denegado"},
		{os.NewSyscallError("write", syscall.ENOSPC), "no space is left on the disk", "no queda espacio en el disco"},
		{&fs.PathError{Op: "open", Path: "x", Err: syscall.ENOENT}, "it does not exist", "no existe"},
	}
	for _, tt := range tests {
		m := Message{Key: "loader.io", Args: []string{"/var/lib/mcsctl/minecraft", Reason(tt.err)}}
		if got, want := New("en").M(m), "cannot access /var/lib/mcsctl/minecraft: "+tt.en; got != want {
			t.Errorf("%v in en: got %q, want %q", tt.err, got, want)
		}
		if got, want := New("es").M(m), "no se puede acceder a /var/lib/mcsctl/minecraft: "+tt.es; got != want {
			t.Errorf("%v in es: got %q, want %q", tt.err, got, want)
		}
	}
}

func TestReasonKeepsWhatItCannotTranslate(t *testing.T) {
	if got := Reason(&fs.PathError{Op: "open", Path: "x", Err: errors.New("odd")}); got != "odd" {
		t.Errorf("got %q, want the text without the path", got)
	}
	if got := Reason(errors.New("odd")); got != "odd" {
		t.Errorf("got %q", got)
	}
}

func TestOnlyReasonsAreTranslatedInArguments(t *testing.T) {
	// A path or a name that looks like a key of another kind stays as it is.
	m := Message{Key: "loader.io", Args: []string{"loader.io", "os.unknown"}}
	if got, want := New("en").M(m), "cannot access loader.io: os.unknown"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReasonOfAnErrorOutsideTheTable(t *testing.T) {
	m := Message{Key: "error.other", Args: []string{Reason(&fs.PathError{Op: "rename", Path: "x", Err: syscall.EXDEV})}}
	en, es := New("en").M(m), New("es").M(m)
	if !strings.HasPrefix(en, "the system refused it (error ") || !strings.HasPrefix(es, "el sistema lo rechazó (error ") || strings.Contains(es, "cross-device") {
		t.Errorf("%q, %q", en, es)
	}
}

func TestReasonAtKeepsThePath(t *testing.T) {
	err := fmt.Errorf("save: %w", &fs.PathError{Op: "open", Path: "/var/lib/mcsctl/state.json", Err: syscall.ENOSPC})
	m := Message{Key: "supervisor.state_unsaved", Args: []string{ReasonAt(err)}}
	if got, want := New("es").M(m), "no se pudo guardar el estado: /var/lib/mcsctl/state.json: no queda espacio en el disco"; !strings.HasSuffix(got, "/var/lib/mcsctl/state.json: no queda espacio en el disco") {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := ReasonAt(errors.New("odd")); got != "odd" {
		t.Errorf("got %q", got)
	}
	if !IsReason(ReasonAt(err)) {
		t.Error("it is a reason")
	}
}

func TestReasonTranslatesErrorsOfTheNetwork(t *testing.T) {
	for errno, key := range map[syscall.Errno]string{
		syscall.ECONNREFUSED: "os.refused",
		syscall.ECONNRESET:   "os.reset",
		syscall.ENETUNREACH:  "os.no_network",
		syscall.EHOSTUNREACH: "os.no_route",
		syscall.ETIMEDOUT:    "os.timed_out",
	} {
		err := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", errno)}
		if got := Reason(err); got != key {
			t.Errorf("%v: got %q, want %q", err, got, key)
		}
	}
}

func TestKnownNeverGivesTheWordsOfTheSystem(t *testing.T) {
	if got := Known(&fs.PathError{Op: "open", Path: "x", Err: syscall.EACCES}); got != "os.permission" {
		t.Errorf("got %q, want os.permission", got)
	}
	for _, err := range []error{errors.New("odd"), &fs.PathError{Op: "open", Path: "x", Err: errors.New("odd")}} {
		got := Known(err)
		if !IsReason(got) {
			t.Errorf("%v: got %q, want a reason", err, got)
		}
		for _, lang := range []string{"en", "es"} {
			if text := New(lang).M(Message{Key: "error.other", Args: []string{got}}); strings.Contains(text, "odd") {
				t.Errorf("%s: %q has the words of the system", lang, text)
			}
		}
	}
}

func TestEmbeddedMessagesAreTranslated(t *testing.T) {
	why := Embed(Message{Key: "error.path", Args: []string{"server.properties", "os.no_space"}}, Message{Key: "error.other", Args: []string{"odd"}})
	m := Message{Key: "settings.not_applied", Args: []string{"motd", "New", why}}
	if got, want := New("es").M(m), "motd=New no se ha podido aplicar antes de arrancar Minecraft (server.properties: no queda espacio en el disco; odd); se intentará otra vez en el próximo arranque"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := New("en").M(Message{Key: "error.other", Args: []string{"\x1enot json"}}); got != "\x1enot json" {
		t.Errorf("got %q", got)
	}
}

func TestClip(t *testing.T) {
	for _, tt := range []struct {
		name, in string
		limit    int
		want     string
	}{
		{"short ASCII", "hello", 10, "hello"},
		{"exactly at the limit", "hello", 5, "hello"},
		{"cut ASCII", "hello world", 8, "hello…"},
		{"multibyte at the cut", "ab" + "ééé", 6, "ab…"},
		{"multibyte whole", "éé", 4, "éé"},
		{"limit smaller than the ellipsis", "hello", 2, ""},
		{"invalid in", "a\xffb", 10, "ab"},
		{"invalid at the cut", "abc\xff\xffdefgh", 6, "abc…"},
		{"emoji at the cut", "ab😀cd", 6, "ab…"},
		{"empty", "", 5, ""},
		{"limit 0", "hello", 0, ""},
		{"limit as the ellipsis", "hello", 3, "…"},
	} {
		if got := Clip(tt.in, tt.limit); got != tt.want || len(got) > tt.limit {
			t.Errorf("%s: Clip(%q, %d) = %q, want %q", tt.name, tt.in, tt.limit, got, tt.want)
		}
	}
}
