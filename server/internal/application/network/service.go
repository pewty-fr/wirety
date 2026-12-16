package network

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"wirety/internal/domain/auth"
	"wirety/internal/domain/ipam"
	"wirety/internal/domain/network"
	"wirety/internal/infrastructure/validation"
	"wirety/pkg/wireguard"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

// WebSocketNotifier is an interface for notifying peers about config updates
type WebSocketNotifier interface {
	NotifyNetworkPeers(networkID string)
}

// WebSocketConnectionChecker is an interface for checking if a peer has an active WebSocket connection
type WebSocketConnectionChecker interface {
	IsConnected(networkID, peerID string) bool
}

// PolicyService interface for generating iptables rules
type PolicyService interface {
	GenerateIPTablesRules(ctx context.Context, networkID, jumpPeerID string) ([]string, error)
}

// Service implements the business logic for network management
type Service struct {
	repo                FullRepository
	authRepo            auth.Repository
	groupRepo           network.GroupRepository
	routeRepo           network.RouteRepository
	dnsRepo             network.DNSRepository
	dnsRecordRepo       network.DNSRecordRepository
	policyRepo          network.PolicyRepository
	policyService       PolicyService
	wsNotifier          WebSocketNotifier
	wsConnectionChecker WebSocketConnectionChecker
	// events stores the captive-portal access history (optional).
	events network.CaptivePortalEventRepository
	// idleTimeout is how long a captive-portal session survives without a
	// WireGuard handshake (see SetCaptivePortalIdleTimeout).
	idleTimeout time.Duration

	// wgLastSeen tracks the last time a jump peer reported seeing each peer
	// via an active WireGuard handshake.  Key: "networkID:peerID".
	// This in-memory map is the data-plane connectivity signal (as opposed to
	// the management-plane heartbeat stored in agent_sessions.last_seen).
	// It is not persisted across restarts — a brief window of "unknown" status
	// after restart is acceptable; the next jump-peer heartbeat restores it.
	wgLastSeen   map[string]time.Time
	wgLastSeenMu sync.RWMutex

	// liveEndpoints is the public endpoint each jump peer currently sees for
	// its live peers, from its last heartbeat. Key: "networkID:jumpPeerID",
	// then the peer's WireGuard IP. In memory only, like wgLastSeen.
	liveEndpoints   map[string]map[string]string
	liveEndpointsMu sync.RWMutex
}

// SetWebSocketNotifier sets the WebSocket notifier for the service
func (s *Service) SetWebSocketNotifier(notifier WebSocketNotifier) {
	s.wsNotifier = notifier
}

// SetWebSocketConnectionChecker sets the WebSocket connection checker for the service
func (s *Service) SetWebSocketConnectionChecker(checker WebSocketConnectionChecker) {
	s.wsConnectionChecker = checker
}

// ResolveAgentToken returns networkID, peer for a given enrollment token.
func (s *Service) ResolveAgentToken(ctx context.Context, token string) (string, *network.Peer, error) {
	return s.repo.GetPeerByToken(ctx, token)
}

// NewService creates a new network service
func NewService(networkRepo network.Repository, ipamRepo ipam.Repository, authRepo auth.Repository, groupRepo network.GroupRepository, routeRepo network.RouteRepository, dnsRepo network.DNSRepository, policyRepo network.PolicyRepository) *Service {
	return &Service{
		repo:          NewCombinedRepository(networkRepo, ipamRepo),
		authRepo:      authRepo,
		groupRepo:     groupRepo,
		routeRepo:     routeRepo,
		dnsRepo:       dnsRepo,
		policyRepo:    policyRepo,
		wgLastSeen:    make(map[string]time.Time),
		liveEndpoints: make(map[string]map[string]string),
		idleTimeout:   DefaultCaptivePortalIdleTimeout,
	}
}

// SetDNSRecordRepository sets where the network's DNS records of any type, in
// any zone, are read from to configure the jump peers' DNS servers.
func (s *Service) SetDNSRecordRepository(repo network.DNSRecordRepository) {
	s.dnsRecordRepo = repo
}

// dnsZoneRecords returns the network's DNS records as the jump agents serve
// them.  A failure to read them is logged, not returned: the jump peer keeps
// serving the peers and routes.
func (s *Service) dnsZoneRecords(ctx context.Context, net *network.Network) []DNSZoneRecord {
	if s.dnsRecordRepo == nil {
		return nil
	}
	records, err := s.dnsRecordRepo.ListDNSRecords(ctx, net.ID)
	if err != nil {
		log.Warn().Err(err).Str("network_id", net.ID).Msg("failed to list DNS records for the jump peers")
		return nil
	}
	out := make([]DNSZoneRecord, 0, len(records))
	for _, r := range records {
		out = append(out, DNSZoneRecord{
			Name:  network.DNSRecordFQDN(r.Zone, r.Name, net.GetDomain()),
			Type:  r.Type,
			TTL:   r.TTL,
			Value: r.Value,
		})
	}
	return out
}

// SetPolicyService sets the policy service for iptables rule generation
func (s *Service) SetPolicyService(policyService PolicyService) {
	s.policyService = policyService
}

// CreateNetwork creates a new WireGuard network
func (s *Service) CreateNetwork(ctx context.Context, req *network.NetworkCreateRequest) (*network.Network, error) {
	// Validate network name follows DNS hostname convention (dots allowed for subdomains)
	if err := validation.ValidateDNSHostname(req.Name); err != nil {
		return nil, fmt.Errorf("invalid network name: %w", err)
	}

	// Set default domain suffix if not provided
	domainSuffix := req.DomainSuffix
	if domainSuffix == "" {
		domainSuffix = "internal"
	}

	// Validate domain suffix (dots allowed, e.g. "corp.example.com")
	if err := validation.ValidateDNSHostname(domainSuffix); err != nil {
		return nil, fmt.Errorf("invalid domain suffix: %w", err)
	}

	now := time.Now()

	if req.CIDR == "" && req.CIDRv6 == "" {
		return nil, fmt.Errorf("at least one of cidr (IPv4) or cidr_v6 (IPv6) must be provided")
	}
	if req.CIDR != "" {
		if err := validateNetworkRange("cidr", req.CIDR, false); err != nil {
			return nil, err
		}
		if err := s.checkRangeFree(ctx, req.CIDR, ""); err != nil {
			return nil, err
		}
	}
	if req.CIDRv6 != "" {
		if err := validateNetworkRange("cidr_v6", req.CIDRv6, true); err != nil {
			return nil, err
		}
		if err := s.checkRangeFree(ctx, req.CIDRv6, ""); err != nil {
			return nil, err
		}
	}

	net := &network.Network{
		ID:              uuid.New().String(),
		Name:            req.Name,
		CIDR:            req.CIDR,
		CIDRv6:          req.CIDRv6,
		Peers:           make(map[string]*network.Peer),
		DomainSuffix:    domainSuffix,
		DefaultGroupIDs: []string{}, // Initialize empty default groups
		CreatedAt:       now,
		UpdatedAt:       now,
		DNS:             req.DNS,
	}

	// Reserve the ranges in IPAM before storing the network, so that a range
	// IPAM refuses leaves no network behind.
	if net.CIDR != "" {
		if _, err := s.repo.EnsureRootPrefix(ctx, net.CIDR); err != nil {
			return nil, fmt.Errorf("failed to reserve %s in IPAM: %w", net.CIDR, err)
		}
	}
	if net.CIDRv6 != "" {
		if _, err := s.repo.EnsureRootPrefix(ctx, net.CIDRv6); err != nil {
			s.freeRanges(ctx, net.CIDR)
			return nil, fmt.Errorf("failed to reserve %s in IPAM: %w", net.CIDRv6, err)
		}
	}

	if err := s.repo.CreateNetwork(ctx, net); err != nil {
		s.freeRanges(ctx, net.CIDR, net.CIDRv6)
		return nil, fmt.Errorf("failed to create network: %w", err)
	}

	return net, nil
}

// freeRanges deletes IPAM prefixes (with their addresses), logging failures.
func (s *Service) freeRanges(ctx context.Context, cidrs ...string) {
	for _, cidr := range cidrs {
		if cidr == "" {
			continue
		}
		if err := s.repo.DeletePrefix(ctx, cidr); err != nil {
			log.Warn().Err(err).Str("cidr", cidr).Msg("failed to free range in IPAM")
		}
	}
}

// GetNetwork retrieves a network by ID
func (s *Service) GetNetwork(ctx context.Context, networkID string) (*network.Network, error) {
	return s.repo.GetNetwork(ctx, networkID)
}

// ListNetworks retrieves all networks
func (s *Service) ListNetworks(ctx context.Context) ([]*network.Network, error) {
	return s.repo.ListNetworks(ctx)
}

