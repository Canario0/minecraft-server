package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/paths"
	"github.com/Canario0/minecraft-server/internal/state"
)

// Check reports whether this version understands the saved configuration and
// state. It changes nothing, not even to repair it, and needs no service.
func Check(p paths.Paths) error {
	_, _, err := config.Load(p.Config)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return errors.Join(err, checkState(statePath(p)))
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
