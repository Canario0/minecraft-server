package i18n

import (
	"regexp"
	"strings"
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

// What a test version can do to the world is said as the owner of the project wrote it.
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
