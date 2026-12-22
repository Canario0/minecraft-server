// SPDX-License-Identifier: GPL-3.0-only

//go:build ignore

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestSlowest(t *testing.T) {
	in := strings.Join([]string{
		`{"Action":"run","Package":"a/p","Test":"TestFast"}`,
		`{"Action":"pass","Package":"a/p","Test":"TestFast/parallel/deeper","Elapsed":1.5}`,
		`{"Action":"pass","Package":"a/p","Test":"TestFast","Elapsed":0.5}`,
		`{"Action":"pass","Package":"a/p","Test":"TestFast","Elapsed":0.25}`,
		`{"Action":"pass","Package":"a/q","Test":"TestSlow","Elapsed":12.25}`,
		`{"Action":"output","Package":"a/q","Output":"not json at all\n"}`,
		`{"Action":"fail","Package":"a/p","Test":"TestMiddle","Elapsed":3}`,
		`{"Action":"pass","Package":"a/p","Test":"TestMiddle/sub","Elapsed":2.9}`,
		`{"Action":"fail","Package":"a/p","Elapsed":4.1}`,
		`{"Action":"pass","Package":"a/q","Elapsed":13}`,
	}, "\n")
	var out bytes.Buffer
	if err := slowest(strings.NewReader(in+"\ngarbage line\n"), &out, 4); err != nil {
		t.Fatal(err)
	}
	want := "" +
		"a/q  TestSlow    12.25 s\n" +
		"a/p  TestMiddle   3.00 s  FAIL\n" +
		"a/p  TestFast     1.50 s\n" +
		"a/p  TestFast     0.25 s\n" +
		"\n" +
		"a/p   4.10 s  FAIL\n" +
		"a/q  13.00 s\n"
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
}
