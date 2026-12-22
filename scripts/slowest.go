// SPDX-License-Identifier: GPL-3.0-only

//go:build ignore

// Slowest reads the output of go test -json and prints the slowest top-level tests and the
// time of each package:
//
//	go test -race -json -count=1 ./internal/daemon/ | go run scripts/slowest.go -n 20
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

func main() {
	n := flag.Int("n", 20, "how many tests to show")
	flag.Parse()
	if err := slowest(os.Stdin, os.Stdout, *n); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type event struct {
	Action  string
	Package string
	Test    string
	Elapsed float64
}

type result struct {
	pkg, test string
	seconds   float64
	failed    bool
}

// slowest writes the n slowest top-level tests, slowest first, then every package with its
// total. Subtests count inside their parent, which takes at least as long as the longest
// of them; lines that are not events are skipped.
func slowest(r io.Reader, w io.Writer, n int) error {
	var tests, pkgs []result
	// A test that returns before its parallel subtests says less than they take.
	longestSub := map[[2]string]float64{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var e event
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		if e.Action != "pass" && e.Action != "fail" && e.Action != "skip" {
			continue
		}
		res := result{pkg: e.Package, test: e.Test, seconds: e.Elapsed, failed: e.Action == "fail"}
		switch {
		case e.Test == "":
			pkgs = append(pkgs, res)
		case !strings.Contains(e.Test, "/"): // after its subtests
			key := [2]string{e.Package, e.Test}
			res.seconds = max(res.seconds, longestSub[key])
			delete(longestSub, key) // with -count, the next run is another
			tests = append(tests, res)
		default:
			top, _, _ := strings.Cut(e.Test, "/")
			key := [2]string{e.Package, top}
			longestSub[key] = max(longestSub[key], e.Elapsed)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	sort.SliceStable(tests, func(i, j int) bool { return tests[i].seconds > tests[j].seconds })
	if len(tests) > n {
		tests = tests[:n]
	}
	sort.SliceStable(pkgs, func(i, j int) bool { return pkgs[i].pkg < pkgs[j].pkg })
	table(w, tests, true)
	fmt.Fprintln(w)
	table(w, pkgs, false)
	return nil
}

func table(w io.Writer, rows []result, withTest bool) {
	pw, tw, sw := 0, 0, 0
	for _, r := range rows {
		pw = max(pw, len(r.pkg))
		tw = max(tw, len(r.test))
		sw = max(sw, len(fmt.Sprintf("%.2f", r.seconds)))
	}
	for _, r := range rows {
		line := fmt.Sprintf("%-*s  ", pw, r.pkg)
		if withTest {
			line += fmt.Sprintf("%-*s  ", tw, r.test)
		}
		line += fmt.Sprintf("%*.2f s", sw, r.seconds)
		if r.failed {
			line += "  FAIL"
		}
		fmt.Fprintln(w, line)
	}
}
