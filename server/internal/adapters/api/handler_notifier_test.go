package api

import (
	"context"
	"strings"
	"testing"
	"time"

	appgroup "wirety/internal/application/group"
	apppolicy "wirety/internal/application/policy"
	approute "wirety/internal/application/route"
	domain "wirety/internal/domain/network"
)

// acceptingRepos accepts every change the test makes and stores nothing:
// the services only need the change to succeed to push it.
type acceptingRepos struct {
	domain.GroupRepository
	domain.PolicyRepository
	domain.RouteRepository
}

func (acceptingRepos) GetGroup(context.Context, string, string) (*domain.Group, error) {
	return &domain.Group{}, nil
}
func (acceptingRepos) AttachPolicyToGroup(context.Context, string, string, string) error { return nil }
func (acceptingRepos) RemoveRuleFromPolicy(context.Context, string, string, string) error {
	return nil
}
func (acceptingRepos) GetRoute(context.Context, string, string) (*domain.Route, error) {
	return &domain.Route{}, nil
}
func (acceptingRepos) DeleteRoute(context.Context, string, string) error { return nil }

// Group, policy and route changes reach the connected agents as soon as they
// are made. Before, nothing gave these services the WebSocket manager: the
// jump peer applied a new policy to its iptables only when something else
// pushed its configuration (its next heartbeat, up to 30 s later) or when
// its agent reconnected.
func TestGroupPolicyAndRouteChangesArePushedToAgents(t *testing.T) {
	ctx := context.Background()
	repos := acceptingRepos{}
	changes := []struct {
		name   string
		change func(h *Handler, networkID string) error
	}{
		{"policy attached to a group", func(h *Handler, networkID string) error {
			return h.groupService.AttachPolicyToGroup(ctx, networkID, "group", "policy")
		}},
		{"rule removed from a policy", func(h *Handler, networkID string) error {
			return h.policyService.RemoveRuleFromPolicy(ctx, networkID, "policy", "rule")
		}},
		{"route deleted", func(h *Handler, networkID string) error {
			return h.routeService.DeleteRoute(ctx, networkID, "route")
		}},
	}
	for _, c := range changes {
		t.Run(c.name, func(t *testing.T) {
			a := newJumpAgentWith(t,
				appgroup.NewService(repos, nil, repos),
				NewPolicyServiceAdapter(apppolicy.NewService(repos, repos, nil, repos)),
				approute.NewService(repos, repos, nil))
			conn := a.connect(t)

			if err := c.change(a.h, a.networkID); err != nil {
				t.Fatal(err)
			}
			if _, msg := readWithin(t, conn, 2*time.Second); !strings.Contains(string(msg), `"config"`) {
				t.Errorf("push: %s", msg)
			}
		})
	}
}
