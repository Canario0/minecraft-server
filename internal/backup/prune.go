package backup

import (
	"errors"
	"slices"
	"sort"
)

// newest is a bounded set of the newest backups, as small records.
type newest struct {
	max   int
	items []Info // newest first; only ID and Created are kept
}

func (n *newest) add(c Info) {
	if n.max <= 0 {
		return
	}
	c = Info{ID: c.ID, Created: c.Created}
	at, _ := slices.BinarySearchFunc(n.items, c, order)
	if len(n.items) < n.max {
		n.items = slices.Insert(n.items, at, c)
	} else if at < n.max {
		n.items = slices.Insert(n.items[:n.max-1], at, c)
	}
}

func (n *newest) has(id string) bool {
	return slices.ContainsFunc(n.items, func(i Info) bool { return i.ID == id })
}

// Prune removes the temporary backups beyond the keepAutomatic newest automatic ones
// and the keepBeforeChange newest before-restore ones. It never removes a permanent
// backup, the newest valid one of all, or a protected ID; so at least one backup always
// stays. It reads the folder twice and holds only the IDs it keeps. It returns the IDs
// it removed, sorted.
func (s Store) Prune(keepAutomatic, keepBeforeChange int, protect ...string) (removed []string, err error) {
	auto := &newest{max: keepAutomatic}
	before := &newest{max: keepBeforeChange}
	last := &newest{max: 1}
	err = s.each(func(c Info) error {
		s.held(len(auto.items) + len(before.items) + len(last.items) + 1)
		last.add(c)
		if c.permanent() {
			return nil
		}
		switch c.Kind {
		case Automatic:
			auto.add(c)
		case BeforeRestore:
			before.add(c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Removed after each batch is read, so that what is read is not what is removed.
	var doomed []string
	flush := func() {
		for _, id := range doomed {
			if e := s.Delete(id); e != nil {
				if err == nil {
					err = e
				}
				continue
			}
			removed = append(removed, id)
		}
		doomed = doomed[:0]
	}
	walk := s.each(func(c Info) error {
		if c.permanent() || last.has(c.ID) || auto.has(c.ID) || before.has(c.ID) || slices.Contains(protect, c.ID) {
			return nil
		}
		doomed = append(doomed, c.ID)
		if len(doomed) >= batch {
			flush()
		}
		return nil
	})
	if walk != nil { // what was read last may be wrong: remove nothing more
		return removed, errors.Join(err, walk)
	}
	flush()
	sort.Strings(removed)
	return removed, err
}

// Freeable chooses temporary backups to remove to free need bytes: the oldest first,
// never a permanent one, the newest valid one or a protected ID. If all it may remove
// is not enough, it returns that, with bytes < need. It reads the folder once per page
// of MaxPage candidates, so a folder of n backups costs about n*k/MaxPage reads for k
// offered, and holds at most MaxPage of them. If the folder cannot be read it offers
// nothing.
func (s Store) Freeable(need uint64, protect ...string) (ids []string, bytes uint64) {
	if need == 0 {
		return nil, 0
	}
	last, ok, err := s.Newest()
	if err != nil {
		return nil, 0
	}
	var after Info // the newest one taken so far; each pass looks for those newer than it
	taken := false
	for bytes < need {
		var page []Info // oldest first
		err := s.each(func(c Info) error {
			if c.permanent() || (ok && c.ID == last.ID) || slices.Contains(protect, c.ID) || (taken && !newer(c, after)) {
				return nil
			}
			// Oldest first is the reverse of order.
			at, _ := slices.BinarySearchFunc(page, c, func(a, b Info) int { return -order(a, b) })
			if len(page) < MaxPage {
				page = slices.Insert(page, at, c)
			} else if at < MaxPage {
				page = slices.Insert(page[:MaxPage-1], at, c)
			}
			return nil
		})
		if err != nil {
			return nil, 0
		}
		if len(page) == 0 {
			return ids, bytes
		}
		for _, c := range page {
			ids = append(ids, c.ID)
			bytes += uint64(max(c.Size, 0))
			after, taken = c, true
			if bytes >= need {
				break
			}
		}
	}
	return ids, bytes
}
