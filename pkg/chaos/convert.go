// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chaos

// Narrowing helpers for values this proto carries as int32.
//
// Each exists so the reason a conversion cannot overflow is written down once, next to
// the conversion, instead of being restated at every call site — the targets do these
// same two narrowings seven times between them. gosec's G115 cannot see the bounds
// (they come from net/http and from the OS), so the nolint lives here too, on the one
// line that actually knows why it is safe.

// HTTPStatus narrows a net/http status code to the int32 the proto carries.
//
// Cannot overflow: net/http fails a response whose status line is not three digits
// (see http.ReadResponse), so a code that reaches here is between 100 and 999.
func HTTPStatus(code int) int32 {
	return int32(code) //nolint:gosec // G115: net/http guarantees a 3-digit status
}

// ExitCode narrows a process exit status to the int32 the proto carries.
//
// Cannot overflow: a Unix exit status is 0-255, and os/exec reports -1 when the child
// was killed by a signal rather than exiting, so the range is -1..255.
func ExitCode(code int) int32 {
	return int32(code) //nolint:gosec // G115: an exit status is -1..255
}