// UpdateNetwork updates a network's configuration
func (s *Service) UpdateNetwork(ctx context.Context, networkID string, req *network.NetworkUpdateRequest) (*network.Network, error) {
	// Validate network name if provided (dots allowed for subdomains)
	if req.Name != "" {
		if err := validation.ValidateDNSHostname(req.Name); err != nil {
			return nil, fmt.Errorf("invalid network name: %w", err)
		}
	}

	// Validate domain suffix if provided (dots allowed, e.g. "corp.example.com")
	if req.DomainSuffix != "" {
		if err := validation.ValidateDNSHostname(req.DomainSuffix); err != nil {
			return nil, fmt.Errorf("invalid domain suffix: %w", err)
		}
	}

	stored, err := s.repo.GetNetwork(ctx, networkID)
	if err != nil {
		return nil, fmt.Errorf("network not found: %w", err)
	}
	// Work on a copy: the memory repository hands out the stored network, which
	// must stay unchanged when the update is refused.
	updated := *stored
	net := &updated

	// Empty means "leave unchanged" for both ranges, so an update can never
	// wipe one.
	cidrChanged := req.CIDR != "" && req.CIDR != stored.CIDR
	cidrV6Changed := req.CIDRv6 != "" && req.CIDRv6 != stored.CIDRv6
	if cidrChanged {
		if err := validateNetworkRange("cidr", req.CIDR, false); err != nil {
			return nil, err
		}
		if err := s.checkRangeFree(ctx, req.CIDR, networkID); err != nil {
			return nil, err
		}
	}
	if cidrV6Changed {
		if err := validateNetworkRange("cidr_v6", req.CIDRv6, true); err != nil {
			return nil, err
		}
		if err := s.checkRangeFree(ctx, req.CIDRv6, networkID); err != nil {
			return nil, err
		}
	}

	var peers []*network.Peer
	if cidrChanged || cidrV6Changed {
		peers, err = s.repo.ListPeers(ctx, networkID)
		if err != nil {
			return nil, fmt.Errorf("failed to list peers: %w", err)
		}
	}
	if cidrChanged {
		// Peers without the agent would keep a config with their old address.
		for _, peer := range peers {
			if !peer.IsJump && !peer.UseAgent {
				return nil, fmt.Errorf("cannot change CIDR: network contains static regular peer '%s' which would require manual reconfiguration", peer.Name)
			}
		}
		if err := checkRoom("cidr", req.CIDR, len(peers)); err != nil {
			return nil, err
		}
	}
	if cidrV6Changed {
		if err := checkRoom("cidr_v6", req.CIDRv6, len(peers)); err != nil {
			return nil, err
		}
	}

	dnsChanged := false
	if req.Name != "" {
		net.Name = req.Name
	}
	if req.DomainSuffix != "" {
		net.DomainSuffix = req.DomainSuffix
	}
	if req.DNS != nil {
		if len(req.DNS) != len(net.DNS) {
			dnsChanged = true
		} else {
			for _, dns := range req.DNS {
				match := 0
				for _, existing := range net.DNS {
					if dns == existing {
						match++
						break
					}
				}
				if match != len(net.DNS) {
					dnsChanged = true
					break
				}
			}
		}
		net.DNS = req.DNS
	}

	net.UpdatedAt = time.Now()

	// Move the peers to the new range(s). Adding IPv6 to an IPv4 network gives
	// every peer an IPv6 address; unlike an IPv4 change it is not refused for
	// static peers: it is additive and never breaks their IPv4 connectivity —
	// their operators just redistribute the config to use IPv6.
	if cidrChanged {
		if err := s.moveRange(ctx, networkID, peers, stored.CIDR, req.CIDR, false); err != nil {
			return nil, err
		}
		net.CIDR = req.CIDR
	}
	if cidrV6Changed {
		if err := s.moveRange(ctx, networkID, peers, stored.CIDRv6, req.CIDRv6, true); err != nil {
			return nil, err
		}
		net.CIDRv6 = req.CIDRv6
	}

	if err := s.repo.UpdateNetwork(ctx, net); err != nil {
		return nil, fmt.Errorf("failed to update network: %w", err)
	}

	if cidrChanged || cidrV6Changed || dnsChanged {
		if s.wsNotifier != nil {
			s.wsNotifier.NotifyNetworkPeers(networkID)
		}
	}

	return net, nil
}

// AddPeer adds a new peer to the network
func (s *Service) AddPeer(ctx context.Context, networkID string, req *network.PeerCreateRequest, ownerID string) (*network.Peer, error) {
	// Validate peer name follows DNS naming convention
	if err := validation.ValidateDNSName(req.Name); err != nil {
		return nil, fmt.Errorf("invalid peer name: %w", err)
	}
	// Before any address is taken from IPAM.
	if err := validateAllowedIPs(req.AdditionalAllowedIPs); err != nil {
		return nil, err
	}

	// Ownership: jump peers and agent-managed peers are typically ownerless
	// infrastructure. Regular user-device peers may optionally have an owner.
	// Without an owner, the captive portal cannot match the authenticated user to
	// the peer, so config download is disabled for ownerless non-agent peers on
	// the frontend. No hard server-side enforcement — admins may create ownerless
	// peers for testing or shared use cases.

	net, err := s.repo.GetNetwork(ctx, networkID)
	if err != nil {
		return nil, fmt.Errorf("network not found: %w", err)
	}

	// Allocate IP address(es) for the peer using IPAM repository (hexagonal compliant).
	// At least one of CIDR / CIDRv6 is set (validated at network creation).
	var address, addressV6 string
	// release gives the addresses back when the peer is not created.
	release := func() {
		if address != "" {
			_ = s.repo.ReleaseIP(ctx, net.CIDR, address)
		}
		if addressV6 != "" {
			_ = s.repo.ReleaseIP(ctx, net.CIDRv6, addressV6)
		}
	}
	if net.CIDR != "" {
		var err error
		address, err = s.repo.AcquireIP(ctx, net.CIDR)
		if err != nil {
			return nil, acquireError(net, net.CIDR, "IPv4", err)
		}
	}
	if net.CIDRv6 != "" {
		var err error
		addressV6, err = s.repo.AcquireIP(ctx, net.CIDRv6)
		if err != nil {
			release()
			return nil, acquireError(net, net.CIDRv6, "IPv6", err)
		}
	}

	// Generate WireGuard keys for the peer
	privateKey, publicKey, err := wireguard.GenerateKeyPair()
	if err != nil {
		release()
		return nil, fmt.Errorf("failed to generate key pair: %w", err)
	}

	// Ensure AdditionalAllowedIPs is never nil
	additionalIPs := req.AdditionalAllowedIPs
	if additionalIPs == nil {
		additionalIPs = []string{}
	}

	now := time.Now()
	peer := &network.Peer{
		ID:                   uuid.New().String(),
		Name:                 req.Name,
		PublicKey:            publicKey,
		PrivateKey:           privateKey,
		Address:              address,
		AddressV6:            addressV6,
		Endpoint:             req.Endpoint,
		ListenPort:           req.ListenPort,
		IsJump:               req.IsJump,
		UseAgent:             req.UseAgent,  // Track if peer uses agent or static config
		AdditionalAllowedIPs: additionalIPs, // Ensure never nil to avoid DB constraint violation
		OwnerID:              ownerID,       // Set the owner of the peer
		GroupIDs:             []string{},    // Initialize empty group list
		CreatedAt:            now,
		UpdatedAt:            now,
	}

	// Generate enrollment token
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		release()
		return nil, fmt.Errorf("failed to generate token: %w", err)
	}
	peer.Token = base64.RawURLEncoding.EncodeToString(raw)

	// Default listen port for jump peers if not provided
	if peer.IsJump && peer.ListenPort == 0 {
		peer.ListenPort = 51820
	}

	// Jump peers always use agent
	if peer.IsJump {
		peer.UseAgent = true
	}

	if err := s.repo.CreatePeer(ctx, networkID, peer); err != nil {
		release()
		return nil, fmt.Errorf("failed to create peer: %w", err)
	}

	// Check if user is admin or non-admin and handle default groups
	if ownerID != "" && s.authRepo != nil && s.groupRepo != nil {
		user, err := s.authRepo.GetUser(ownerID)
		if err == nil && user != nil {
			// For non-admin users, automatically add peer to network's default groups
			if !user.IsAdministrator() && len(net.DefaultGroupIDs) > 0 {
				for _, groupID := range net.DefaultGroupIDs {
					// Add peer to each default group
					if err := s.groupRepo.AddPeerToGroup(ctx, networkID, groupID, peer.ID); err != nil {
						// Log error but don't fail peer creation
						log.Warn().
							Err(err).
							Str("peer_id", peer.ID).
							Str("group_id", groupID).
							Msg("failed to add peer to default group")
					}
				}
			}
		}
	}

	// Create preshared key connections with all existing peers
	existingPeers, err := s.repo.ListPeers(ctx, networkID)
	if err != nil {
		return nil, fmt.Errorf("failed to list existing peers: %w", err)
	}

	for _, existingPeer := range existingPeers {
		if existingPeer.ID == peer.ID {
			continue // skip self
		}

		presharedKey, err := wireguard.GeneratePresharedKey()
		if err != nil {
			return nil, fmt.Errorf("failed to generate preshared key: %w", err)
		}

		conn := &network.PeerConnection{
			Peer1ID:      peer.ID,
			Peer2ID:      existingPeer.ID,
			PresharedKey: presharedKey,
			CreatedAt:    now,
		}

		if err := s.repo.CreateConnection(ctx, networkID, conn); err != nil {
			return nil, fmt.Errorf("failed to create connection: %w", err)
		}
	}

	return peer, nil
}

// GetPeer retrieves a peer by ID
func (s *Service) GetPeer(ctx context.Context, networkID, peerID string) (*network.Peer, error) {
	return s.repo.GetPeer(ctx, networkID, peerID)
}

// ListPeers retrieves all peers in a network
func (s *Service) ListPeers(ctx context.Context, networkID string) ([]*network.Peer, error) {
	return s.repo.ListPeers(ctx, networkID)
}

// UpdatePeer updates a peer's configuration
func (s *Service) UpdatePeer(ctx context.Context, networkID, peerID string, req *network.PeerUpdateRequest) (*network.Peer, error) {
	// Validate peer name if provided
	if req.Name != "" {
		if err := validation.ValidateDNSName(req.Name); err != nil {
			return nil, fmt.Errorf("invalid peer name: %w", err)
		}
	}
	if err := validateAllowedIPs(req.AdditionalAllowedIPs); err != nil {
		return nil, err
	}

	peer, err := s.repo.GetPeer(ctx, networkID, peerID)
	if err != nil {
		return nil, fmt.Errorf("peer not found: %w", err)
	}

	if req.ListenPort != 0 {
		peer.ListenPort = req.ListenPort
	}
	if req.Name != "" {
		peer.Name = req.Name
	}
	if req.Endpoint != nil {
		peer.Endpoint = *req.Endpoint
	}
	if req.AdditionalAllowedIPs != nil {
		peer.AdditionalAllowedIPs = req.AdditionalAllowedIPs
	}
	// Ensure AdditionalAllowedIPs is never nil
	if peer.AdditionalAllowedIPs == nil {
		peer.AdditionalAllowedIPs = []string{}
	}
	// Allow owner change (admin only, checked in handler)
	if req.OwnerID != nil {
		peer.OwnerID = *req.OwnerID
	}
	peer.UpdatedAt = time.Now()
	// Preserve token (do not allow overwrite via update)

	// No server-side owner enforcement; ownerless peers are allowed.

	if err := s.repo.UpdatePeer(ctx, networkID, peer); err != nil {
		return nil, fmt.Errorf("failed to update peer: %w", err)
	}

	return peer, nil
}

