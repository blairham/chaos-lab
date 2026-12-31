// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package environment

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// The labels the docker-compose engine (compose-rigging) puts on every
// container it makes, which a docker component's selector is made of.
const (
	composeLabelPrefix = "io.github.blairham.compose-rigging."
	composeLabelEnv    = composeLabelPrefix + "env"
	composeLabelOwner  = composeLabelPrefix + "owner"
	composeLabelSvc    = composeLabelPrefix + "service"
)

// describeDocker builds the descriptor of an environment an engine brought
// up on a docker session: the Docker API's address (and its TLS material,
// written into in.dir), and per service the labels of its containers.
func describeDocker(ctx context.Context, in describeInput, helpersOff bool) (*chaos.EnvironmentDescriptor, error) {
	ds, ok := in.env.Session.(engine.DockerSession)
	if !ok {
		return nil, errors.New("the backend's session is not a docker one")
	}
	ep, err := ds.Docker(ctx)
	if err != nil {
		return nil, fmt.Errorf("the session's docker endpoint: %w", err)
	}
	env := &chaos.EnvironmentDescriptor{
		DockerHost:                ep.Host,
		DockerNoPrivilegedHelpers: helpersOff,
		Label:                     in.label,
		Components:                map[string]*chaos.ComponentRef{},
		Endpoints:                 map[string]string{},
	}
	if ep.TLS != nil {
		for name, b := range map[string][]byte{"ca.pem": ep.TLS.CA, "cert.pem": ep.TLS.Cert, "key.pem": ep.TLS.Key} {
			if len(b) == 0 {
				continue
			}
			if werr := os.WriteFile(filepath.Join(in.dir, name), b, 0o600); werr != nil {
				return nil, werr
			}
		}
		env.DockerCertDir = in.dir
	}
	desc, err := in.eng.Describe(ctx, in.env.Session, in.ref)
	if err != nil {
		return nil, fmt.Errorf("describe the environment: %w", err)
	}
	for _, svc := range desc.Services {
		ref := &chaos.ComponentRef{
			Selector:     dockerSelector(in.ref, svc.Name),
			WorkloadKind: "service",
			WorkloadName: svc.Name,
		}
		if c, ok := in.components[svc.Name]; ok {
			ref.HttpPort, ref.ReadyPath, ref.HttpTls = c.HTTPPort, c.ReadyPath, c.TLS
		}
		env.Components[svc.Name] = ref
	}
	return env, nil
}

// dockerSelector is the labels of one service's containers: the
// environment's name and owner, and the service.
func dockerSelector(ref engine.Ref, service string) map[string]string {
	sel := map[string]string{composeLabelEnv: ref.Name, composeLabelSvc: service}
	if ref.Owner != "" {
		sel[composeLabelOwner] = ref.Owner
	}
	return sel
}

// dockerServices is the engine's service operations for one environment,
// as the docker Target uses them.
type dockerServices struct {
	eng  engine.Engine
	sess engine.Session
	ref  engine.Ref
}

func (d dockerServices) Scale(ctx context.Context, service string, replicas int) error {
	return d.eng.Scale(ctx, d.sess, engine.ServiceRef{Env: d.ref, Service: service}, replicas)
}

func (d dockerServices) Restart(ctx context.Context, service string) error {
	return d.eng.Restart(ctx, d.sess, engine.ServiceRef{Env: d.ref, Service: service})
}
