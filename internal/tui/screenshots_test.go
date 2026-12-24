// SPDX-License-Identifier: GPL-3.0-only

//go:build screenshots

package tui

import (
	"fmt"
	"html"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/state"
)

const (
	shotWidth = 93 // the least with the names of the tabs whole in every language
	shotsDir  = "../../docs/images"
)

// TestScreenshots draws the pictures of the README: make screenshots.
func TestScreenshots(t *testing.T) {
	if err := os.MkdirAll(shotsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "es"} {
		for theme, dark := range map[string]bool{"dark": true, "light": false} {
			// Fixed, so that the pictures change only when the interface does.
			now := time.Date(2026, 6, 20, 21, 30, 0, 0, time.Local)
			r := newRig(t, exampleService(now, lang), lang, shotWidth, 12)
			r.mu.Lock()
			r.time = now
			r.mu.Unlock()
			background := color.Color(color.White)
			if dark {
				background = color.Black
			}
			r.send(tea.BackgroundColorMsg{Color: background})
			shoot := func(tab string) {
				name := fmt.Sprintf("%s.%s.%s.svg", tab, lang, theme)
				if err := os.WriteFile(filepath.Join(shotsDir, name), []byte(svg(r.raw(), r.m.height, dark)), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			r.until("a status", r.m.online)
			r.polled()
			r.shows("Ana, Luis")
			r.until("the mods", func() bool { return r.m.mods.loaded })
			shoot("summary")
			r.send(tea.WindowSizeMsg{Width: shotWidth, Height: 17})
			r.keys("4")
			r.shows("Lithium")
			r.keys("down", "u", "down", "space")
			shoot("mods")
			r.keys("5")
			r.until("the backups", func() bool { return r.m.backups.loaded })
			shoot("backups")
			r.keys("2")
			r.consoleSettled()
			r.types("whitelist add Eva")
			shoot("console")
		}
	}
}

func exampleService(now time.Time, lang string) *service {
	castle := map[string]string{"en": "Before the castle", "es": "Antes del castillo"}[lang]
	s := newService()
	s.st.Since, s.st.Started = now.Add(-76*time.Hour), now.Add(-77*time.Hour)
	s.st.LastBackup = &api.BackupBrief{ID: "20260620-163000-AAAAA", At: now.Add(-5 * time.Hour)}
	s.st.NextBackup = now.Add(19 * time.Hour)
	s.st.Updates = &api.UpdatesBrief{Mods: 1, Checked: now.Add(-time.Hour)}
	mod := func(name, file, version string) api.Mod {
		return api.Mod{Name: name, File: file, SHA512: file, Version: version, Project: name, Games: []string{"26.3"}}
	}
	lithium := mod("Lithium", "lithium-0.21.2.jar", "0.21.2")
	lithium.Update = &state.ModUpdate{File: lithium.File, Name: lithium.Name, From: "0.21.2", To: "0.21.3"}
	bluemap := mod("BlueMap", "bluemap-5.12.jar.disabled", "5.12")
	bluemap.Disabled = true
	s.modsOf().list = api.Mods{Loader: "fabric", Game: "26.3", Checked: now.Add(-time.Hour), Installed: []api.Mod{
		mod("Fabric API", "fabric-api-0.150.0.jar", "0.150.0"), lithium, bluemap,
		mod("FerriteCore", "ferritecore-9.0.0.jar", "9.0.0"),
		mod("Krypton", "krypton-0.3.1.jar", "0.3.1"),
		mod("Simple Voice Chat", "voicechat-2.6.6.jar", "2.6.6"),
	}}
	add := func(ago time.Duration, kind backup.Kind, name string, mb int64) {
		at := now.Add(-ago)
		s.backs().items = append(s.backs().items, backup.Info{
			ID: at.UTC().Format("20060102-150405") + "-AAAAA", Created: at, Kind: kind, Name: name, GameVersion: "26.3", Size: mb << 20,
		})
	}
	add(5*time.Hour, backup.Automatic, "", 412)
	add(29*time.Hour, backup.Automatic, "", 409)
	add(53*time.Hour, backup.Automatic, "", 407)
	add(80*time.Hour, backup.Manual, castle, 401)
	s.say(
		"[21:12:40] [Server thread/INFO]: Ana joined the game",
		"[21:14:02] [Server thread/INFO]: Luis joined the game",
		"[21:14:31] [Server thread/INFO]: <Ana> anyone seen my pickaxe?",
		"[21:15:10] [Server thread/INFO]: Luis has made the advancement [Diamonds!]",
		"[21:15:22] [Server thread/INFO]: <Luis> ... no",
		"[21:20:47] [Server thread/WARN]: Can't keep up! Is the server overloaded? Running 2043ms or 40 ticks behind",
		"[21:24:05] [Server thread/INFO]: Pepe joined the game",
		"[21:26:18] [Server thread/INFO]: Pepe was blown up by Creeper",
	)
	return s
}

const cellWidth, cellHeight, shotMargin = 9, 20, 16

// svg draws a frame of the interface. Lines and blocks are shapes, and each text has its
// width, so that it looks the same with any monospaced font.
func svg(frame string, rows int, dark bool) string {
	ink, paper, edge := "#23261f", "#fbfcf7", "#d9ddcd"
	if dark {
		ink, paper, edge = "#dfe3d6", "#171a14", "#3a4033"
	}
	screen := uv.NewScreenBuffer(shotWidth, rows)
	uv.NewStyledString(frame).Draw(screen, screen.Bounds())

	var b strings.Builder
	w, h := shotWidth*cellWidth+2*shotMargin, rows*cellHeight+2*shotMargin
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" font-family="ui-monospace,SFMono-Regular,Menlo,Consolas,'DejaVu Sans Mono',monospace" font-size="15">`+"\n", w, h, w, h)
	fmt.Fprintf(&b, `<rect x=".5" y=".5" width="%d" height="%d" rx="10" fill="%s" stroke="%s"/>`+"\n", w-1, h-1, paper, edge)
	for y := range rows {
		for x := 0; x < shotWidth; {
			first := screen.CellAt(x, y)
			end := x + 1
			if !shape(first.Content) {
				for end < shotWidth && !shape(screen.CellAt(end, y).Content) && screen.CellAt(end, y).Style.Equal(&first.Style) {
					end++
				}
			}
			var text strings.Builder
			for i := x; i < end; i++ {
				text.WriteString(screen.CellAt(i, y).Content)
			}
			drawRun(&b, text.String(), first.Style, x, y, end-x, ink, paper)
			x = end
		}
	}
	b.WriteString("</svg>\n")
	return b.String()
}

// shape is whether what a cell has is drawn alone: a symbol whose width depends on the font.
func shape(cell string) bool {
	return strings.ContainsAny(cell, "─│┌┐└┘├┤█░●◐▸▾✓☐☑←→↑↓")
}

func drawRun(b *strings.Builder, text string, style uv.Style, col, row, cells int, ink, paper string) {
	x, y, w := shotMargin+col*cellWidth, shotMargin+row*cellHeight, cells*cellWidth
	fg, bg := hex(style.Fg, ink), hex(style.Bg, paper)
	if style.Attrs&uv.AttrReverse != 0 {
		fg, bg = bg, fg
	}
	if bg != paper {
		fmt.Fprintf(b, `<rect x="%d" y="%d" width="%d" height="%d" fill="%s"/>`+"\n", x, y, w, cellHeight, bg)
	}
	midX, midY := float64(x)+cellWidth/2.0, y+cellHeight/2
	left, right := fmt.Sprintf("M%d %dH%v", x, midY, midX), fmt.Sprintf("M%v %dH%d", midX, midY, x+w)
	up, down := fmt.Sprintf("M%v %dV%d", midX, y, midY), fmt.Sprintf("M%v %dV%d", midX, midY, y+cellHeight)
	lines := map[string]string{
		"─": left + right, "│": up + down, "┌": right + down, "┐": left + down,
		"└": right + up, "┘": left + up, "├": up + down + right, "┤": up + down + left,
	}
	switch line := lines[text]; {
	case line != "":
		fmt.Fprintf(b, `<path d="%s" stroke="%s"/>`+"\n", line, fg)
	case text == "█" || text == "░":
		opacity := "1"
		if text == "░" {
			opacity = ".25"
		}
		fmt.Fprintf(b, `<rect x="%d" y="%d" width="%d" height="%d" fill="%s" opacity="%s"/>`+"\n", x, y+3, w, cellHeight-6, fg, opacity)
	case shape(text):
		fmt.Fprintf(b, `<text x="%v" y="%d" text-anchor="middle" fill="%s">%s</text>`+"\n", midX, y+15, fg, text)
	default:
		drawWords(b, text, style, x, y+15, fg)
	}
}

// drawWords writes each part between two or more spaces where it goes.
func drawWords(b *strings.Builder, text string, style uv.Style, x, y int, fg string) {
	weight := ""
	if style.Attrs&uv.AttrBold != 0 {
		weight = ` font-weight="bold"`
	}
	for at := 0; at < len(text); {
		part, _, _ := strings.Cut(text[at:], "  ")
		if word := strings.TrimSpace(part); word != "" {
			before := text[:at+strings.Index(part, word)]
			fmt.Fprintf(b, `<text x="%d" y="%d" textLength="%d" fill="%s"%s>%s</text>`+"\n",
				x+lipgloss.Width(before)*cellWidth, y, lipgloss.Width(word)*cellWidth, fg, weight, html.EscapeString(word))
		}
		at += len(part) + 2
	}
}

func hex(c color.Color, none string) string {
	if c == nil {
		return none
	}
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
}