// DeletePeer removes a peer from the network
func (s *Service) DeletePeer(ctx context.Context, networkID, peerID string) error {
	// Retrieve network and peer to release IP before deletion
	net, err := s.repo.GetNetwork(ctx, networkID)
	if err != nil {
		return fmt.Errorf("network not found: %w", err)
	}
	peer, err := s.repo.GetPeer(ctx, networkID, peerID)
	if err != nil {
		return fmt.Errorf("peer not found: %w", err)
	}

	// Prevent deletion of last jump server
	if peer.IsJump {
		jumpCount := 0
		allPeers, err := s.repo.ListPeers(ctx, networkID)
		if err != nil {
			return fmt.Errorf("failed to list peers: %w", err)
		}
		for _, p := range allPeers {
			if p.IsJump {
				jumpCount++
			}
		}
		if jumpCount <= 1 {
			return fmt.Errorf("cannot delete last jump server; network must have at least one jump server")
		}
	}

	// Delete all connections involving this peer
	allPeers, err := s.repo.ListPeers(ctx, networkID)
	if err != nil {
		return fmt.Errorf("failed to list peers: %w", err)
	}

	for _, otherPeer := range allPeers {
		if otherPeer.ID == peerID {
			continue
		}
		// Ignore errors if connection doesn't exist
		_ = s.repo.DeleteConnection(ctx, networkID, peerID, otherPeer.ID)
	}

	// Release IP address(es) back to IPAM.
	if net.CIDR != "" && peer.Address != "" {
		if err := s.repo.ReleaseIP(ctx, net.CIDR, peer.Address); err != nil {
			return fmt.Errorf("failed to release IPv4 address: %w", err)
		}
	}
	if net.CIDRv6 != "" && peer.AddressV6 != "" {
		if err := s.repo.ReleaseIP(ctx, net.CIDRv6, peer.AddressV6); err != nil {
			log.Warn().Err(err).Str("ip", peer.AddressV6).Str("cidr", net.CIDRv6).Msg("failed to release IPv6 address")
		}
	}

	return s.repo.DeletePeer(ctx, networkID, peerID)
}

// GeneratePeerConfig generates WireGuard configuration for a specific peer
func (s *Service) GeneratePeerConfig(ctx context.Context, networkID, peerID string) (string, error) {
	net, err := s.repo.GetNetwork(ctx, networkID)
	if err != nil {
		return "", fmt.Errorf("network not found: %w", err)
	}

	peer, exists := net.GetPeer(peerID)
	if !exists {
		return "", fmt.Errorf("peer not found")
	}

	allowedPeers := net.GetAllowedPeersFor(peerID)

	// Build a map of preshared keys for allowed peers
	presharedKeys := make(map[string]string)
	for _, allowedPeer := range allowedPeers {
		conn, err := s.repo.GetConnection(ctx, networkID, peerID, allowedPeer.ID)
		if err == nil && conn != nil {
			presharedKeys[allowedPeer.ID] = conn.PresharedKey
		}
	}

	// Get routes for this peer based on group membership
	var peerRoutes []*network.Route
	if s.routeRepo != nil && s.groupRepo != nil {
		// Get all groups this peer belongs to
		groups, err := s.groupRepo.GetPeerGroups(ctx, networkID, peerID)
		if err == nil {
			// Collect all routes from all groups
			routeMap := make(map[string]*network.Route) // Use map to deduplicate routes
			for _, group := range groups {
				routes, err := s.groupRepo.GetGroupRoutes(ctx, networkID, group.ID)
				if err == nil {
					for _, route := range routes {
						routeMap[route.ID] = route
					}
				}
			}
			// Convert map to slice
			for _, route := range routeMap {
				peerRoutes = append(peerRoutes, route)
			}
		}
	}

	config := wireguard.GenerateConfig(peer, allowedPeers, net, presharedKeys, peerRoutes)

	return config, nil
}

// PeerDNSConfig is sent to jump agents for DNS server startup
// Peer struct reused from domain/network/peer.go

// DNSPeer provides minimal peer info for jump DNS distribution
type DNSPeer struct {
	Name string `json:"name"`
	IP   string `json:"ip"`
	IPv6 string `json:"ipv6,omitempty"` // IPv6 WireGuard address (optional)
}

type PeerDNSConfig struct {
	IP              string    `json:"ip"`
	Domain          string    `json:"domain"`
	Peers           []DNSPeer `json:"peers"`
	UpstreamServers []string  `json:"upstream_servers"` // Upstream DNS servers for forwarding
	// Records are the network's DNS records of any type, in any zone, which
	// the jump peer answers in place of the upstream servers.  Agents older
	// than this field ignore it.
	Records []DNSZoneRecord `json:"records,omitempty"`
}

// DNSZoneRecord is a DNS record as the jump agents serve it.
type DNSZoneRecord struct {
	Name  string `json:"name"` // fully qualified, without the trailing dot
	Type  string `json:"type"`
	TTL   uint32 `json:"ttl"`
	Value string `json:"value"` // zone file format
}

// sanitizeDNSLabel converts a peer name into a DNS-safe lowercase label.
func sanitizeDNSLabel(s string) string {
	return network.DNSLabel(s)
}

// JumpPolicy contains policy data for jump agent filtering
type JumpPolicy struct {
	IP            string   `json:"ip"`
	IPTablesRules []string `json:"iptables_rules"` // Generated iptables rules from policies
	Peers         []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		IP       string `json:"ip"`
		UseAgent bool   `json:"use_agent"`
	} `json:"peers"`
}

// GeneratePeerConfigWithDNS returns WireGuard config, DNS config & jump policy (for jump peers)
func (s *Service) GeneratePeerConfigWithDNS(ctx context.Context, networkID, peerID string) (string, *PeerDNSConfig, *JumpPolicy, error) {
	net, err := s.repo.GetNetwork(ctx, networkID)
	if err != nil {
		return "", nil, nil, fmt.Errorf("network not found: %w", err)
	}
	peer, exists := net.GetPeer(peerID)
	if !exists {
		return "", nil, nil, fmt.Errorf("peer not found")
	}
	allowedPeers := net.GetAllowedPeersFor(peerID)

	presharedKeys := make(map[string]string)
	for _, allowedPeer := range allowedPeers {
		conn, err := s.repo.GetConnection(ctx, networkID, peerID, allowedPeer.ID)
		if err == nil && conn != nil {
			presharedKeys[allowedPeer.ID] = conn.PresharedKey
		}
	}

	// Get routes for this peer based on group membership
	var peerRoutes []*network.Route
	if s.routeRepo != nil && s.groupRepo != nil {
		// Get all groups this peer belongs to
		groups, err := s.groupRepo.GetPeerGroups(ctx, networkID, peerID)
		if err == nil {
			// Collect all routes from all groups
			routeMap := make(map[string]*network.Route) // Use map to deduplicate routes
			for _, group := range groups {
				routes, err := s.groupRepo.GetGroupRoutes(ctx, networkID, group.ID)
				if err == nil {
					for _, route := range routes {
						routeMap[route.ID] = route
					}
				}
			}
			// Convert map to slice
			for _, route := range routeMap {
				peerRoutes = append(peerRoutes, route)
			}
		}
	}

	config := wireguard.GenerateConfig(peer, allowedPeers, net, presharedKeys, peerRoutes)
	var dnsConfig *PeerDNSConfig
	var policy *JumpPolicy
	if peer.IsJump {
		peerList := make([]DNSPeer, 0, len(net.Peers))
		policy = &JumpPolicy{
			IP: peer.Address,
		}

		// Generate iptables rules from policies attached to groups
		if s.policyService != nil {
			iptablesRules, err := s.policyService.GenerateIPTablesRules(ctx, networkID, peerID)
			if err != nil {
				// Log error but don't fail - jump peer can still function without policy rules
				log.Warn().
					Err(err).
					Str("network_id", networkID).
					Str("peer_id", peerID).
					Msg("failed to generate iptables rules for jump peer")
			} else {
				policy.IPTablesRules = iptablesRules
			}
		}

		// Add peer DNS records (include IPv6 when available for dual-stack networks)
		for _, p := range net.Peers {
			peerList = append(peerList, DNSPeer{Name: sanitizeDNSLabel(p.Name), IP: p.Address, IPv6: p.AddressV6})
			policy.Peers = append(policy.Peers, struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				IP       string `json:"ip"`
				UseAgent bool   `json:"use_agent"`
			}{
				ID:       p.ID,
				Name:     p.Name,
				IP:       p.Address,
				UseAgent: p.UseAgent,
			})
		}

		// Add route DNS records
		if s.dnsRepo != nil && s.routeRepo != nil {
			routeMappings, err := s.dnsRepo.GetNetworkDNSMappings(ctx, networkID)
			if err == nil {
				// Build FQDN from the *network's* name + domain suffix.  The
				// route the mapping belongs to is still looked up so we can
				// skip orphans, but it no longer influences the resolved name.
				for _, mapping := range routeMappings {
					if _, err := s.routeRepo.GetRoute(ctx, networkID, mapping.RouteID); err != nil {
						// Skip if route not found
						continue
					}

					// Format: <record-name>.<network-name>.<network-domain-suffix>
					fqdn := mapping.ServedFQDN(net)

					// Place each address in the correct family slot.  DNSPeer
					// has separate IP (IPv4) and IPv6 fields and the agent's
					// DNS server returns them via lookupPeerAddresses(name)
					// (ipv4, ipv6).  Since migration 027 a single mapping
					// can carry BOTH families — when both are set, the agent
					// returns the A record for IPv4 queries and the AAAA
					// record for IPv6 queries on the same hostname.
					peer := DNSPeer{
						Name: fqdn,
						IP:   mapping.IPAddress,   // empty when v4 not set
						IPv6: mapping.IPv6Address, // empty when v6 not set
					}
					peerList = append(peerList, peer)
				}
			}
		}

		// Use network's custom domain suffix
		domainSuffix := net.DomainSuffix
		if domainSuffix == "" {
			domainSuffix = "internal"
		}

		dnsConfig = &PeerDNSConfig{
			IP:              peer.Address,
			Domain:          fmt.Sprintf("%s.%s", net.Name, domainSuffix),
			Peers:           peerList,
			UpstreamServers: net.DNS, // Use network's configured DNS servers for forwarding
			Records:         s.dnsZoneRecords(ctx, net),
		}
	} else {
		// For non-jump peers using agent, send an empty policy to trigger firewall initialization
		// This ensures firewall rules are applied even for non-jump peers
		if peer.UseAgent {
			policy = &JumpPolicy{
				IP: peer.Address,
				Peers: []struct {
					ID       string `json:"id"`
					Name     string `json:"name"`
					IP       string `json:"ip"`
					UseAgent bool   `json:"use_agent"`
				}{},
			}
		}
	}
	return config, dnsConfig, policy, nil
}

