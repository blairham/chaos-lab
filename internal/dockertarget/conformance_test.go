// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package dockertarget

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	composerigging "github.com/blairham/compose-rigging"
	"github.com/blairham/compose-rigging/render"
	"github.com/blairham/stack-spec/engine"
	"github.com/blairham/stack-spec/stack"

	"github.com/blairham/chaos-lab/internal/targettest"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

// itSession is a docker session on the daemon the integration run uses.
type itSession struct{ host string }

func (s itSession) Cluster() engine.Cluster {
	return engine.Cluster{Provider: "docker", Name: "chaos-lab-it", ID: "chaos-lab-it"}
}

func (itSession) Kubeconfig(context.Context) ([]byte, error) { return nil, engine.ErrNotKubernetes }
func (itSession) Kind() engine.SessionKind                   { return engine.SessionDocker }

func (s itSession) Docker(context.Context) (engine.DockerEndpoint, error) {
	return engine.DockerEndpoint{Host: s.host}, nil
}

// itServices is the engine's service operations, as the host hands them to
// the Target.
type itServices struct {
	eng  engine.Engine
	sess engine.Session
	ref  engine.Ref
}

func (s itServices) Scale(ctx context.Context, svc string, n int) error {
	return s.eng.Scale(ctx, s.sess, engine.ServiceRef{Env: s.ref, Service: svc}, n)
}

func (s itServices) Restart(ctx context.Context, svc string) error {
	return s.eng.Restart(ctx, s.sess, engine.ServiceRef{Env: s.ref, Service: svc})
}

// dockerHost is the daemon the run uses: CHAOS_LAB_IT_DOCKER_HOST, else
// DOCKER_HOST, else the default socket.
func dockerHost() string {
	for _, k := range []string{"CHAOS_LAB_IT_DOCKER_HOST", "DOCKER_HOST"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return "unix:///var/run/docker.sock"
}

// The shared conformance suite, on a stack the docker-compose engine brings
// up: once with the privileged helpers, once without them, where the
// helper-based capabilities must be absent and refused with the reason.
func TestIntegrationConformance(t *testing.T) {
	ctx := context.Background()
	sess := itSession{host: dockerHost()}
	eng, err := composerigging.New(composerigging.Options{
		Env: map[string]string{"PATH": os.Getenv("PATH"), "HOME": os.Getenv("HOME")},
	})
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b) //nolint:errcheck // crypto/rand.Read never fails
	ref := engine.Ref{Name: "chaos-lab-it-" + hex.EncodeToString(b), Owner: "chaos-lab-it"}
	httpd := func(dir string) stack.Service {
		return stack.Service{
			Image:   "busybox:1.37",
			Command: stack.ArgsCommand("httpd", "-f", "-p", "8080", "-h", dir),
			Ports:   []stack.Port{{Name: "http", Container: 8080}},
		}
	}
	st := &stack.Stack{Name: "conformance", Services: map[string]stack.Service{
		"ctl": httpd("/tmp"), "peer": httpd("/etc"),
	}}
	t.Cleanup(func() {
		if derr := eng.Down(context.WithoutCancel(ctx), sess, ref, engine.DownOptions{}); derr != nil {
			t.Errorf("remove the stack: %v", derr)
		}
	})
	if _, err = eng.Up(ctx, st, sess, ref, engine.UpOptions{}); err != nil {
		t.Fatalf("up: %v", err)
	}
	components := map[string]*chaos.ComponentRef{}
	for svc := range st.Services {
		components[svc] = &chaos.ComponentRef{
			Selector: map[string]string{
				render.LabelEnv: ref.Name, render.LabelOwner: ref.Owner, render.LabelService: svc,
			},
			WorkloadKind: "service", WorkloadName: svc, HttpPort: 8080,
		}
	}
	for _, off := range []bool{false, true} {
		name := "helpers"
		if off {
			name = "no-helpers"
		}
		t.Run(name, func(t *testing.T) {
			env := &chaos.EnvironmentDescriptor{
				DockerHost: sess.host, DockerNoPrivilegedHelpers: off, Label: ref.Name, Components: components,
			}
			tg, err := New(ctx, env, Options{Services: itServices{eng: eng, sess: sess, ref: ref}})
			if err != nil {
				t.Fatal(err)
			}
			defer tg.Close()
			ti, err := tg.Info(ctx, &chaos.Empty{})
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range HelperCaps {
				has := strings.Contains(" "+strings.Join(ti.GetCapabilityNames(), " ")+" ", " "+c+" ")
				if has == off {
					t.Fatalf("%s offered = %v with helpers off = %v (unavailable: %q)", c, has, off, ti.GetUnavailable()[c])
				}
			}
			targettest.Run(t, targettest.Fixture{
				Target: tg, Controlled: "ctl", Peer: "peer", PeerURL: "http://peer:8080/passwd",
				Timeout: 2 * time.Minute,
			})
		})
	}
}
