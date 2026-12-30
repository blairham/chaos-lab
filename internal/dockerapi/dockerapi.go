// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package dockerapi is the small part of the Docker Engine API the docker
// Target speaks, over net/http: no Docker SDK, never the docker CLI, and
// never the active Docker context. The endpoint always comes from the
// session (engine.DockerEndpoint).
package dockerapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/blairham/stack-spec/engine"
)

// ErrNotFound is a container, image or exec the daemon does not have.
var ErrNotFound = errors.New("dockerapi: not found")

// ErrConflict is a request the object's state refuses: exec in a paused
// container, pausing a stopped one.
var ErrConflict = errors.New("dockerapi: conflict")

// Client talks to one Docker daemon.
type Client struct {
	http *http.Client
	dial func(ctx context.Context) (net.Conn, error)
	base string
	host string
}

// New returns a client for ep: a unix socket, or tcp with TLS verified when
// ep.TLS is set.
func New(ep engine.DockerEndpoint) (*Client, error) {
	u, err := url.Parse(ep.Host)
	if err != nil {
		return nil, fmt.Errorf("dockerapi: host %q: %w", ep.Host, err)
	}
	tr := &http.Transport{Proxy: nil, IdleConnTimeout: 30 * time.Second}
	c := &Client{http: &http.Client{Transport: tr}}
	var d net.Dialer
	switch u.Scheme {
	case "unix":
		path := u.Path
		if path == "" {
			return nil, fmt.Errorf("dockerapi: host %q names no socket", ep.Host)
		}
		c.dial = func(ctx context.Context) (net.Conn, error) { return d.DialContext(ctx, "unix", path) }
		c.base, c.host = "http://docker", "docker"
	case "tcp":
		if u.Host == "" {
			return nil, fmt.Errorf("dockerapi: host %q names no address", ep.Host)
		}
		c.host = u.Host
		c.dial = func(ctx context.Context) (net.Conn, error) { return d.DialContext(ctx, "tcp", u.Host) }
		c.base = "http://" + u.Host
		if ep.TLS != nil {
			// The dialer speaks TLS: the transport sends plain HTTP over it.
			if c.dial, err = tlsDial(c.dial, ep.TLS, u.Host); err != nil {
				return nil, err
			}
		}
	default:
		return nil, fmt.Errorf("dockerapi: %q in %q is not supported (unix and tcp are)", u.Scheme, ep.Host)
	}
	tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) { return c.dial(ctx) }
	return c, nil
}

// tlsDial wraps plain in a TLS client checking the daemon's certificate
// against hostport's host.
func tlsDial(
	plain func(context.Context) (net.Conn, error), t *engine.DockerTLS, hostport string,
) (func(context.Context) (net.Conn, error), error) {
	cfg, err := tlsConfig(t)
	if err != nil {
		return nil, err
	}
	cfg.ServerName = hostport
	if h, _, serr := net.SplitHostPort(hostport); serr == nil {
		cfg.ServerName = h
	}
	return func(ctx context.Context) (net.Conn, error) {
		conn, derr := plain(ctx)
		if derr != nil {
			return nil, derr
		}
		tc := tls.Client(conn, cfg)
		if herr := tc.HandshakeContext(ctx); herr != nil {
			_ = conn.Close() //nolint:errcheck // the handshake error is the one to report
			return nil, herr
		}
		return tc, nil
	}, nil
}

func tlsConfig(t *engine.DockerTLS) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if len(t.CA) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(t.CA) {
			return nil, errors.New("dockerapi: the TLS CA holds no PEM certificate")
		}
		cfg.RootCAs = pool
	}
	switch {
	case len(t.Cert) > 0 && len(t.Key) > 0:
		pair, err := tls.X509KeyPair(t.Cert, t.Key)
		if err != nil {
			return nil, fmt.Errorf("dockerapi: the TLS client certificate: %w", err)
		}
		cfg.Certificates = []tls.Certificate{pair}
	case len(t.Cert) > 0 || len(t.Key) > 0:
		return nil, errors.New("dockerapi: a TLS client certificate needs both its cert and key")
	}
	return cfg, nil
}

// Close releases idle connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// maxBody bounds what one reply takes from the daemon.
const maxBody = 16 << 20

