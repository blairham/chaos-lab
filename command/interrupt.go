// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/blairham/chaos-lab/internal/host"
)

// stopPluginsOnSignal makes SIGINT and SIGTERM stop every plugin mgr started
// and exit (130 or 143, as a shell reports a process the signal killed), until
// disarm is called; calling it twice is safe. Without it the signal's default
// action ends this process alone, and the plugins it started would have to
// notice for themselves. run disarms it once its own handler, which cancels the
// run and tears the environment down, is armed.
func stopPluginsOnSignal(mgr *host.Manager) (disarm func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	stop := make(chan struct{})
	go func() {
		select {
		case sig := <-ch:
			mgr.Close()
			code := 128 + int(syscall.SIGTERM)
			if sig == os.Interrupt {
				code = 128 + int(syscall.SIGINT)
			}
			os.Exit(code)
		case <-stop:
		}
	}()
	return sync.OnceFunc(func() {
		signal.Stop(ch)
		close(stop)
	})
}