// UpdateACL is deprecated - use policy-based access control instead
// Kept for backward compatibility during migration
func (s *Service) UpdateACL(ctx context.Context, networkID string, acl interface{}) error {
	return fmt.Errorf("ACL system has been removed - use policy-based access control instead")
}

// GetACL is deprecated - use policy-based access control instead
// Kept for backward compatibility during migration
func (s *Service) GetACL(ctx context.Context, networkID string) (interface{}, error) {
	return nil, fmt.Errorf("ACL system has been removed - use policy-based access control instead")
}

// DeleteNetwork deletes a network and releases its CIDR from IPAM
func (s *Service) DeleteNetwork(ctx context.Context, networkID string) error {
	// Get the network to retrieve its CIDR before deletion
	net, err := s.repo.GetNetwork(ctx, networkID)
	if err != nil {
		return fmt.Errorf("failed to get network for deletion: %w", err)
	}

	// Delete the network first
	if err := s.repo.DeleteNetwork(ctx, networkID); err != nil {
		return fmt.Errorf("failed to delete network: %w", err)
	}

	// Free the range(s) in IPAM, with the peers' addresses, for reuse.
	s.freeRanges(ctx, net.CIDR, net.CIDRv6)

	return nil
}

// ProcessAgentHeartbeat updates the agent session's last_seen timestamp and, if
// the heartbeat is from a jump peer, prunes captive portal whitelist entries for
// peers no longer reporting an endpoint.
//
// Security-incident detection (session conflict, shared config, port change,
// suspicious activity) was removed in v2 — the captive portal now performs an
// endpoint check on every authenticated connection, which provides a stronger
// guarantee than after-the-fact heartbeat analysis.
func (s *Service) ProcessAgentHeartbeat(ctx context.Context, networkID, peerID string, heartbeat *network.AgentHeartbeat) error {
	now := time.Now()

	// Preserve FirstSeen / SessionID across heartbeats so the session is treated
	// as continuous.  GetSession returns the most recent session for the peer.
	existing, _ := s.repo.GetSession(ctx, networkID, peerID)

	session := &network.AgentSession{
		PeerID:          peerID,
		Hostname:        heartbeat.Hostname,
		SystemUptime:    heartbeat.SystemUptime,
		WireGuardUptime: heartbeat.WireGuardUptime,
		LastSeen:        now,
	}
	if existing != nil {
		session.FirstSeen = existing.FirstSeen
		session.SessionID = existing.SessionID
		session.ReportedEndpoint = existing.ReportedEndpoint
	} else {
		session.FirstSeen = now
		session.SessionID = uuid.NewString()
	}

	if err := s.repo.CreateOrUpdateSession(ctx, networkID, session); err != nil {
		return fmt.Errorf("failed to update session: %w", err)
	}

	// Persist this peer's locally-configured AllowedIPs so the jump peer's DNS
	// server can decide route-aware whether to redirect external queries when
	// this peer is unauthenticated.  Empty list = unknown / split-tunnel default.
	if heartbeat.LocalAllowedIPs != nil {
		if err := s.repo.UpsertPeerLocalRoutes(ctx, networkID, peerID, heartbeat.LocalAllowedIPs); err != nil {
			log.Warn().Err(err).Msg("failed to persist peer local routes from heartbeat")
		}
	}

	// Process endpoint-takeover reports from jump-peer agents.  Each report tells
	// us that the WireGuard endpoint of an already-authenticated peer flipped to
	// a foreign source — meaning a second device using the same WireGuard private
	// key is competing for the peer slot.  We persist a denylist entry so the
	// jump peer can DROP further UDP packets from that rogue source at the
	// physical-interface level, preventing the oscillation that would otherwise
	// force the legitimate user to re-authenticate every WireGuard keepalive.
	if len(heartbeat.EndpointTakeovers) > 0 {
		if err := s.processEndpointTakeovers(ctx, networkID, peerID, heartbeat.EndpointTakeovers); err != nil {
			log.Warn().Err(err).Msg("failed to process endpoint takeovers")
		}
	}

	// Jump peers also report which other peers are currently connected via
	// WireGuard.  We use those endpoint reports for three things:
	//   1. Update wgLastSeen for ALL reported peers — this is the data-plane
	//      connectivity signal used by GetPeerConnectivityStatus to detect
	//      stale WireGuard tunnels even for agent peers whose management
	//      heartbeat is still fresh.
	//   2. Update last_seen on each non-agent peer's session — so the dashboard's
	//      "connected" status badge works for peers that don't run the agent.
	//   3. Prune captive portal whitelist entries for non-agent peers that have
	//      disappeared, so disconnect → re-auth.
	peer, err := s.repo.GetPeer(ctx, networkID, peerID)
	if err == nil && peer.IsJump {
		peers, err := s.repo.ListPeers(ctx, networkID)
		if err == nil {
			activePeerIPs := make(map[string]bool)

			// 1. Update wgLastSeen for all peers the jump peer can see via WireGuard.
			//
			// Prefer PeerHandshakes (from `wg show latest-handshakes`) over
			// PeerEndpoints (from `wg show endpoints`) for the liveness signal:
			//   - PeerHandshakes is the ground truth — WireGuard re-handshakes every
			//     ~180 s, so a stale timestamp (> 185 s) means the tunnel is down.
			//   - PeerEndpoints persists even when a peer is offline (WireGuard
			//     remembers the last known endpoint), so endpoint presence alone
			//     cannot distinguish "connected" from "was connected".
			//
			// Fallback to endpoint presence for backward compat with older agents
			// that don't yet report PeerHandshakes.
			const wgHandshakeStaleness = 185 * time.Second // 180 s rekey + 5 s grace
			s.wgLastSeenMu.Lock()
			for _, p := range peers {
				if p.ID == peerID {
					continue // skip self
				}
				key := networkID + ":" + p.ID
				if len(heartbeat.PeerHandshakes) > 0 {
					// New path: use handshake recency.
					if ts, ok := heartbeat.PeerHandshakes[p.PublicKey]; ok {
						handshakeAge := now.Sub(time.Unix(ts, 0))
						if handshakeAge <= wgHandshakeStaleness {
							s.wgLastSeen[key] = now
						}
						// If handshake is stale, do NOT update wgLastSeen — the entry
						// will naturally expire and HasActiveAgent will flip to false.
					}
				} else {
					// Legacy path: endpoint presence (older agents).
					if _, seen := heartbeat.PeerEndpoints[p.PublicKey]; seen {
						s.wgLastSeen[key] = now
					}
				}
			}
			s.wgLastSeenMu.Unlock()

			// 2. Update session last_seen for non-agent peers and build active-IP set.
			//
			// IMPORTANT: We gate this on the SAME handshake-recency check as
			// wgLastSeen above (185 s).  Without the gate, `wg show endpoints`
			// makes us bump session.LastSeen to "now" every heartbeat for EVERY
			// configured peer — even ones that disconnected hours ago — because
			// WireGuard remembers each peer's last known endpoint indefinitely.
			//
			// That causes two bugs the user observes:
			//   (a) Peer Detail shows "Authenticated" + recent Last Seen for a
			//       peer whose handshake is hours stale → frontend's connectivity
			//       fallback (session.LastSeen ≤ PeerConnectivityThreshold) trips.
			//   (b) The dashboard's "needs sign-in" popup fires for stale peers
			//       because the active-recency hook in useCaptivePortalCheck
			//       reads session.LastSeen too.
			//
			// Legacy agents that don't send PeerHandshakes keep the old
			// (endpoint-only) behaviour — we have nothing better to fall back on.
			peerIsLive := func(p *network.Peer) bool {
				if len(heartbeat.PeerHandshakes) == 0 {
					return true // legacy agent — preserve old behaviour
				}
				ts, ok := heartbeat.PeerHandshakes[p.PublicKey]
				if !ok {
					return false
				}
				return now.Sub(time.Unix(ts, 0)) <= wgHandshakeStaleness
			}

			// Last WireGuard handshake per peer IP, to explain a disconnection.
			lastHandshake := make(map[string]time.Time)
			for _, p := range peers {
				if ts, ok := heartbeat.PeerHandshakes[p.PublicKey]; ok && ts > 0 {
					lastHandshake[vpnIP(p.Address)] = time.Unix(ts, 0)
				}
			}
			liveEndpoints := make(map[string]string) // peer IP -> current public endpoint

			for _, p := range peers {
				endpoint, seen := heartbeat.PeerEndpoints[p.PublicKey]
				if !seen {
					continue
				}
				// Skip peers whose WG handshake is stale — `wg show endpoints`
				// reports them but they aren't currently connected.
				if !peerIsLive(p) {
					continue
				}
				// A live tunnel keeps the peer's captive-portal access, whether or
				// not the peer runs the agent.
				activePeerIPs[vpnIP(p.Address)] = true
				liveEndpoints[vpnIP(p.Address)] = endpoint

				// Agent peers send their own heartbeat directly; updating their session
				// here would overwrite hostname/uptime with empty values.  The wgLastSeen
				// map above already captures their WireGuard connectivity.
				if p.ID == peerID || p.UseAgent {
					continue
				}
				existingP, _ := s.repo.GetSession(ctx, networkID, p.ID)
				ps := &network.AgentSession{
					PeerID:           p.ID,
					ReportedEndpoint: endpoint,
					LastSeen:         now,
				}
				if existingP != nil {
					ps.Hostname = existingP.Hostname
					ps.SystemUptime = existingP.SystemUptime
					ps.WireGuardUptime = existingP.WireGuardUptime
					ps.FirstSeen = existingP.FirstSeen
					ps.SessionID = existingP.SessionID
				} else {
					ps.FirstSeen = now
					ps.SessionID = uuid.NewString()
				}
				_ = s.repo.CreateOrUpdateSession(ctx, networkID, ps)
			}
			s.setLiveEndpoints(networkID, peerID, liveEndpoints)
			s.recordEndpointChanges(ctx, networkID, peerID, peers, liveEndpoints)
			if err := s.CleanupWhitelistForDisconnectedPeers(ctx, networkID, peerID, activePeerIPs, lastHandshake); err != nil {
				log.Error().Err(err).Msg("failed to cleanup whitelist for disconnected peers")
			}
		}
	}

	return nil
}

