// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build !unix

package hostwatch

// alive cannot ask the OS here, so a named host pid never counts as gone; the
// parent check still applies.
func alive(int) bool { return true }