// do sends a request and returns the body of a 2xx reply. 404 is
// ErrNotFound and 409 ErrConflict, each with the daemon's message.
func (c *Client) do(ctx context.Context, method, path string, q url.Values, in any) ([]byte, error) {
	var body io.Reader = http.NoBody
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("dockerapi: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // everything wanted is read below
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("dockerapi: %s %s: %w", method, path, err)
	}
	return b, statusErr(method, path, resp.StatusCode, b)
}

func statusErr(method, path string, code int, body []byte) error {
	if code >= 200 && code < 300 {
		return nil
	}
	msg := strings.TrimSpace(string(body))
	var m struct{ Message string }
	if json.Unmarshal(body, &m) == nil && m.Message != "" {
		msg = m.Message
	}
	switch code {
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s %s: %s", ErrNotFound, method, path, msg)
	case http.StatusConflict:
		return fmt.Errorf("%w: %s %s: %s", ErrConflict, method, path, msg)
	}
	return fmt.Errorf("dockerapi: %s %s: %d: %s", method, path, code, msg)
}

func (c *Client) json(ctx context.Context, method, path string, q url.Values, in, out any) error {
	b, err := c.do(ctx, method, path, q, in)
	if err != nil || out == nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("dockerapi: %s %s: %w", method, path, err)
	}
	return nil
}

// Ping is GET /_ping.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodGet, "/_ping", nil, nil)
	return err
}

// Container is one entry of GET /containers/json.
type Container struct {
	Labels map[string]string `json:"Labels"`
	ID     string            `json:"Id"`
	State  string            `json:"State"`
	Names  []string          `json:"Names"`
}

// Name is the container's name without the leading slash.
func (c Container) Name() string {
	if len(c.Names) == 0 {
		return ""
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

// Containers lists every container, running or not, carrying all of labels.
func (c *Client) Containers(ctx context.Context, labels map[string]string) ([]Container, error) {
	want := make([]string, 0, len(labels))
	for k, v := range labels {
		want = append(want, k+"="+v)
	}
	f, err := json.Marshal(map[string][]string{"label": want})
	if err != nil {
		return nil, err
	}
	var out []Container
	if err := c.json(ctx, http.MethodGet, "/containers/json",
		url.Values{"all": {"1"}, "filters": {string(f)}}, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// HealthLog is one healthcheck run.
type HealthLog struct {
	Output   string `json:"Output"`
	ExitCode int    `json:"ExitCode"`
}

// State is a container's state, from inspect.
type State struct {
	Health *struct {
		Status string      `json:"Status"`
		Log    []HealthLog `json:"Log"`
	} `json:"Health"`
	Status     string `json:"Status"`
	Error      string `json:"Error"`
	StartedAt  string `json:"StartedAt"`
	Pid        int    `json:"Pid"`
	ExitCode   int    `json:"ExitCode"`
	Running    bool   `json:"Running"`
	Paused     bool   `json:"Paused"`
	Restarting bool   `json:"Restarting"`
	OOMKilled  bool   `json:"OOMKilled"`
}

// PortBinding is where a container port is published.
type PortBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

// Inspect is the part of GET /containers/{id}/json the Target reads.
type Inspect struct {
	NetworkSettings struct {
		Ports    map[string][]PortBinding `json:"Ports"`
		Networks map[string]struct {
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	ID         string `json:"Id"`
	Name       string `json:"Name"`
	HostConfig struct {
		RestartPolicy struct {
			Name string `json:"Name"`
		} `json:"RestartPolicy"`
	} `json:"HostConfig"`
	State        State `json:"State"`
	RestartCount int   `json:"RestartCount"`
}

// Inspect is GET /containers/{id}/json.
func (c *Client) Inspect(ctx context.Context, id string) (*Inspect, error) {
	var out Inspect
	return &out, c.json(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, nil, &out)
}

// Remove removes a container; force kills it first.
func (c *Client) Remove(ctx context.Context, id string, force bool) error {
	_, err := c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id),
		url.Values{"force": {strconv.FormatBool(force)}, "v": {"true"}}, nil)
	return err
}

// Stop stops a container, waiting up to grace before killing it.
func (c *Client) Stop(ctx context.Context, id string, grace time.Duration) error {
	_, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/stop",
		url.Values{"t": {strconv.Itoa(int(grace.Seconds()))}}, nil)
	return err
}

// Restart restarts a container, waiting up to grace for it to stop.
func (c *Client) Restart(ctx context.Context, id string, grace time.Duration) error {
	_, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/restart",
		url.Values{"t": {strconv.Itoa(int(grace.Seconds()))}}, nil)
	return err
}

// Pause freezes every process of a container.
func (c *Client) Pause(ctx context.Context, id string) error {
	_, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/pause", nil, nil)
	return err
}

// Unpause thaws a paused container.
func (c *Client) Unpause(ctx context.Context, id string) error {
	_, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/unpause", nil, nil)
	return err
}

// Stats is the part of one GET /containers/{id}/stats?stream=false sample the
// Target reads.
type Stats struct {
	Read        time.Time `json:"read"`
	MemoryStats struct {
		Stats map[string]uint64 `json:"stats"`
		Usage uint64            `json:"usage"`
	} `json:"memory_stats"`
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
	} `json:"cpu_stats"`
}

// WorkingSet is memory in use less the inactive file cache: what the OOM
// killer counts, as cAdvisor computes it (cgroup v2's inactive_file, v1's
// total_inactive_file).
func (s *Stats) WorkingSet() uint64 {
	inactive, ok := s.MemoryStats.Stats["inactive_file"]
	if !ok {
		inactive = s.MemoryStats.Stats["total_inactive_file"]
	}
	if inactive > s.MemoryStats.Usage {
		return 0
	}
	return s.MemoryStats.Usage - inactive
}

// Stats is one sample of a running container's resource usage.
func (c *Client) Stats(ctx context.Context, id string) (*Stats, error) {
	var out Stats
	return &out, c.json(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/stats",
		url.Values{"stream": {"false"}, "one-shot": {"true"}}, nil, &out)
}

// Logs returns a container's log lines since a time, stdout and stderr
// interleaved as the daemon stored them.
func (c *Client) Logs(ctx context.Context, id string, since time.Time) ([]string, error) {
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}}
	if !since.IsZero() {
		q.Set("since", strconv.FormatFloat(float64(since.UnixNano())/1e9, 'f', 9, 64))
	}
	b, err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/logs", q, nil)
	if err != nil {
		return nil, err
	}
	var out, errOut bytes.Buffer
	if derr := Demux(bytes.NewReader(b), &out, &errOut); derr != nil {
		return nil, derr
	}
	text := out.String() + errOut.String()
	if text == "" {
		return nil, nil
	}
	return strings.Split(strings.TrimRight(text, "\n"), "\n"), nil
}