// PeerConnectivityThreshold is the inactivity window beyond which a peer is
// considered disconnected.  Heartbeats fire every 30 s, so 3 min ≈ 6 missed
// heartbeats — close to WireGuard's own 180 s activity threshold.
const PeerConnectivityThreshold = 3 * time.Minute

// GetPeerConnectivityStatus reports whether a peer is currently considered
// connected, based on WireGuard data-plane visibility (from jump-peer heartbeats)
// and management-plane heartbeat freshness.
//
// Connectivity logic (in priority order):
//  1. WireGuard last-seen (wgLastSeen): a jump peer reported this peer active via
//     WireGuard within PeerConnectivityThreshold.  This is the ground truth for
//     data-plane reachability and applies to both agent and non-agent peers.
//  2. Management heartbeat (session.LastSeen): agent peer sent a direct heartbeat
//     within PeerConnectivityThreshold.  Used as a fallback for jump peers (which
//     don't appear in each other's WireGuard peer list) and for the brief window
//     before the first jump-peer heartbeat after a restart.
//  3. WebSocket presence: only used as a last resort when no session exists yet
//     (agent just connected but hasn't sent its first heartbeat).
func (s *Service) GetPeerConnectivityStatus(ctx context.Context, networkID, peerID string) (*network.PeerConnectivityStatus, error) {
	now := time.Now()
	status := &network.PeerConnectivityStatus{
		PeerID:      peerID,
		LastChecked: now,
	}

	// 1. WireGuard data-plane visibility (jump-peer reported).
	s.wgLastSeenMu.RLock()
	wgSeen, hasWGSeen := s.wgLastSeen[networkID+":"+peerID]
	s.wgLastSeenMu.RUnlock()
	if hasWGSeen && now.Sub(wgSeen) <= PeerConnectivityThreshold {
		status.HasActiveAgent = true
	}

	// 2. Management heartbeat freshness (covers jump peers and the initial window).
	session, err := s.repo.GetSession(ctx, networkID, peerID)
	if err == nil && session != nil {
		status.CurrentSession = session
		if !status.HasActiveAgent && now.Sub(session.LastSeen) <= PeerConnectivityThreshold {
			status.HasActiveAgent = true
		}
	} else if !status.HasActiveAgent && s.wsConnectionChecker != nil {
		// 3. Fallback: WebSocket presence (no session yet — peer just connected).
		status.HasActiveAgent = s.wsConnectionChecker.IsConnected(networkID, peerID)
	}

	// 4. Captive portal auth state.
	status.CaptivePortalState = s.getPeerCaptivePortalState(ctx, networkID, peerID)

	return status, nil
}

// getPeerCaptivePortalState returns the captive-portal authentication state for
// a given peer.  Priority: quarantined > authenticated > pending_auth > "".
func (s *Service) getPeerCaptivePortalState(ctx context.Context, networkID, peerID string) string {
	// Quarantine takes highest priority.
	if q, err := s.repo.GetQuarantine(ctx, networkID, peerID); err == nil && q != nil {
		if q.IsQuarantined(time.Now()) {
			return "quarantined"
		}
	}

	// Need the peer's WireGuard IP to match against whitelist / token entries.
	peer, err := s.repo.GetPeer(ctx, networkID, peerID)
	if err != nil {
		return ""
	}
	wgIP := peer.Address
	if idx := indexByte(wgIP, '/'); idx != -1 {
		wgIP = wgIP[:idx]
	}

	// Find all jump peers in the network so we can check their whitelists/tokens.
	allPeers, err := s.repo.ListPeers(ctx, networkID)
	if err != nil {
		return ""
	}

	for _, jp := range allPeers {
		if !jp.IsJump {
			continue
		}

		// Check whitelist (authenticated): an entry counts only while the jump
		// peer lets the peer through, i.e. from the public IP it signed in from.
		wl, err := s.repo.GetCaptivePortalWhitelist(ctx, networkID, jp.ID)
		if err == nil {
			for _, entry := range wl {
				entryIP, authEndpoint, _ := strings.Cut(entry, "@")
				if entryIP == wgIP && s.entryGrantsAccess(networkID, jp.ID, wgIP, authEndpoint) {
					return "authenticated"
				}
			}
		}

		// Check active tokens (pending_auth).
		tokens, err := s.repo.ListActiveCaptivePortalTokens(ctx, networkID, jp.ID)
		if err == nil {
			for _, t := range tokens {
				if t.PeerIP == wgIP {
					return "pending_auth"
				}
			}
		}
	}

	return ""
}

// ListSessions returns all sessions in a network
func (s *Service) ListSessions(ctx context.Context, networkID string) ([]*network.AgentSession, error) {
	return s.repo.ListSessions(ctx, networkID)
}

// CreateCaptivePortalToken creates a short-lived token for the captive portal flow.
// Called by the jump peer agent when a new peer connects and needs authentication.
// peerEndpoint is the peer's current full public endpoint ("ip:port", strict);
// it is stored in the token so AddCaptivePortalWhitelist can record which source
// IP authenticated.  May be empty for legacy agents.
//
// Before issuing the new token we mark any older outstanding (unconsumed,
// non-expired) tokens for the SAME peer as consumed.  This prevents impatient
// users from soft-locking themselves: every "Sign in" click previously created
// another token, and any one that wasn't completed expired into a strike via
// the cleanup sweep.  A user clicking sign-in three times before completing
// OIDC would accumulate two strikes for nothing.  By invalidating older tokens
// when a new one is issued, only the live token can ever expire-into-strike,
// which matches the actual behavior we want to penalize ("user got the portal
// page, walked away, never came back") and not retries.
func (s *Service) CreateCaptivePortalToken(ctx context.Context, networkID, jumpPeerID, peerIP, peerEndpoint string) (*network.CaptivePortalToken, error) {
	// Invalidate any prior outstanding tokens for this peer.  Best-effort:
	// failure here is logged but does not prevent the new token from being
	// issued — the worst case is one extra strike the user might earn from a
	// stale pending token.
	if existing, err := s.repo.ListActiveCaptivePortalTokens(ctx, networkID, jumpPeerID); err == nil {
		for _, t := range existing {
			if t.PeerIP != peerIP {
				continue
			}
			if err := s.repo.MarkCaptivePortalTokenConsumed(ctx, t.Token); err != nil {
				log.Warn().
					Err(err).
					Str("token", t.Token).
					Str("peer_ip", peerIP).
					Msg("captive portal: failed to invalidate prior outstanding token before issuing new one")
			}
		}
	}

	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, fmt.Errorf("failed to generate token: %w", err)
	}

	now := time.Now()
	token := &network.CaptivePortalToken{
		Token:        "cpt_" + base64.RawURLEncoding.EncodeToString(tokenBytes),
		NetworkID:    networkID,
		JumpPeerID:   jumpPeerID,
		PeerIP:       peerIP,
		PeerEndpoint: peerEndpoint,
		CreatedAt:    now,
		ExpiresAt:    now.Add(10 * time.Minute),
	}

	if err := s.repo.CreateCaptivePortalToken(ctx, token); err != nil {
		return nil, fmt.Errorf("failed to create captive portal token: %w", err)
	}

	return token, nil
}

// CaptivePortalTokenPreview is the user-visible information shown by the
// captive portal page BEFORE the user clicks Continue.  Lets the user
// double-check the device and the public IP that's about to be granted access
// — phishing defense via human verification.
type CaptivePortalTokenPreview struct {
	PeerID       string `json:"peer_id"`
	PeerName     string `json:"peer_name"`
	PeerWGIP     string `json:"peer_wg_ip"`
	NetworkID    string `json:"network_id"`
	NetworkName  string `json:"network_name"`
	PeerEndpoint string `json:"peer_endpoint"` // public IP:port that requested the sign-in
	EndpointIP   string `json:"endpoint_ip"`   // IP-only convenience extraction for display
	// LastSignOut is why the peer's previous captive-portal access ended.
	LastSignOut *network.CaptivePortalEvent `json:"last_sign_out,omitempty"`
}

// PreviewCaptivePortalToken returns peer + endpoint details for the captive
// portal page to display.  Does NOT consume the token.  Enforces:
//   - Token exists & not expired
//   - Session is valid
//   - Caller is the OWNER of the peer
//
// Looks up the same data points the actual auth check uses, so a "the preview
// looks fine" outcome accurately predicts that the auth will succeed.
func (s *Service) PreviewCaptivePortalToken(ctx context.Context, captiveToken, sessionHash string) (*CaptivePortalTokenPreview, error) {
	cpt, err := s.repo.GetCaptivePortalToken(ctx, captiveToken)
	if err != nil {
		return nil, fmt.Errorf("invalid token")
	}
	if !cpt.IsValid() {
		return nil, fmt.Errorf("token expired")
	}

	session, err := s.authRepo.GetSession(sessionHash)
	if err != nil || session == nil || !session.IsValid() {
		return nil, fmt.Errorf("invalid session")
	}
	authUser, err := s.authRepo.GetUser(session.UserID)
	if err != nil || authUser == nil {
		return nil, fmt.Errorf("user not found")
	}

	// Locate the peer in this network whose VPN address matches the token.
	peers, err := s.repo.ListPeers(ctx, cpt.NetworkID)
	if err != nil {
		return nil, fmt.Errorf("look up peer: %w", err)
	}
	matchedPeer := findPeerByVPNIP(peers, cpt.PeerIP)
	if matchedPeer == nil {
		return nil, fmt.Errorf("peer not found in network")
	}
	if matchedPeer.OwnerID == "" {
		return nil, fmt.Errorf("access denied: peer has no owner")
	}
	if matchedPeer.OwnerID != authUser.ID {
		return nil, fmt.Errorf("access denied: this peer belongs to another user")
	}

	netObj, err := s.repo.GetNetwork(ctx, cpt.NetworkID)
	if err != nil {
		return nil, fmt.Errorf("get network: %w", err)
	}

	// Extract the IP portion of the endpoint for display.  Endpoints are
	// "ip:port" or "[ipv6]:port"; net.SplitHostPort handles both.
	endpointIP := cpt.PeerEndpoint
	if h, _, err := net.SplitHostPort(cpt.PeerEndpoint); err == nil {
		endpointIP = h
	}

	return &CaptivePortalTokenPreview{
		PeerID:       matchedPeer.ID,
		PeerName:     matchedPeer.Name,
		PeerWGIP:     cpt.PeerIP,
		NetworkID:    cpt.NetworkID,
		NetworkName:  netObj.Name,
		PeerEndpoint: cpt.PeerEndpoint,
		EndpointIP:   endpointIP,
		LastSignOut:  s.lastSignOutForPreview(ctx, cpt.NetworkID, matchedPeer.ID),
	}, nil
}

