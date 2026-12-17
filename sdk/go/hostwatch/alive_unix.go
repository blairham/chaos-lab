// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package hostwatch

import (
	"errors"
	"syscall"
)

// alive reports whether pid exists. EPERM means it does, owned by someone
// else.
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
