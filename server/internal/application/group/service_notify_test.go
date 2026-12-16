package group

import (
	"context"
	"testing"

	"wirety/internal/domain/network"
)

// notifications records the networks whose peers were told to fetch their
// configuration again.
type notifications []string

func (n *notifications) NotifyNetworkPeers(networkID string) { *n = append(*n, networkID) }

// A group's policies are applied by the jump peers' firewalls to every member,
// including peers without the agent: adding such a peer to a group, removing
// it, or deleting the group must reach the jump peers right away, not at
// their next heartbeat.
func TestGroupMembershipAndDeletionNotifyPeers(t *testing.T) {
	ctx := context.Background()
	groupRepo := newMockGroupRepository()
	netGetter := newMockNetworkGetter()
	netGetter.networks["net"] = &network.Network{ID: "net", Name: "corp"}
	netGetter.peers["laptop"] = &network.Peer{ID: "laptop", Name: "laptop", UseAgent: false}
	groupRepo.groups["grp"] = &network.Group{ID: "grp", NetworkID: "net", Name: "engineering"}
	service := NewService(groupRepo, &networkGetterAdapter{getter: netGetter}, newMockRouteRepository())
	var notified notifications
	service.SetWebSocketNotifier(&notified)

	steps := []struct {
		name   string
		change func() error
	}{
		{"peer without agent added", func() error { return service.AddPeerToGroup(ctx, "net", "grp", "laptop") }},
		{"peer without agent removed", func() error { return service.RemovePeerFromGroup(ctx, "net", "grp", "laptop") }},
		{"group deleted", func() error { return service.DeleteGroup(ctx, "net", "grp") }},
	}
	for _, step := range steps {
		before := len(notified)
		if err := step.change(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if len(notified) != before+1 || notified[len(notified)-1] != "net" {
			t.Errorf("%s: notifications %v, want one more for network net", step.name, notified[before:])
		}
	}
}