// BindCaptivePortalTokenToBrowser is the server-side half of the
// /captive-portal/start bouncer.  It generates a cryptographically random
// consume_state, writes it to the token row, and returns it to the caller so
// the HTTP handler can set it as a same-origin cookie on the browser that
// landed on /start.
//
// The pair (token in URL, consume_state in cookie) implements browser-binding:
// AuthenticateCaptivePortal will refuse to consume a token whose stored
// consume_state doesn't match the cookie the request brings.  This blocks the
// phishing attack where an attacker who has stolen a WG config generates a
// token via the captive-portal HTTP server then phishes the legitimate owner
// with the resulting URL — the owner's browser doesn't carry the cookie that
// was set by /start, so authentication fails.
//
// Errors:
//   - "token not found"       — no such token, or the token has already expired
//   - any DB error            — propagated as fmt.Errorf wraps
//
// The returned state is a 32-character hex string (128 bits of entropy from
// crypto/rand).
func (s *Service) BindCaptivePortalTokenToBrowser(ctx context.Context, captiveToken string) (string, error) {
	// Verify the token exists & is unexpired before issuing a state — there's
	// no point binding a state to a token that can't be consumed anyway.
	cpt, err := s.repo.GetCaptivePortalToken(ctx, captiveToken)
	if err != nil {
		return "", fmt.Errorf("invalid token")
	}
	if !cpt.IsValid() {
		_ = s.repo.DeleteCaptivePortalToken(ctx, captiveToken)
		return "", fmt.Errorf("token expired")
	}

	stateBytes := make([]byte, 16)
	if _, err := rand.Read(stateBytes); err != nil {
		return "", fmt.Errorf("generate state: %w", err)
	}
	state := hex.EncodeToString(stateBytes)

	if err := s.repo.SetCaptivePortalTokenConsumeState(ctx, captiveToken, state); err != nil {
		return "", fmt.Errorf("persist state: %w", err)
	}
	return state, nil
}

// AuthenticateCaptivePortal validates a captive portal token + session hash, then whitelists the peer.
// Called by the frontend captive portal page after the user authenticates via OIDC/password.
//
// browserState is the cp_state cookie the browser presented at /authenticate
// time.  It MUST match the consume_state stored on the token row (set by
// BindCaptivePortalTokenToBrowser via the /start bouncer).  An empty
// browserState OR a mismatch is a hard reject — see migration 026 for why.
func (s *Service) AuthenticateCaptivePortal(ctx context.Context, captiveToken, sessionHash, browserState string) (*network.CaptivePortalToken, error) {
	cpt, err := s.repo.GetCaptivePortalToken(ctx, captiveToken)
	if err != nil {
		return nil, fmt.Errorf("invalid token")
	}

	if !cpt.IsValid() {
		_ = s.repo.DeleteCaptivePortalToken(ctx, captiveToken)
		return nil, fmt.Errorf("token expired")
	}

	// Browser-binding (phishing defense — see migration 026 + comments on
	// CaptivePortalToken.ConsumeState).  We require the cookie to match.
	// Empty stored ConsumeState means the token never went through the /start
	// bouncer — an attacker may have grabbed the URL straight from the agent
	// redirect and shared it directly.  Either way we refuse to consume.
	if cpt.ConsumeState == "" {
		log.Warn().
			Str("token", captiveToken).
			Str("peer_ip", cpt.PeerIP).
			Msg("captive portal: refusing to authenticate token with no consume_state — token did not go through /start")
		return nil, fmt.Errorf("invalid token: not bound to a browser session")
	}
	if browserState == "" || browserState != cpt.ConsumeState {
		log.Warn().
			Str("token", captiveToken).
			Str("peer_ip", cpt.PeerIP).
			Bool("cookie_present", browserState != "").
			Msg("captive portal: refusing to authenticate — browser cookie does not match token state (possible phishing)")
		return nil, fmt.Errorf("session mismatch: please reopen the captive portal link in the browser that received it")
	}

	// Validate session (either OIDC or simple-auth session)
	session, err := s.authRepo.GetSession(sessionHash)
	if err != nil || session == nil || !session.IsValid() {
		return nil, fmt.Errorf("invalid session")
	}

	// Verify that the authenticated user is the owner of the peer they are trying to access.
	// Rules:
	//   - Captive portal requires OIDC (simple-auth callers are rejected at the handler level).
	//   - Ownerless peers (admin-created) cannot be authenticated via captive portal.
	//   - Administrators are subject to the same ownership rules as regular users.
	authUser, err := s.authRepo.GetUser(session.UserID)
	if err != nil || authUser == nil {
		return nil, fmt.Errorf("user not found")
	}

	// Find the peer in this network whose VPN address matches the captive token's peer IP
	peers, err := s.repo.ListPeers(ctx, cpt.NetworkID)
	if err != nil {
		return nil, fmt.Errorf("failed to look up peer: %w", err)
	}
	matchedPeer := findPeerByVPNIP(peers, cpt.PeerIP)
	if matchedPeer == nil {
		return nil, fmt.Errorf("peer not found in network")
	}
	// Ownerless peers cannot use the captive portal
	if matchedPeer.OwnerID == "" {
		return nil, fmt.Errorf("access denied: this peer has no owner and cannot be authenticated via captive portal")
	}
	// The authenticated user must be the peer's owner (admins are not exempt)
	if matchedPeer.OwnerID != authUser.ID {
		return nil, fmt.Errorf("access denied: this peer belongs to another user")
	}

	// Whitelist the peer — also triggers WebSocket notification to jump peer.
	// AddCaptivePortalWhitelist is idempotent (ON CONFLICT DO NOTHING), so repeated
	// calls for the same peer are safe.
	//
	// The token carries whichever address the agent intercepted, which is the
	// peer's IPv6 when a dual-stack peer's first request went over IPv6. The
	// whitelist is keyed by the IPv4 address whenever the peer has one: the
	// agent checks authentication by IPv4 and derives the IPv6 entry from it.
	whitelistIP := peerWhitelistIP(matchedPeer, cpt.PeerIP)
	// Record a just-expired session first: re-authenticating would otherwise
	// renew its whitelist row before the cleanup loop records the expiry.
	if err := s.CleanupExpiredCaptivePortalWhitelist(ctx); err != nil {
		log.Warn().Err(err).Msg("captive portal: expired whitelist cleanup failed")
	}
	// Mark the token as consumed so the strike-tracking cleanup loop knows that
	// this token led to a successful auth (and therefore is NOT a strike) —
	// before whitelisting: the push to the jump peer that whitelisting triggers
	// must no longer list the token as pending, or the jump peer keeps it in
	// its redirect cache and hands the consumed token to the peer's next
	// intercepted request ("invalid token").
	_ = s.repo.MarkCaptivePortalTokenConsumed(ctx, captiveToken)

	if err := s.AddCaptivePortalWhitelist(ctx, cpt.NetworkID, cpt.JumpPeerID, whitelistIP, cpt.PeerEndpoint); err != nil {
		return nil, fmt.Errorf("failed to whitelist peer: %w", err)
	}
	s.recordCaptivePortalEvent(ctx, &network.CaptivePortalEvent{
		NetworkID: cpt.NetworkID, PeerID: matchedPeer.ID, PeerIP: whitelistIP,
		Event:  network.CaptivePortalEventAuthenticated,
		Detail: signInDetail(cpt.PeerEndpoint),
	})

	// Successful SSO auth = the user proved ownership.  Reset any accumulated
	// auth-failure strikes and release the peer from quarantine if it was there.
	_ = s.ResetCaptivePortalStrikes(ctx, cpt.NetworkID, matchedPeer.ID)

	// Clear any endpoint denylist entries targeting this peer.  The previously
	// "rogue" source might have been the legitimate user themselves roaming —
	// since they just authenticated successfully, we extend the benefit of the
	// doubt and remove the physical-interface block.  If the same source was
	// truly malicious, it will still need to authenticate again the next time
	// it attempts a takeover (and will accumulate strikes if it can't).
	_ = s.repo.ClearEndpointDenylistForPeer(ctx, cpt.NetworkID, whitelistIP)

	// Do NOT delete the token here. The redirect server caches the token for up to
	// 9 minutes (tokenTTL) to avoid creating a new DB token on every intercepted
	// HTTP request. If the agent has not yet synced iptables by the time the browser
	// follows the post-authentication redirect, the next HTTP request from the peer
	// will be DNAT'd again and the captive portal page will attempt to authenticate
	// with the same cached token. Keeping the token alive (it expires after 10 min)
	// makes that second attempt succeed gracefully via the idempotent whitelist upsert.

	return cpt, nil
}