// Demux splits a multiplexed stream (a container without a TTY) into stdout
// and stderr: each frame is a header of stream type, three zero bytes and a
// big-endian length, then that many bytes.
func Demux(r io.Reader, stdout, stderr io.Writer) error {
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("dockerapi: stream header: %w", err)
		}
		n := int64(binary.BigEndian.Uint32(hdr[4:]))
		w := stdout
		switch hdr[0] {
		case 1:
		case 2:
			w = stderr
		case 0:
			w = io.Discard // stdin echo: never asked for
		default:
			return fmt.Errorf("dockerapi: stream type %d", hdr[0])
		}
		if _, err := io.CopyN(w, r, n); err != nil {
			return fmt.Errorf("dockerapi: stream frame: %w", err)
		}
	}
}

// ExecResult is how a command run with Exec ended.
type ExecResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// Exec runs argv in a running container, feeding it stdin, and waits for it
// to end. A container that is paused or not running is ErrConflict.
func (c *Client) Exec(ctx context.Context, id string, argv []string, stdin []byte) (*ExecResult, error) {
	var created struct {
		ID string `json:"Id"`
	}
	if err := c.json(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/exec", nil, map[string]any{
		"AttachStdin": stdin != nil, "AttachStdout": true, "AttachStderr": true, "Cmd": argv,
	}, &created); err != nil {
		return nil, err
	}
	var out, errOut bytes.Buffer
	if err := c.hijack(ctx, "/exec/"+url.PathEscape(created.ID)+"/start",
		map[string]any{"Detach": false, "Tty": false}, stdin, &out, &errOut); err != nil {
		return nil, err
	}
	var inspected struct {
		ExitCode int  `json:"ExitCode"`
		Running  bool `json:"Running"`
	}
	if err := c.json(ctx, http.MethodGet, "/exec/"+url.PathEscape(created.ID)+"/json", nil, nil, &inspected); err != nil {
		return nil, err
	}
	return &ExecResult{ExitCode: inspected.ExitCode, Stdout: out.Bytes(), Stderr: errOut.Bytes()}, nil
}

// closeWriter is a connection whose write side closes on its own: how the
// exec's stdin ends.
type closeWriter interface{ CloseWrite() error }

