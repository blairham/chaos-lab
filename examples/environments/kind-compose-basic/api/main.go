// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command api is the sample service chaos-lab's scenarios fault: it serves
// / (its hostname), /ready (200 only while redis answers a read) and /write
// (200 only while redis accepts a SET, which a disk fault on redis refuses)
// on :8080.
// With -check it asks a running instance's /ready and exits 0 or 1, so the
// compose healthcheck needs no shell in the image.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

const addr = ":8080"

func main() {
	check := flag.Bool("check", false, "probe a running instance's /ready and exit")
	flag.Parse()
	if *check {
		os.Exit(probe("http://127.0.0.1" + addr + "/ready"))
	}
	redis := os.Getenv("REDIS_ADDR")
	if redis == "" {
		redis = "redis:6379"
	}
	host, _ := os.Hostname()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, host)
	})
	mux.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) {
		if err := read(r.Context(), redis); err != nil {
			http.Error(w, "redis: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ready")
	})
	mux.HandleFunc("/write", func(w http.ResponseWriter, r *http.Request) {
		if err := set(r.Context(), redis, "chaos-lab:write", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			http.Error(w, "redis: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "written")
	})
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Printf("api %s listening on %s, redis at %s", host, addr, redis)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// read is a read through redis: EXISTS on the key /write sets. Not PING:
// redis refuses PING as well as writes while it cannot persist (MISCONF), so
// PING would make readiness depend on the disk.
func read(ctx context.Context, redis string) error {
	return command(ctx, redis, "EXISTS chaos-lab:write", ":0", ":1")
}

// set writes key through redis, which refuses writes it cannot persist.
func set(ctx context.Context, redis, key, value string) error {
	return command(ctx, redis, "SET "+key+" "+value, "+OK")
}

// command sends one inline redis command and expects one of replies.
func command(ctx context.Context, redis, cmd string, replies ...string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", redis)
	if err != nil {
		return err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if _, err := conn.Write([]byte(cmd + "\r\n")); err != nil {
		return err
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return err
	}
	if !slices.Contains(replies, strings.TrimSpace(line)) {
		return fmt.Errorf("unexpected reply %q", strings.TrimSpace(line))
	}
	return nil
}

func probe(url string) int {
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(url) //nolint:noctx // a one-shot probe with a client timeout
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
