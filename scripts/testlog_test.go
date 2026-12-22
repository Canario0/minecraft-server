// SPDX-License-Identifier: GPL-3.0-only

//go:build ignore

package main

import (
	"bytes"
	"strings"
	"testing"
)

// go test scripts/testlog.go scripts/testlog_test.go
func TestTestlog(t *testing.T) {
	in := strings.Join([]string{
		`{"Action":"start","Package":"a/slow"}`,
		`{"Action":"start","Package":"a/fast"}`,
		`{"Action":"output","Package":"a/slow","Test":"TestHang","Output":"=== RUN   TestHang\n"}`,
		`{"Action":"output","Package":"a/fast","Test":"TestOK","Output":"=== RUN   TestOK\n"}`,
		`go: downloading example.com/x v1.0.0`,
		`{"ImportPath":"a/broken [a/broken.test]","Action":"build-output","Output":"a/broken/x.go:1: syntax error\n"}`,
		`{"Action":"output","Package":"a/fast","Test":"TestOK","Output":"--- PASS: TestOK (0.00s)\n"}`,
		`{"Action":"pass","Package":"a/fast","Test":"TestOK"}`,
		`{"Action":"output","Package":"a/fast","Output":"ok  \ta/fast\t0.01s\n"}`,
		`{"Action":"pass","Package":"a/fast"}`,
		`{"Action":"output","Package":"a/slow","Output":"SIGQUIT: quit\n"}`,
		`{"Action":"output","Package":"a/slow","Output":"goroutine 1 [chan receive]:"}`,
	}, "\n")
	var out bytes.Buffer
	if err := testlog(strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	want := "" +
		"go: downloading example.com/x v1.0.0\n" +
		"a/broken/x.go:1: syntax error\n" +
		"=== RUN   TestOK\n--- PASS: TestOK (0.00s)\nok  \ta/fast\t0.01s\n" +
		"== a/slow did not end; what it printed:\n=== RUN   TestHang\nSIGQUIT: quit\ngoroutine 1 [chan receive]:"
	if out.String() != want {
		t.Errorf("got\n%q\nwant\n%q", out.String(), want)
	}
}