// AddCaptivePortalWhitelist adds a peer IP to the captive portal whitelist.
// peerEndpoint is the peer's full public endpoint ("ip:port", strict) recorded
// at authentication time; the jump peer uses it to verify that the peer is
// still connecting from the exact same source IP+port.  Pass an empty string
// to store a legacy (endpoint-unchecked) entry.
func (s *Service) AddCaptivePortalWhitelist(ctx context.Context, networkID, jumpPeerID, peerIP, peerEndpoint string) error {
	if err := s.repo.AddCaptivePortalWhitelist(ctx, networkID, jumpPeerID, peerIP, peerEndpoint); err != nil {
		return err
	}

	// Notify jump peer to update firewall rules
	if s.wsNotifier != nil {
		s.wsNotifier.NotifyNetworkPeers(networkID)
	}

	return nil
}

// RemoveCaptivePortalWhitelist removes a peer IP from the captive portal whitelist
func (s *Service) RemoveCaptivePortalWhitelist(ctx context.Context, networkID, jumpPeerID, peerIP string) error {
	if err := s.repo.RemoveCaptivePortalWhitelist(ctx, networkID, jumpPeerID, peerIP); err != nil {
		return err
	}

	// Notify jump peer to update firewall rules
	if s.wsNotifier != nil {
		s.wsNotifier.NotifyNetworkPeers(networkID)
	}

	return nil
}

// GetCaptivePortalWhitelist retrieves the whitelist for a jump peer
func (s *Service) GetCaptivePortalWhitelist(ctx context.Context, networkID, jumpPeerID string) ([]string, error) {
	return s.repo.GetCaptivePortalWhitelist(ctx, networkID, jumpPeerID)
}

// processEndpointTakeovers handles the EndpointTakeovers field of an
// agent heartbeat.  For each rogue source observed by the jump peer, we persist
// a denylist entry so the jump peer can block that public IP:port at the
// physical interface — preventing the rogue source from completing further
// WireGuard handshakes and stealing the peer slot back.
func (s *Service) processEndpointTakeovers(ctx context.Context, networkID, jumpPeerID string, takeovers []network.EndpointTakeoverReport) error {
	for _, t := range takeovers {
		if t.EndSession {
			s.endSessionForConcurrentUse(ctx, networkID, jumpPeerID, t)
			continue
		}
		blockedIP, blockedPort := splitEndpoint(t.ObservedAt)
		if blockedIP == "" {
			continue
		}
		entry := &network.EndpointDenylistEntry{
			NetworkID:   networkID,
			JumpPeerID:  jumpPeerID,
			WgIP:        t.WgIP,
			BlockedIP:   blockedIP,
			BlockedPort: blockedPort,
			Reason:      fmt.Sprintf("rogue takeover: authed=%s observed=%s", t.AuthenticatedAt, t.ObservedAt),
		}
		if err := s.repo.AddEndpointDenylist(ctx, entry); err != nil {
			log.Warn().Err(err).
				Str("wg_ip", t.WgIP).
				Str("blocked", t.ObservedAt).
				Msg("failed to add endpoint denylist entry")
			continue
		}
		log.Warn().
			Str("network_id", networkID).
			Str("jump_peer_id", jumpPeerID).
			Str("wg_ip", t.WgIP).
			Str("authenticated_at", t.AuthenticatedAt).
			Str("observed_at", t.ObservedAt).
			Msg("captive portal: rogue WireGuard source denylisted (config sharing / theft suspected)")
	}
	// Push refreshed firewall state to the jump peer.
	if s.wsNotifier != nil {
		s.wsNotifier.NotifyNetworkPeers(networkID)
	}
	return nil
}

// splitEndpoint parses "ip:port" into (ip, port).  Returns ("", 0) on parse
// failure.  Handles IPv6 brackets ("[::1]:51820") as well as bare IPv4.
func splitEndpoint(ep string) (string, int) {
	host, port, err := net.SplitHostPort(ep)
	if err != nil {
		return "", 0
	}
	var p int
	for _, c := range port {
		if c < '0' || c > '9' {
			return "", 0
		}
		p = p*10 + int(c-'0')
	}
	return host, p
}

// RecordCaptivePortalAuthFailure increments the strike counter for a peer.
// When the threshold is crossed the peer enters quarantine for QuarantineDuration.
// Called from the cleanup path when a token expires without ever being converted
// into a successful AuthenticateCaptivePortal call.
func (s *Service) RecordCaptivePortalAuthFailure(ctx context.Context, networkID, peerID string) error {
	q, err := s.repo.GetQuarantine(ctx, networkID, peerID)
	if err != nil {
		return err
	}
	now := time.Now()
	if q == nil {
		q = &network.CaptivePortalQuarantine{NetworkID: networkID, PeerID: peerID}
	}
	q.Strikes++
	q.LastStrikeAt = &now
	if q.Strikes >= network.QuarantineStrikeThreshold {
		until := now.Add(network.QuarantineDuration)
		q.QuarantinedUntil = &until
		log.Warn().
			Str("network_id", networkID).
			Str("peer_id", peerID).
			Int("strikes", q.Strikes).
			Time("until", until).
			Msg("captive portal: peer quarantined after repeated auth failures")
	}
	if err := s.repo.UpsertQuarantine(ctx, q); err != nil {
		return err
	}
	if s.wsNotifier != nil {
		s.wsNotifier.NotifyNetworkPeers(networkID)
	}
	return nil
}

// ResetCaptivePortalStrikes is called on a successful AuthenticateCaptivePortal
// — the user proved ownership via SSO, so any accumulated strikes are erased
// and (if quarantined) the peer is released.
func (s *Service) ResetCaptivePortalStrikes(ctx context.Context, networkID, peerID string) error {
	q, err := s.repo.GetQuarantine(ctx, networkID, peerID)
	if err != nil || q == nil {
		return err
	}
	if q.Strikes == 0 && q.QuarantinedUntil == nil {
		return nil
	}
	return s.repo.ClearQuarantine(ctx, networkID, peerID)
}

// CaptivePortalSecurityState aggregates everything the jump peer needs to know
// to enforce the three-tier authentication gate: who is authenticated, who has
// an in-flight token (pending auth), who is rogue (denylisted), who is
// quarantined, and per-peer routes for DNS interception decisions.
type CaptivePortalSecurityState struct {
	Whitelist   []string                     // "wgIP@endpointIP" entries (existing format)
	PendingAuth []PendingAuthEntry           // peers with active tokens
	Denylist    []EndpointDenylistAgentEntry // physical-interface DROP rules
	Quarantined []string                     // wgIPs currently quarantined
	PeerRoutes  map[string][]string          // wgIP -> AllowedIPs (for DNS)
}

// PendingAuthEntry describes a peer that has an active captive portal token
// (issued, not yet expired, not yet successfully exchanged for a whitelist
// entry).  The jump peer adds a temporary "HTTPS-only" allow rule for the wgIP
// during this window to allow the OIDC redirect chain to reach external
// providers (Slack, GitHub, accounts.google.com, …).
type PendingAuthEntry struct {
	WgIP      string    `json:"wg_ip"`
	Endpoint  string    `json:"endpoint,omitempty"` // "ip:port" recorded at token creation
	ExpiresAt time.Time `json:"expires_at"`
}

// EndpointDenylistAgentEntry is the wire form sent to the agent: just the
// rogue source IP:port.  The agent translates each entry into an iptables
// DROP rule on the physical interface for the WireGuard listen port.
type EndpointDenylistAgentEntry struct {
	BlockedIP   string `json:"blocked_ip"`
	BlockedPort int    `json:"blocked_port"`
}

// GetCaptivePortalSecurityState assembles the full security payload for a jump peer.
func (s *Service) GetCaptivePortalSecurityState(ctx context.Context, networkID, jumpPeerID string) (*CaptivePortalSecurityState, error) {
	state := &CaptivePortalSecurityState{}

	// 1. Whitelist (authenticated peers).
	wl, err := s.repo.GetCaptivePortalWhitelist(ctx, networkID, jumpPeerID)
	if err != nil {
		return nil, fmt.Errorf("get whitelist: %w", err)
	}
	state.Whitelist = wl

	// 2. Pending-auth peers (active tokens not yet converted). A token of a
	// whitelisted peer is left out when it was requested from the public IP the
	// peer signed in from: that peer is authenticated (the full whitelist tier
	// applies, not the temporary HTTPS-only one). Requested from another public
	// IP, it is the peer signing in again from a new network — the jump peer
	// does not let it through until then; leaving it out made the jump peer
	// drop its token (the next intercepted request issued another one, so the
	// browser's URL was invalid) and withhold the HTTPS access the sign-in
	// needs, until the whitelist entry expired.
	signedInFrom := make(map[string]string, len(wl)) // wgIP -> public IP of the sign-in ("" = any)
	for _, entry := range wl {
		wgIP, endpoint, _ := strings.Cut(entry, "@")
		signedInFrom[wgIP] = endpointHost(endpoint)
	}
	tokens, err := s.repo.ListActiveCaptivePortalTokens(ctx, networkID, jumpPeerID)
	if err != nil {
		return nil, fmt.Errorf("list active tokens: %w", err)
	}
	for _, t := range tokens {
		if ip, whitelisted := signedInFrom[t.PeerIP]; whitelisted && (ip == "" || ip == endpointHost(t.PeerEndpoint)) {
			continue
		}
		state.PendingAuth = append(state.PendingAuth, PendingAuthEntry{
			WgIP:      t.PeerIP,
			Endpoint:  t.PeerEndpoint,
			ExpiresAt: t.ExpiresAt,
		})
	}

	// 3. Denylist (per-peer rogue source blocks).
	deny, err := s.repo.GetEndpointDenylist(ctx, networkID, jumpPeerID)
	if err != nil {
		return nil, fmt.Errorf("get denylist: %w", err)
	}
	// Deduplicate by (BlockedIP, BlockedPort) — the agent applies one iptables
	// rule per unique source, regardless of which wgIP it targets.
	seenDeny := make(map[string]struct{}, len(deny))
	for _, e := range deny {
		key := e.BlockedIP + ":" + intToStr(e.BlockedPort)
		if _, ok := seenDeny[key]; ok {
			continue
		}
		seenDeny[key] = struct{}{}
		state.Denylist = append(state.Denylist, EndpointDenylistAgentEntry{
			BlockedIP:   e.BlockedIP,
			BlockedPort: e.BlockedPort,
		})
	}

	// 4. Quarantined peers — block all access including captive portal redirect.
	qList, err := s.repo.ListQuarantinedPeers(ctx, networkID)
	if err != nil {
		return nil, fmt.Errorf("list quarantined: %w", err)
	}
	if len(qList) > 0 {
		// Translate peer IDs to wgIPs.
		peers, err := s.repo.ListPeers(ctx, networkID)
		if err == nil {
			peerByID := make(map[string]*network.Peer, len(peers))
			for _, p := range peers {
				peerByID[p.ID] = p
			}
			for _, q := range qList {
				p, ok := peerByID[q.PeerID]
				if !ok {
					continue
				}
				addr := p.Address
				if idx := indexByte(addr, '/'); idx != -1 {
					addr = addr[:idx]
				}
				state.Quarantined = append(state.Quarantined, addr)
			}
		}
	}

	// 5. Per-peer local routes (for DNS interception).  Map from wgIP → CIDRs.
	routes, err := s.repo.ListPeerLocalRoutes(ctx, networkID)
	if err == nil && len(routes) > 0 {
		peers, err := s.repo.ListPeers(ctx, networkID)
		if err == nil {
			state.PeerRoutes = make(map[string][]string, len(routes))
			for _, p := range peers {
				cidrs, ok := routes[p.ID]
				if !ok {
					continue
				}
				addr := p.Address
				if idx := indexByte(addr, '/'); idx != -1 {
					addr = addr[:idx]
				}
				state.PeerRoutes[addr] = cidrs
			}
		}
	}

	return state, nil
}

