// SPDX-License-Identifier: GPL-3.0-only

//go:build ignore

// Testlog reads go test -json and prints what go test -v would, a package at a time: the
// output of each one when it ends, in the order in which they end, so that a package that
// hangs does not hold back the others. When its input ends it prints what it has of the
// packages that did not end, such as the stacks of a test binary that got SIGQUIT after
// go test itself was ended. Lines that are not JSON, like errors of go itself, are printed
// at once, as is what the build of a package says.
//
//	go test -json ./... | go run scripts/testlog.go
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

func main() {
	if err := testlog(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "testlog:", err)
		os.Exit(1)
	}
}

type event struct {
	Action  string
	Package string
	Test    string
	Output  string
}

func testlog(r io.Reader, w io.Writer) error {
	out := bufio.NewWriter(w)
	pending := map[string]*strings.Builder{}
	var order []string // of the packages in pending, as they began
	in := bufio.NewReader(r)
	for {
		line, err := in.ReadString('\n')
		if line != "" {
			var e event
			if json.Unmarshal([]byte(line), &e) != nil || e.Action == "" {
				out.WriteString(line)
			} else {
				switch {
				case e.Action == "build-output": // it comes before the tests run
					out.WriteString(e.Output)
				case e.Action == "output":
					b := pending[e.Package]
					if b == nil {
						b = &strings.Builder{}
						pending[e.Package] = b
						order = append(order, e.Package)
					}
					b.WriteString(e.Output)
				case e.Test == "" && (e.Action == "pass" || e.Action == "fail" || e.Action == "skip"):
					if b := pending[e.Package]; b != nil {
						out.WriteString(b.String())
						delete(pending, e.Package)
						order = slices.DeleteFunc(order, func(p string) bool { return p == e.Package })
					}
				}
			}
			if err := out.Flush(); err != nil {
				return err
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	for _, p := range order {
		fmt.Fprintf(out, "== %s did not end; what it printed:\n%s", p, pending[p].String())
	}
	return out.Flush()
}
