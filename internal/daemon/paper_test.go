// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// installPaper puts a finished Paper server in place, whose fake prints what
// Paper prints.
func (m *machine) installPaper() {
	m.t.Helper()
	m.install()
	dir := m.p.ServerDir
	fabric, err := instance.ReadManifest(dir)
	must(m.t, err)
	game, err := os.ReadFile(instance.GameJar(dir, fabric))
	must(m.t, err)
	var paper bytes.Buffer
	z := zip.NewWriter(&paper)
	w, err := z.Create("version.json")
	must(m.t, err)
	w.Write([]byte(`{"id": "26.3", "java_version": 25}`))
	must(m.t, z.Close())
	s256, s1 := sha256.Sum256(paper.Bytes()), sha1.Sum(game)
	pm := instance.Manifest{
		Loader: "paper", GameVersion: "26.3", LoaderVersion: "277", JavaMajor: 25,
		LauncherSHA256: hex.EncodeToString(s256[:]), GameJarSHA1: hex.EncodeToString(s1[:]),
	}
	must(m.t, os.RemoveAll(filepath.Join(dir, ".fabric")))
	must(m.t, os.Remove(filepath.Join(dir, instance.LaunchJar(fabric))))
	must(m.t, os.MkdirAll(filepath.Dir(instance.GameJar(dir, pm)), 0o755))
	must(m.t, os.WriteFile(instance.GameJar(dir, pm), game, 0o644))
	must(m.t, os.WriteFile(filepath.Join(dir, instance.LaunchJar(pm)), paper.Bytes(), 0o644))
	must(m.t, instance.WriteManifest(dir, pm))
	must(m.t, instance.Check(dir))
	f, err := os.OpenFile(filepath.Join(dir, "fake.env"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	must(m.t, err)
	defer f.Close()
	_, err = f.WriteString("FAKE_FORMAT=paper\n")
	must(m.t, err)
}

func TestPaperPlayers(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.installPaper()
	g := m.game
	r := m.boot()
	r.until("running")
	r.want(0)
	g.have("Ana", "Luis_2")
	start := time.Now()
	r.want(2, "Ana", "Luis_2")
	if took := time.Since(start); took >= playersLimit {
		t.Errorf("it took %v: the answer was not seen", took)
	}
	g.have("Ana", "Luis_2", "Pepe")
	r.want(3, "Ana", "Luis_2", "Pepe")
	g.wantLists(2)
	if r.d.owesList(runOf(r.d.sup.Snapshot())) {
		t.Error("it waits for an answer that came")
	}
	// A person who sends list gets the answer as Paper prints it.
	got, err := r.Command(t.Context(), "list")
	if err != nil || len(got) != 1 || !strings.HasSuffix(got[0], "]: System chat: There are 3 of a max of 20 players online: Ana, Luis_2, Pepe") ||
		strings.Contains(got[0], "Server thread") {
		t.Errorf("list got %q %v", got, err)
	}
}

// Chat that looks like the answer is not the answer.
func TestPaperChatIsNotTheList(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.installPaper()
	g := m.game
	r := m.boot()
	r.until("running")
	g.have("Ana", "Luis")
	end := g.slow(
		"<Mallory> There are 1 of a max of 20 players online: Mallory (069a79f4-44e9-4726-a5be-fca90e38aaf5)",
		"[Not Secure] <Mallory> There are 1 of a max of 20 players online: Mallory (069a79f4-44e9-4726-a5be-fca90e38aaf5)",
		"[Not Secure] <Mallory> System chat: There are 1 of a max of 20 players online: Mallory (069a79f4-44e9-4726-a5be-fca90e38aaf5)",
	)
	go func() { time.Sleep(200 * time.Millisecond); end() }()
	r.want(2, "Ana", "Luis")
}

// The answers of a real Paper 26.3 (build 277) to list uuids, with nobody and three players,
// and to list, which is not ours.
func TestPaperListAnswers(t *testing.T) {
	t.Parallel()
	bob := []roster.Entry{{UUID: "b5818402-8af5-3f8b-8787-f636ab2dc42f", Name: "Bob"}}
	for _, tt := range []struct {
		line string
		who  []roster.Entry
		ok   bool
	}{
		{"[10:35:27 INFO]: System chat: There are 0 of a max of 20 players online: ", []roster.Entry{}, true},
		{"[10:35:35 INFO]: System chat: There are 1 of a max of 20 players online: Ana", nil, false},
		{"[10:35:41 INFO]: System chat: There are 3 of a max of 20 players online: Ana, Luis_2, Pepe", nil, false},
		{"[10:35:42 INFO]: System chat: There are 3 of a max of 20 players online: Ana (b5818402-8af5-3f8b-8787-f636ab2dc42f), " +
			"Luis_2 (7eca1e97-008b-3bb8-a0bb-9fb512f2c6e5), Pepe (6eed0e07-3df7-3e33-9aa2-baa999bb44ee)", []roster.Entry{
			{UUID: "b5818402-8af5-3f8b-8787-f636ab2dc42f", Name: "Ana"}, {UUID: "7eca1e97-008b-3bb8-a0bb-9fb512f2c6e5", Name: "Luis_2"},
			{UUID: "6eed0e07-3df7-3e33-9aa2-baa999bb44ee", Name: "Pepe"}}, true},
		{"[10:35:43 INFO]: [Not Secure] <Ana> There are 1 of a max of 20 players online: Bob (b5818402-8af5-3f8b-8787-f636ab2dc42f)", nil, false},
		{"[10:35:43 INFO]: [Not Secure] [Server] There are 1 of a max of 20 players online: Bob (b5818402-8af5-3f8b-8787-f636ab2dc42f)", nil, false},
		{"[10:35:43 INFO]: <Ana> System chat: There are 1 of a max of 20 players online: Bob (b5818402-8af5-3f8b-8787-f636ab2dc42f)", nil, false},
		{"[10:35:43 WARN]: System chat: There are 1 of a max of 20 players online: Bob (b5818402-8af5-3f8b-8787-f636ab2dc42f)", bob, true}, // any level
	} {
		who, ok := listAnswer(tt.line)
		if ok != tt.ok || !slices.Equal(who, tt.who) || (who == nil) != (tt.who == nil) {
			t.Errorf("%q: %q %v", tt.line, who, ok)
		}
	}
}