// indexByte is a local helper to avoid importing "strings" just for this.
func indexByte(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

// intToStr is a tiny non-allocating int→string for hash keys.
func intToStr(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	neg := false
	if n < 0 {
		neg = true
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// CleanupExpiredCaptivePortalTokens deletes expired tokens AND records a strike
// for each token that expired without ever being consumed.  Tokens that crossed
// the strike threshold are persisted in captive_portal_quarantine and the jump
// peer is notified so it can refresh the firewall state.
//
// Called periodically from main.go's cleanup goroutine.
func (s *Service) CleanupExpiredCaptivePortalTokens(ctx context.Context) error {
	expired, err := s.repo.ListExpiredUnconsumedCaptivePortalTokens(ctx)
	if err != nil {
		return fmt.Errorf("list expired unconsumed tokens: %w", err)
	}
	for _, t := range expired {
		// Map peer_ip → peer_id so we can record the strike against the peer
		// (quarantine is per-peer, not per-IP).
		peers, err := s.repo.ListPeers(ctx, t.NetworkID)
		if err != nil {
			continue
		}
		p := findPeerByVPNIP(peers, t.PeerIP)
		if p == nil {
			continue
		}
		_ = s.RecordCaptivePortalAuthFailure(ctx, t.NetworkID, p.ID)
	}
	// Now actually drop the rows.
	return s.repo.CleanupExpiredCaptivePortalTokens(ctx)
}

// CleanupExpiredEndpointDenylist removes denylist entries that have aged out.
// Called periodically from main.go's cleanup goroutine.
func (s *Service) CleanupExpiredEndpointDenylist(ctx context.Context) error {
	return s.repo.CleanupExpiredEndpointDenylist(ctx)
}

// RevokePeerAuthentication is the dashboard "Reset Auth" action.  It performs
// a full reset of every captive-portal state piece for a peer:
//
//   1. Whitelist — removes all whitelist rows for the peer's WG IP across all
//      jump peers.  Forces the peer to re-authenticate on its next request.
//   2. Pending tokens — marks any unconsumed captive-portal tokens for the
//      peer as consumed (so they won't expire-into-strikes via the cleanup
//      sweep).
//   3. Quarantine / strikes — clears the strike counter and any active
//      quarantine.  An admin action is implicit trust: the peer should not
//      inherit "guilt" from a previous bad-actor episode.
//
// After this returns, the peer is in the same state as a brand-new peer that
// has never authenticated.  The next HTTP request hits the captive portal,
// the peer goes through the OIDC flow, and accumulated history is gone.
func (s *Service) RevokePeerAuthentication(ctx context.Context, networkID, peerID string) error {
	peer, err := s.repo.GetPeer(ctx, networkID, peerID)
	if err != nil {
		return fmt.Errorf("get peer: %w", err)
	}
	wgIP := peer.Address
	if idx := strings.IndexByte(wgIP, '/'); idx != -1 {
		wgIP = wgIP[:idx]
	}

	// 1. Whitelist — remove from all jump peers in this network.
	if err := s.repo.RemoveCaptivePortalWhitelistByPeerIP(ctx, networkID, wgIP); err != nil {
		return fmt.Errorf("remove whitelist: %w", err)
	}
	s.recordCaptivePortalEvent(ctx, &network.CaptivePortalEvent{
		NetworkID: networkID, PeerID: peerID, PeerIP: wgIP,
		Event: network.CaptivePortalEventRevoked, Detail: "revoked from the dashboard",
	})

	// 2. Pending tokens — invalidate so they can't expire-into-strikes.  We
	// list ALL active tokens for ALL jump peers in this network and mark any
	// belonging to this peer as consumed.  Failure here is logged but not
	// fatal — the worst case is one strike's worth of stale tokens.
	if peers, err := s.repo.ListPeers(ctx, networkID); err == nil {
		for _, jp := range peers {
			if !jp.IsJump {
				continue
			}
			tokens, err := s.repo.ListActiveCaptivePortalTokens(ctx, networkID, jp.ID)
			if err != nil {
				continue
			}
			for _, t := range tokens {
				if t.PeerIP != wgIP {
					continue
				}
				if err := s.repo.MarkCaptivePortalTokenConsumed(ctx, t.Token); err != nil {
					log.Warn().Err(err).Str("token", t.Token).Msg("reset auth: failed to invalidate pending token")
				}
			}
		}
	}

	// 3. Quarantine / strikes — clear so the peer starts fresh.  Failure here
	// is also non-fatal: worst case the peer keeps existing strikes.
	if err := s.repo.ClearQuarantine(ctx, networkID, peerID); err != nil {
		log.Warn().Err(err).Str("peer_id", peerID).Msg("reset auth: failed to clear quarantine")
	}

	log.Info().
		Str("network_id", networkID).
		Str("peer_id", peerID).
		Str("wg_ip", wgIP).
		Msg("captive portal: peer auth state reset by admin (whitelist + tokens + quarantine cleared)")
	if s.wsNotifier != nil {
		s.wsNotifier.NotifyNetworkPeers(networkID)
	}
	return nil
}

// CleanupWhitelistForDisconnectedPeers removes peers from whitelist when their connection is down
func (s *Service) CleanupWhitelistForDisconnectedPeers(ctx context.Context, networkID string, jumpPeerID string, activePeerIPs map[string]bool, lastHandshake map[string]time.Time) error {
	// Get current whitelist
	whitelist, err := s.repo.GetCaptivePortalWhitelist(ctx, networkID, jumpPeerID)
	if err != nil {
		return fmt.Errorf("failed to get whitelist: %w", err)
	}

	// Remove peers that are no longer active.
	// Whitelist entries may be "wgIP@endpointIP" — extract the wgIP part.
	var peers []*network.Peer
	for _, entry := range whitelist {
		wgIP, _, _ := strings.Cut(entry, "@")
		if activePeerIPs[wgIP] {
			continue
		}
		// A peer briefly without handshakes (laptop asleep) keeps its session
		// up to the idle timeout. It resumes only from the public IP that
		// signed in: the jump checks the endpoint of every peer. Without a
		// known handshake (jump interface recreated) the session ends.
		lastSeen, known := lastHandshake[wgIP]
		if known && time.Since(lastSeen) <= s.idleTimeout {
			continue
		}
		log.Info().
			Str("network_id", networkID).
			Str("jump_peer_id", jumpPeerID).
			Str("peer_ip", wgIP).
			Msg("removing disconnected peer from whitelist")

		if err := s.repo.RemoveCaptivePortalWhitelist(ctx, networkID, jumpPeerID, wgIP); err != nil {
			log.Error().Err(err).Str("peer_ip", wgIP).Msg("failed to remove peer from whitelist")
			continue
		}
		if peers == nil {
			if peers, err = s.repo.ListPeers(ctx, networkID); err != nil {
				continue
			}
		}
		if p := findPeerByVPNIP(peers, wgIP); p != nil {
			detail := "no WireGuard handshake"
			if known {
				detail = fmt.Sprintf("last WireGuard handshake %s ago (idle limit %s)", time.Since(lastSeen).Round(time.Second), s.idleTimeout)
			}
			s.recordCaptivePortalEvent(ctx, &network.CaptivePortalEvent{
				NetworkID: networkID, PeerID: p.ID, PeerIP: wgIP,
				Event: network.CaptivePortalEventTunnelInactive, Detail: detail,
			})
		}
	}

	// Notify jump peer to update firewall rules
	if s.wsNotifier != nil {
		s.wsNotifier.NotifyNetworkPeers(networkID)
	}

	return nil
}

// findPeerByVPNIP returns the peer whose WireGuard IPv4 or IPv6 address is ip
// (addresses are stored with a prefix length, ip is bare), or nil.
func findPeerByVPNIP(peers []*network.Peer, ip string) *network.Peer {
	for _, p := range peers {
		for _, addr := range []string{p.Address, p.AddressV6} {
			if addr == "" {
				continue
			}
			if idx := strings.IndexByte(addr, '/'); idx != -1 {
				addr = addr[:idx]
			}
			if addr == ip {
				return p
			}
		}
	}
	return nil
}

// peerWhitelistIP is the address a captive-portal whitelist entry is keyed by:
// the peer's IPv4 when it has one (the agent derives the IPv6 entry from it),
// else the intercepted address (IPv6-only peers).
func peerWhitelistIP(p *network.Peer, interceptedIP string) string {
	if p.Address == "" {
		return interceptedIP
	}
	if idx := strings.IndexByte(p.Address, '/'); idx != -1 {
		return p.Address[:idx]
	}
	return p.Address
}

// validateAllowedIPs checks a peer's additional allowed IPs: addresses or
// network CIDRs.
func validateAllowedIPs(entries []string) error {
	for _, e := range entries {
		if err := network.ValidateAllowedIP(e); err != nil {
			return fmt.Errorf("additional_allowed_ips: %w", err)
		}
	}
	return nil
}
