// SPDX-License-Identifier: GPL-3.0-only

package ping

import (
	"bufio"
	"bytes"
	"testing"
)

// An answer of any server is read or refused, and never gives numbers below zero.
func FuzzAnswer(f *testing.F) {
	json := `{"players":{"online":3,"max":20}}`
	f.Add(append([]byte{byte(len(json) + 2), 0, byte(len(json))}, json...))
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0x0f})
	f.Add([]byte{0})
	f.Fuzz(func(t *testing.T, data []byte) {
		body, err := readStatus(bufio.NewReader(bytes.NewReader(data)))
		if err != nil {
			return
		}
		if r, err := parse(body); err == nil && (r.Online < 0 || r.Max < 0) {
			t.Errorf("%q gives %+v", data, r)
		}
	})
}
