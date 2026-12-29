// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package environment

import (
	"context"
	"sync"

	"github.com/blairham/plugin-registry/host"
)

// Source finds the plugins the runtime launches (its runtime.Source) through
// a plugin registry host built on first use, so a run that launches no
// plugin never reads the lock.
type Source struct {
	Host func() (*host.Host, error)
	h    *host.Host
	mu   sync.Mutex
}

// Plugin returns the binary for address, pinning it in chaos-lab.lock first
// unless the lock is frozen.
func (s *Source) Plugin(ctx context.Context, address string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.h == nil {
		h, err := s.Host()
		if err != nil {
			return "", err
		}
		s.h = h
	}
	return s.h.Plugin(ctx, address)
}

// Built is the host, once a plugin was resolved through it; nil before.
func (s *Source) Built() *host.Host {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.h
}
