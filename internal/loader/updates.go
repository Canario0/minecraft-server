// SPDX-License-Identifier: GPL-3.0-only

package loader

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/Canario0/minecraft-server/internal/instance"
)

// updater is a loader that has builds of its own, newer or older.
type updater interface {
	update(ctx context.Context, m instance.Manifest, ch Channel) (Release, bool, error)
}

// channelOf is the channel that m was installed with.
func channelOf(m instance.Manifest) Channel {
	if m.Unstable {
		return Unstable
	}
	return Stable
}

// LoaderUpdate finds a build of l for the game of m that is newer than the
// installed one. Vanilla has none.
func (c *Client) LoaderUpdate(ctx context.Context, l Loader, m instance.Manifest) (Release, bool, error) {
	u, ok := l.(updater)
	if !ok {
		return Release{}, false, nil
	}
	return u.update(ctx, m, channelOf(m))
}

// ResolveChange finds what moving the server of m to game takes. Going up is
// Resolve. Going down, Fabric keeps its loader if Fabric Meta offers it for
// game, and Paper takes a STABLE build, also for a test version of the game.
func (c *Client) ResolveChange(ctx context.Context, l Loader, m instance.Manifest, game string, ch Channel, down bool) (Release, error) {
	if !down {
		return l.Resolve(ctx, game, ch)
	}
	switch l := l.(type) {
	case fabric:
		keep, err := l.serves(ctx, game, m.LoaderVersion)
		if err != nil {
			return Release{}, err
		}
		if keep {
			return l.resolve(ctx, game, ch, m.LoaderVersion)
		}
	case paper:
		return l.resolve(ctx, game, ch, Stable)
	}
	return l.Resolve(ctx, game, ch)
}

// release splits a version of the form X.Y or X.Y.Z, all unsigned numbers, into
// its line X.Y and its patch Z, 0 for X.Y.
func release(v string) (line string, patch uint64, ok bool) {
	parts := strings.Split(v, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return "", 0, false
	}
	nums := make([]uint64, 3)
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return "", 0, false
		}
		nums[i] = n
	}
	return parts[0] + "." + parts[1], nums[2], true
}

// Hotfix returns the newest version of offered of the same X.Y line as game
// with a greater patch number.
func Hotfix(game string, offered []string) (string, bool) {
	line, patch, ok := release(game)
	if !ok {
		return "", false
	}
	best := ""
	for _, v := range offered {
		if l, p, ok := release(v); ok && l == line && p > patch {
			best, patch = v, p
		}
	}
	return best, best != ""
}

// Older says whether target comes after game in offered, newest first. It is
// false unless offered has both.
func Older(game, target string, offered []string) bool {
	g, t := slices.Index(offered, game), slices.Index(offered, target)
	return g >= 0 && t > g
}
