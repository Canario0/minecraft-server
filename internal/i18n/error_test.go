// SPDX-License-Identifier: GPL-3.0-only

package i18n

import (
	"errors"
	"testing"
)

func TestError(t *testing.T) {
	cause := errors.New("disk on fire")
	e := NewError(cause, "backup.not_found", "x")
	if e.Error() != New("en").M(Message{Key: "backup.not_found", Args: []string{"x"}}) {
		t.Errorf("Error() = %q", e.Error())
	}
	if !errors.Is(e, cause) || e.Detail() != "disk on fire" {
		t.Errorf("cause lost: Detail %q", e.Detail())
	}
	if m := e.Message(); m.Key != "backup.not_found" || len(m.Args) != 1 || m.Args[0] != "x" {
		t.Errorf("Message() = %v", m)
	}
	if d := NewError(nil, "logs.busy").Detail(); d != "" {
		t.Errorf("Detail without cause = %q", d)
	}
}
