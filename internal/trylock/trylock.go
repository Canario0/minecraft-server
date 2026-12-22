// SPDX-License-Identifier: GPL-3.0-only

// Package trylock waits for a lock that is only offered through TryLock.
package trylock

import (
	"context"
	"time"
)

// Step is how long Wait sleeps between two tries.
const Step = 10 * time.Millisecond

// Wait calls try until it takes the lock. Before each try, it gives up with ctx's
// error, or with stop's if stop is not nil and returns one.
func Wait(ctx context.Context, try func() bool, stop func() error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if stop != nil {
			if err := stop(); err != nil {
				return err
			}
		}
		if try() {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(Step):
		}
	}
}
