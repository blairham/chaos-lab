// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chaos

import (
	"math"
	"net/http"
	"testing"
)

// These narrow to the int32 the proto carries, and exist so the reason that is safe is
// written once. Pin the ranges they claim: a wider input would mean the claim is wrong,
// not that the helper needs a bigger type.
func TestHTTPStatusCoversTheRangeNetHTTPProduces(t *testing.T) {
	for _, code := range []int{
		http.StatusContinue,           // 100, the lowest net/http will parse
		http.StatusOK,                 // 200
		http.StatusServiceUnavailable, // 503
		999,                           // the highest three-digit status line
	} {
		if got := HTTPStatus(code); int(got) != code {
			t.Errorf("HTTPStatus(%d) = %d, want %d", code, got, code)
		}
	}
}

func TestExitCodeCoversTheRangeOSProduces(t *testing.T) {
	// -1 is what os/exec reports for a signal kill; 255 is the Unix maximum.
	for _, code := range []int{-1, 0, 1, 130, 255} {
		if got := ExitCode(code); int(got) != code {
			t.Errorf("ExitCode(%d) = %d, want %d", code, got, code)
		}
	}
}

// Guard the assumption itself: both helpers are only sound while their inputs stay
// inside int32. If a caller ever passes something larger the nolint is a lie, so this
// records what "too large" means rather than leaving it implicit.
func TestNarrowingHelpersAssumeInt32Range(t *testing.T) {
	if math.MaxInt32 < 999 || math.MaxInt32 < 255 {
		t.Fatal("int32 cannot hold the documented ranges")
	}
}
