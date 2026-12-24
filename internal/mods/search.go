// SPDX-License-Identifier: GPL-3.0-only

package mods

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/fetch"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
)

// PageSize is how many hits a search asks for, MaxOffset how far into the results it goes and
// MaxQuery how many runes of the text it sends.
const (
	PageSize  = 20
	MaxOffset = 1000
	MaxQuery  = 100
)

// Sizes of the texts of Modrinth that are shown, in bytes.
const (
	MaxTitle       = 64
	MaxNumber      = 64 // of a version
	maxDescription = 200
)

// Query is a search of mods for a loader and a game, from Offset.
type Query struct {
	Text, Loader, Game string
	Offset             int
}

// Hit is a project that a search found, its texts clean and short.
type Hit struct {
	ID, Slug, Title, Description, Author string
	Downloads                            int64
}

// Results are a page of hits, the total of the search and the offset the page is from.
type Results struct {
	Hits          []Hit
	Total, Offset int
}

var validName = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z_.-]{0,63}$`)

// ValidName reports whether s can be the id or slug of a project in a URL.
func ValidName(s string) bool { return validName.MatchString(s) && !strings.Contains(s, "..") }

// Clean is s on one line, without what a terminal would act on, cut to at most most bytes.
func Clean(s string, most int) string {
	oneLine := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	return i18n.Clip(oneLine(logs.Sanitize(oneLine(s))), most)
}

// wireHit is a project as Modrinth sends it in a search or alone.
type wireHit struct {
	ID          string `json:"project_id"`
	Alone       string `json:"id"`
	Slug        string `json:"slug"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Author      string `json:"author"`
	Downloads   int64  `json:"downloads"`
	Type        string `json:"project_type"`
	ServerSide  string `json:"server_side"`
}

// hit is w as a Hit; false if it is not whole or is for the client only.
func (w wireHit) hit() (Hit, bool) {
	h := Hit{ID: id(w.ID), Title: Clean(w.Title, MaxTitle), Description: Clean(w.Description, maxDescription),
		Author: Clean(w.Author, MaxTitle), Downloads: max(w.Downloads, 0)}
	if ValidName(w.Slug) {
		h.Slug = w.Slug
	}
	return h, h.ID != "" && h.Title != "" && w.ServerSide != "unsupported"
}

// Search finds mods or plugins of q.Loader for q.Game; hits for the client only are left out,
// so a page may have fewer than PageSize.
func (c *Client) Search(ctx context.Context, q Query) (Results, error) {
	loaders := Loaders(q.Loader)
	if loaders == nil {
		return Results{}, nil
	}
	categories := make([]string, len(loaders))
	for i, l := range loaders {
		categories[i] = "categories:" + l
	}
	kind := "project_type:mod"
	if q.Loader == "paper" {
		kind = "all_project_types:plugin"
	}
	offset := min(max(q.Offset, 0), MaxOffset) / PageSize * PageSize
	text := strings.TrimSpace(q.Text)
	if utf8.RuneCountInString(text) > MaxQuery {
		text = string([]rune(text)[:MaxQuery])
	}
	return c.search(ctx, text, [][]string{categories, {"versions:" + q.Game}, {kind}}, offset)
}

func (c *Client) search(ctx context.Context, text string, facets [][]string, offset int) (Results, error) {
	data, _ := json.Marshal(facets)
	query := url.Values{"query": {text}, "facets": {string(data)}, "limit": {strconv.Itoa(PageSize)},
		"index": {"relevance"}, "offset": {strconv.Itoa(offset)}}
	var answer struct {
		Hits  []json.RawMessage `json:"hits"`
		Total int               `json:"total_hits"`
	}
	if err := c.JSON(ctx, c.API+"/search?"+query.Encode(), &answer); err != nil {
		return Results{}, err
	}
	out := Results{Total: min(max(answer.Total, 0), MaxOffset+PageSize), Offset: offset}
	for _, raw := range answer.Hits[:min(len(answer.Hits), PageSize)] {
		var w wireHit
		if json.Unmarshal(raw, &w) != nil {
			continue
		}
		if h, ok := w.hit(); ok {
			out.Hits = append(out.Hits, h)
		}
	}
	return out, nil
}

// Project finds a mod or plugin by its id or slug, with its author; false if there is none or
// it is for the client only.
func (c *Client) Project(ctx context.Context, name string) (Hit, bool, error) {
	if !ValidName(name) {
		return Hit{}, false, nil
	}
	var w wireHit
	if err := c.JSON(ctx, c.API+"/project/"+url.PathEscape(name), &w); err != nil {
		if fetch.Status(err) == 404 {
			err = nil
		}
		return Hit{}, false, err
	}
	w.ID = w.Alone
	h, ok := w.hit()
	if !ok || w.Type != "mod" {
		return Hit{}, false, nil
	}
	found, err := c.search(ctx, "", [][]string{{"project_id:" + h.ID}}, 0)
	if err != nil {
		return Hit{}, false, err
	}
	if i := slices.IndexFunc(found.Hits, func(o Hit) bool { return o.ID == h.ID }); i >= 0 {
		h.Author = found.Hits[i].Author
	}
	return h, true, nil
}
