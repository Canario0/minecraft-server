package daemon

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/handoff"
	"github.com/Canario0/minecraft-server/internal/paths"
	"github.com/Canario0/minecraft-server/internal/state"
)

// Check reports whether this version understands the saved configuration and
// state. It changes nothing, not even to repair it, and needs no service. If a
// service is asking before it hands over, it also looks at what it would get from it,
// and answers in out.
func Check(p paths.Paths, out io.Writer) error { return check(p, os.Getuid(), out) }

func check(p paths.Paths, uid int, out io.Writer) error {
	if uid == 0 {
		return api.Fail(http.StatusForbidden, "daemon.root")
	}
	_, _, err := config.Load(p.Config)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err := errors.Join(err, checkState(statePath(p))); err != nil {
		return err
	}
	offer, err := handoff.Offered()
	if err != nil || offer == nil {
		return err
	}
	if _, err := readHandover(offer, offer.Files); err != nil {
		return err
	}
	return handoff.Accept(out)
}

func checkState(path string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return cannotUse(path, err)
	}
	var st *state.State // stays nil if the content is null
	err = json.Unmarshal(data, &st)
	if err == nil && st == nil {
		err = errors.New("null")
	}
	if err != nil {
		return api.Fail(http.StatusInternalServerError, "daemon.bad_state", path, err.Error())
	}
	return nil
}
