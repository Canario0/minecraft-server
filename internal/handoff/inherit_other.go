// SPDX-License-Identifier: GPL-3.0-only

//go:build !linux

package handoff

import "errors"

func closeOnExecFrom3() error { return errors.ErrUnsupported }