// hijack POSTs to path asking to upgrade the connection, writes stdin to the
// raw stream and closes its write side, and demultiplexes what comes back
// until the daemon closes it.
func (c *Client) hijack(ctx context.Context, path string, in any, stdin []byte, stdout, stderr io.Writer) error {
	conn, err := c.dial(ctx)
	if err != nil {
		return fmt.Errorf("dockerapi: POST %s: %w", path, err)
	}
	defer conn.Close()                                          //nolint:errcheck // done with it either way
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() }) //nolint:errcheck // unblocks the reads below
	defer stop()
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+c.host+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	if werr := req.Write(conn); werr != nil {
		return fmt.Errorf("dockerapi: POST %s: %w", path, werr)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return fmt.Errorf("dockerapi: POST %s: %w", path, err)
	}
	// The stream is read from br, past the response's (empty) body.
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // nothing to read from it
	if resp.StatusCode != http.StatusSwitchingProtocols && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody)) //nolint:errcheck // the status says enough
		return statusErr(http.MethodPost, path, resp.StatusCode, body)
	}
	if len(stdin) > 0 {
		if _, werr := conn.Write(stdin); werr != nil {
			return fmt.Errorf("dockerapi: exec stdin: %w", werr)
		}
	}
	if cw, ok := conn.(closeWriter); ok {
		if cerr := cw.CloseWrite(); cerr != nil {
			return fmt.Errorf("dockerapi: exec stdin: %w", cerr)
		}
	}
	if derr := Demux(br, stdout, stderr); derr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return derr
	}
	return nil
}

// HelperSpec is a helper container the Target starts on the daemon.
type HelperSpec struct {
	Labels     map[string]string
	Tmpfs      map[string]string
	Name       string
	Image      string
	PidMode    string
	CgroupNS   string
	Cmd        []string
	Privileged bool
}

// Run creates and starts a helper container, and returns its ID.
func (c *Client) Run(ctx context.Context, h HelperSpec) (string, error) {
	var created struct {
		ID string `json:"Id"`
	}
	hc := map[string]any{"Privileged": h.Privileged, "AutoRemove": false}
	if h.PidMode != "" {
		hc["PidMode"] = h.PidMode
	}
	if h.CgroupNS != "" {
		hc["CgroupnsMode"] = h.CgroupNS
	}
	if len(h.Tmpfs) > 0 {
		hc["Tmpfs"] = h.Tmpfs
	}
	if err := c.json(ctx, http.MethodPost, "/containers/create", url.Values{"name": {h.Name}}, map[string]any{
		"Image": h.Image, "Cmd": h.Cmd, "Labels": h.Labels, "HostConfig": hc,
		"AttachStdout": false, "AttachStderr": false,
	}, &created); err != nil {
		return "", err
	}
	if _, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(created.ID)+"/start", nil, nil); err != nil {
		return created.ID, err
	}
	return created.ID, nil
}

// Wait blocks until a container exits and returns its exit code.
func (c *Client) Wait(ctx context.Context, id string) (int, error) {
	var out struct {
		StatusCode int `json:"StatusCode"`
	}
	return out.StatusCode, c.json(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/wait", nil, nil, &out)
}

// HasImage reports whether the daemon has an image.
func (c *Client) HasImage(ctx context.Context, ref string) (bool, error) {
	_, err := c.do(ctx, http.MethodGet, "/images/"+ref+"/json", nil, nil)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Pull pulls an image named by repository and digest (repo@sha256:...), and
// returns once the daemon has it.
func (c *Client) Pull(ctx context.Context, ref string) error {
	repo, digest, ok := strings.Cut(ref, "@")
	if !ok {
		return fmt.Errorf("dockerapi: %q is not pinned by digest", ref)
	}
	b, err := c.do(ctx, http.MethodPost, "/images/create", url.Values{"fromImage": {repo}, "tag": {digest}}, nil)
	if err != nil {
		return err
	}
	// The reply is a progress stream; an error in it is a failed pull.
	dec := json.NewDecoder(bytes.NewReader(b))
	for dec.More() {
		var m struct {
			Error string `json:"error"`
		}
		if derr := dec.Decode(&m); derr != nil {
			return fmt.Errorf("dockerapi: pull %s: the progress stream: %w", ref, derr)
		}
		if m.Error != "" {
			return fmt.Errorf("dockerapi: pull %s: %s", ref, m.Error)
		}
	}
	return nil
}
