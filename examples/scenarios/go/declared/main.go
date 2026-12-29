// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command declared-scenario declares its whole environment instead of naming a
// stack file: two nginx replicas behind a redis they wait for, rendered
// through sdk/go/stackrender and deployed by the backend's stack engine. It
// checks the environment is the one it declared (nginx serves the greeting
// set as an environment override, "$" included), hard-kills nginx, and checks
// both containers came back in place still serving it.
//
//	chaos-lab run -s DeclaredEnvironmentRecovery -backend local
package main

import (
	"context"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/sdk/go/scenario"
)

type declared struct{}

// greeting is what web serves at /ready. The "$5" must arrive as written:
// compose would expand it as a variable if the renderer did not escape it.
const greeting = "hello from a declared environment, $5 well spent"

func (declared) Name() string { return "DeclaredEnvironmentRecovery" }

func (declared) Description() string {
	return "Declare the environment in the scenario; check it, hard-kill web, check it recovers in place."
}

func (declared) Required() []scenario.Capability {
	return []scenario.Capability{scenario.InfraFault}
}

// Rig is the environment: no compose file exists for it anywhere.
func (declared) Rig() *scenario.Stack {
	r := scenario.Rig("web", "cache")
	for k, v := range map[string]string{
		"web.image":      "nginx:1.27-alpine",
		"web.replicas":   "2",
		"web.http_port":  "80",
		"web.depends_on": "cache:service_healthy",
		// nginx's image runs a command it does not recognize as given.
		"web.command":       `printf '%s' "$GREETING" > /usr/share/nginx/html/ready && exec nginx -g 'daemon off;'`,
		"cache.image":       "redis:7.4",
		"cache.healthcheck": `{"test":["CMD","redis-cli","ping"],"interval":"2s","retries":15}`,
	} {
		scenario.WithKnob(r, k, v)
	}
	return scenario.WithEnv(r, "web", map[string]string{"GREETING": greeting})
}

func (declared) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	if !t.WaitForReady(ctx, "web", 200, time.Minute) {
		return t.Fail("web was not ready")
	}
	if v := served(ctx, t); v != "" {
		return t.Fail("%s", v)
	}
	t.Step("web serves the greeting its environment override set, $ intact")

	before, err := t.PodStatuses(ctx, "web")
	if err != nil {
		return t.Fail("list web pods: %v", err)
	}
	if len(before) != 2 {
		return t.Fail("web has %d pods, the rig declared 2", len(before))
	}
	t.Step("web runs the 2 replicas the rig declared")
	if kerr := t.HardKill(ctx, "web"); kerr != nil {
		if status.Code(kerr) == codes.FailedPrecondition {
			return t.Skip("web cannot be hard-killed here: %v", status.Convert(kerr).Message())
		}
		return t.Fail("hard-kill: %v", kerr)
	}
	if !t.WaitForReady(ctx, "web", 200, time.Minute) {
		return t.Fail("web did not come back")
	}
	after, err := t.PodStatuses(ctx, "web")
	if err != nil {
		return t.Fail("list web pods after the kill: %v", err)
	}
	restarted := 0
	for _, b := range before {
		for _, a := range after {
			if a.UID == b.UID && a.Restarts > b.Restarts {
				restarted++
			}
		}
	}
	if restarted != len(before) {
		return t.Fail("%d of %d web containers restarted in place", restarted, len(before))
	}
	t.Step("kill evidence: %d restarted in place", restarted)
	if v := served(ctx, t); v != "" {
		return t.Fail("after the kill: %s", v)
	}
	return t.Pass("the declared environment came up as declared and recovered from a hard kill")
}

// served checks web's /ready body; it returns what is wrong, or "".
func served(ctx context.Context, t *scenario.Target) string {
	r, err := t.HTTPRequest(ctx, "web", "GET", "/ready", nil, nil)
	if err != nil {
		return "GET /ready: " + err.Error()
	}
	if got := strings.TrimSpace(string(r.Body)); r.Code != 200 || got != greeting {
		return "web served " + `"` + got + `"` + ", want " + `"` + greeting + `"`
	}
	return ""
}

func main() { scenario.Serve(declared{}) }
