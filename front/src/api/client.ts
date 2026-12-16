import axios from 'axios';
import type { AxiosInstance } from 'axios';
import { rememberReturnPath } from '../auth/reauth';
import type { Network, Peer, IPAMAllocation, User, PaginatedResponse, PeerConnectivityStatus, ACL, Group, Policy, PolicyRule, Route, DNSMapping, DNSRecord, DNSRecordInput, PeerReachability, APIToken, CaptivePortalEvent } from '../types';

class ApiClient {
  private client: AxiosInstance;

  // Singleton promise for the session-verify call.
  // When multiple concurrent requests all receive a 401 at the same time (e.g.
  // after an OIDC token refresh), they must NOT each independently fire a
  // /users/me verify request — that creates a "thundering herd" that floods the
  // server.  Instead they all await the same promise; whichever goroutine settles
  // first determines whether everyone retries or redirects to login.
  private sessionVerifyPromise: Promise<boolean> | null = null;

  constructor() {
    const apiBaseUrl = '/api/v1';
    this.client = axios.create({
      baseURL: apiBaseUrl,
      withCredentials: true, // send session cookie automatically
      headers: {
        'Content-Type': 'application/json',
      },
    });

    // Redirect to login on 401 (session expired or not authenticated).
    // Before redirecting, we verify the session via a direct fetch call (bypassing
    // this interceptor) so that a transient 401 caused by an in-flight token refresh
    // does not unnecessarily log the user out.  The server refreshes tokens
    // transparently in its middleware, so a single retry is sufficient.
    this.client.interceptors.response.use(
      (response) => response,
      async (error) => {
        if (error.response?.status === 401) {
          // Avoid redirect loop if already on login / root page
          if (window.location.pathname.startsWith('/login') || window.location.pathname === '/') {
            return Promise.reject(error);
          }

          // Don't retry a request that is already a retry (avoids infinite loops)
          if (error.config?._retry) {
            rememberReturnPath();
            window.location.href = '/?session_expired=1';
            return Promise.reject(error);
          }

          try {
            // Deduplicate concurrent session-verify calls: if one is already in
            // flight, all concurrent 401s share that single promise rather than
            // each firing their own /users/me request (thundering herd).
            if (!this.sessionVerifyPromise) {
              this.sessionVerifyPromise = fetch('/api/v1/users/me', { credentials: 'include' })
                .then(r => r.ok)
                .catch(() => false)
                .finally(() => { this.sessionVerifyPromise = null; });
            }
            const sessionOk = await this.sessionVerifyPromise;
            if (sessionOk) {
              // Session is valid (server refreshed the token) — retry original request once
              error.config._retry = true;
              return this.client.request(error.config);
            }
          } catch {
            // Network error — fall through to redirect
          }

          rememberReturnPath();
          window.location.href = '/?session_expired=1';
        }
        return Promise.reject(error);
      }
    );
  }

  // Networks
  async getNetworks(page: number = 1, pageSize: number = 20, filter?: string): Promise<PaginatedResponse<Network>> {
    const params = new URLSearchParams({ page: page.toString(), page_size: pageSize.toString() });
    if (filter) params.append('filter', filter);
    const response = await this.client.get(`/networks?${params}`);
    return response.data;
  }

  async getNetwork(id: string): Promise<Network> {
    const response = await this.client.get(`/networks/${id}`);
    return response.data;
  }

  async createNetwork(data: { name: string; cidr?: string; cidr_v6?: string; dns?: string[]; domain_suffix?: string; default_group_ids?: string[] }): Promise<Network> {
    const response = await this.client.post('/networks', data);
    return response.data;
  }

  async updateNetwork(id: string, data: { name?: string; cidr?: string; cidr_v6?: string; dns?: string[]; domain_suffix?: string; default_group_ids?: string[] }): Promise<Network> {
    const response = await this.client.put(`/networks/${id}`, data);
    return response.data;
  }

  async deleteNetwork(id: string): Promise<void> {
    await this.client.delete(`/networks/${id}`);
  }

  // Peers - Get all peers from all networks
  async getAllPeers(page: number = 1, pageSize: number = 20): Promise<{ peers: Peer[], total: number }> {
    // Since there's no global /peers endpoint, we need to fetch all networks first
    // then get peers for each network
    const networks = await this.getNetworks(1, 100); // Get up to 100 networks
    const allPeers: Peer[] = [];
    
    for (const network of networks.data) {
      try {
        const params = new URLSearchParams({ page: '1', page_size: '1000' });
        const response = await this.client.get(`/networks/${network.id}/peers?${params}`);
        const peers = response.data.data || [];
        // Add network info to each peer and fetch session status for agents
        for (const peer of peers) {
          peer.network_id = network.id;
          peer.network_name = network.name;
          // Fetch connectivity status (last_seen / has_active_agent)
          try {
            peer.session_status = await this.getPeerConnectivityStatus(network.id, peer.id);
          } catch (error) {
            console.warn(`Failed to fetch session status for peer ${peer.id}:`, error);
          }
        }
        allPeers.push(...peers);
      } catch (error) {
        console.warn(`Failed to fetch peers for network ${network.id}:`, error);
      }
    }
    
    // Simple client-side pagination
    const start = (page - 1) * pageSize;
    const end = start + pageSize;
    const paginatedPeers = allPeers.slice(start, end);
    
    return {
      peers: paginatedPeers,
      total: allPeers.length
    };
  }

  async getPeers(networkId: string, page: number = 1, pageSize: number = 20): Promise<PaginatedResponse<Peer>> {
    const params = new URLSearchParams({ page: page.toString(), page_size: pageSize.toString() });
    const response = await this.client.get(`/networks/${networkId}/peers?${params}`);
    return response.data;
  }

  async getAllNetworkPeers(networkId: string): Promise<Peer[]> {
    // Get all peers for a network (no pagination)
    const params = new URLSearchParams({ page: '1', page_size: '1000' });
    const response = await this.client.get(`/networks/${networkId}/peers?${params}`);
    return response.data.data || [];
  }

  async getPeerConnectivityStatus(networkId: string, peerId: string): Promise<PeerConnectivityStatus> {
    const response = await this.client.get(`/networks/${networkId}/peers/${peerId}/session`);
    return response.data;
  }

  async getPeer(networkId: string, peerId: string): Promise<Peer> {
    const response = await this.client.get(`/networks/${networkId}/peers/${peerId}`);
    const peer = response.data;
    // Fetch connectivity status (last_seen / has_active_agent)
    try {
      peer.session_status = await this.getPeerConnectivityStatus(networkId, peerId);
    } catch (error) {
      console.warn(`Failed to fetch session status for peer ${peerId}:`, error);
    }
    return peer;
  }

  async createPeer(networkId: string, data: {
    name: string;
    endpoint?: string;
    listen_port?: number;
    is_jump: boolean;
    use_agent: boolean;
    owner_id?: string;
    additional_allowed_ips?: string[];
  }): Promise<Peer> {
    const response = await this.client.post(`/networks/${networkId}/peers`, data);
    return response.data;
  }

  async updatePeer(networkId: string, peerId: string, data: {
    name?: string;
    endpoint?: string;
    listen_port?: number;
    owner_id?: string;
    additional_allowed_ips?: string[];
  }): Promise<Peer> {
    const response = await this.client.put(`/networks/${networkId}/peers/${peerId}`, data);
    return response.data;
  }

  async deletePeer(networkId: string, peerId: string): Promise<void> {
    await this.client.delete(`/networks/${networkId}/peers/${peerId}`);
  }

  /**
   * Revokes a peer's captive-portal authentication.  The peer remains in the
   * network — only its authenticated session is cleared.  The next request
   * from the peer will hit the captive portal and be redirected to SSO.
   */
  async revokePeerAuthentication(networkId: string, peerId: string): Promise<void> {
    await this.client.post(`/networks/${networkId}/peers/${peerId}/revoke-auth`);
  }

  /** A peer's captive-portal access history (sign-ins and why access ended), newest first. */
  async getPeerCaptivePortalEvents(networkId: string, peerId: string, limit: number = 10): Promise<CaptivePortalEvent[]> {
    const response = await this.client.get(`/networks/${networkId}/peers/${peerId}/captive-portal-events?limit=${limit}`);
    return response.data;
  }

  async getPeerReachability(networkId: string, peerId: string): Promise<PeerReachability> {
    const response = await this.client.get(`/networks/${networkId}/peers/${peerId}/reachability`);
    return response.data;
  }

  async getPeerConfig(networkId: string, peerId: string): Promise<string> {
    const response = await this.client.get(`/networks/${networkId}/peers/${peerId}/config`);
    // API returns { config: string }
    return response.data.config;
  }

  // IPAM
  async getIPAMAllocations(page: number = 1, pageSize: number = 20, filter?: string): Promise<{ data: IPAMAllocation[], total: number, page: number, page_size: number }> {
    const params = new URLSearchParams({ page: page.toString(), page_size: pageSize.toString() });
    if (filter) params.append('filter', filter);
    const response = await this.client.get(`/ipam?${params}`);
    return response.data;
  }

  async getNetworkIPAM(networkId: string): Promise<IPAMAllocation[]> {
    const response = await this.client.get(`/ipam/networks/${networkId}`);
    return response.data;
  }

  async getSuggestedCIDRs(maxPeers: number, count: number = 10, baseCIDR: string = '10.0.0.0/8'): Promise<{
    base_cidr: string;
    requested_max_peers: number;
    suggested_prefix: number;
    usable_hosts: number;
    cidrs: string[];
  }> {
    const params = new URLSearchParams({
      max_peers: maxPeers.toString(),
      count: count.toString(),
      base_cidr: baseCIDR,
    });
    const response = await this.client.get(`/ipam/available-cidrs?${params}`);
    return response.data;
  }

  // Users
  async getCurrentUser(): Promise<User> {
    const response = await this.client.get('/users/me');
    return response.data;
  }

  async getUsers(page: number = 1, pageSize: number = 20): Promise<User[]> {
    const params = new URLSearchParams({ page: page.toString(), page_size: pageSize.toString() });
    const response = await this.client.get(`/users?${params}`);
    // Backend returns array directly, not paginated response
    return response.data;
  }

  async getUser(id: string): Promise<User> {
    const response = await this.client.get(`/users/${id}`);
    return response.data;
  }

  async updateUser(id: string, data: {
    name?: string;
    role?: string;
    authorized_networks?: string[];
    password?: string;
  }): Promise<User> {
    const response = await this.client.put(`/users/${id}`, data);
    return response.data;
  }

  async createUser(data: {
    email: string;
    name: string;
    role: 'administrator' | 'user';
    authorized_networks?: string[];
    password: string;
  }): Promise<User> {
    const response = await this.client.post('/users', data);
    return response.data;
  }

  async deleteUser(id: string): Promise<void> {
    await this.client.delete(`/users/${id}`);
  }

  async getDefaultPermissions(): Promise<{
    default_role: 'administrator' | 'user';
    default_authorized_networks: string[];
  }> {
    const response = await this.client.get('/users/defaults');
    return response.data;
  }

  async updateDefaultPermissions(data: {
    default_role: 'administrator' | 'user';
    default_authorized_networks: string[];
  }): Promise<{
    default_role: 'administrator' | 'user';
    default_authorized_networks: string[];
  }> {
    const response = await this.client.put('/users/defaults', data);
    return response.data;
  }

  // ACL
  async getACL(networkId: string): Promise<ACL> {
    const response = await this.client.get(`/networks/${networkId}/acl`);
    return response.data;
  }

  // Groups
  async getAllGroups(): Promise<Group[]> {
    // Get all groups from all networks
    const networks = await this.getNetworks(1, 100); // Get up to 100 networks
    const allGroups: Group[] = [];
    
    for (const network of networks.data) {
      try {
        const response = await this.client.get(`/networks/${network.id}/groups`);
        const groups = response.data || [];
        // Add network info to each group
        for (const group of groups) {
          group.network_id = network.id;
          group.network_name = network.name;
        }
        allGroups.push(...groups);
      } catch (error) {
        console.warn(`Failed to fetch groups for network ${network.id}:`, error);
      }
    }
    
    return allGroups;
  }

  async getGroups(networkId: string): Promise<Group[]> {
    const response = await this.client.get(`/networks/${networkId}/groups`);
    return response.data;
  }

  async getGroup(networkId: string, groupId: string): Promise<Group> {
    const response = await this.client.get(`/networks/${networkId}/groups/${groupId}`);
    return response.data;
  }

  async createGroup(networkId: string, data: { name: string; description?: string; priority?: number }): Promise<Group> {
    const response = await this.client.post(`/networks/${networkId}/groups`, data);
    return response.data;
  }

  async updateGroup(networkId: string, groupId: string, data: { name?: string; description?: string; priority?: number }): Promise<Group> {
    const response = await this.client.put(`/networks/${networkId}/groups/${groupId}`, data);
    return response.data;
  }

  async deleteGroup(networkId: string, groupId: string): Promise<void> {
    await this.client.delete(`/networks/${networkId}/groups/${groupId}`);
  }

  async addPeerToGroup(networkId: string, groupId: string, peerId: string): Promise<void> {
    await this.client.post(`/networks/${networkId}/groups/${groupId}/peers/${peerId}`);
  }

  async removePeerFromGroup(networkId: string, groupId: string, peerId: string): Promise<void> {
    await this.client.delete(`/networks/${networkId}/groups/${groupId}/peers/${peerId}`);
  }

  async getGroupPolicies(networkId: string, groupId: string): Promise<Policy[]> {
    const response = await this.client.get(`/networks/${networkId}/groups/${groupId}/policies`);
    return response.data;
  }

  async attachPolicyToGroup(networkId: string, groupId: string, policyId: string): Promise<void> {
    await this.client.post(`/networks/${networkId}/groups/${groupId}/policies/${policyId}`);
  }

  async detachPolicyFromGroup(networkId: string, groupId: string, policyId: string): Promise<void> {
    await this.client.delete(`/networks/${networkId}/groups/${groupId}/policies/${policyId}`);
  }

  async reorderGroupPolicies(networkId: string, groupId: string, policyIds: string[]): Promise<void> {
    await this.client.put(`/networks/${networkId}/groups/${groupId}/policies/order`, { policy_ids: policyIds });
  }

  async getGroupRoutes(networkId: string, groupId: string): Promise<Route[]> {
    const response = await this.client.get(`/networks/${networkId}/groups/${groupId}/routes`);
    return response.data;
  }

  async attachRouteToGroup(networkId: string, groupId: string, routeId: string): Promise<void> {
    await this.client.post(`/networks/${networkId}/groups/${groupId}/routes/${routeId}`);
  }

  async detachRouteFromGroup(networkId: string, groupId: string, routeId: string): Promise<void> {
    await this.client.delete(`/networks/${networkId}/groups/${groupId}/routes/${routeId}`);
  }

  // Policies
  async getAllPolicies(): Promise<Policy[]> {
    // Get all policies from all networks
    const networks = await this.getNetworks(1, 100); // Get up to 100 networks
    const allPolicies: Policy[] = [];
    
    for (const network of networks.data) {
      try {
        const response = await this.client.get(`/networks/${network.id}/policies`);
        const policies = response.data || [];
        // Add network info to each policy
        for (const policy of policies) {
          policy.network_id = network.id;
          policy.network_name = network.name;
        }
        allPolicies.push(...policies);
      } catch (error) {
        console.warn(`Failed to fetch policies for network ${network.id}:`, error);
      }
    }
    
    return allPolicies;
  }

  async getPolicies(networkId: string): Promise<Policy[]> {
    const response = await this.client.get(`/networks/${networkId}/policies`);
    return response.data;
  }

  async getPolicy(networkId: string, policyId: string): Promise<Policy> {
    const response = await this.client.get(`/networks/${networkId}/policies/${policyId}`);
    return response.data;
  }

  async createPolicy(networkId: string, data: { name: string; description?: string; rules?: Omit<PolicyRule, 'id'>[] }): Promise<Policy> {
    const response = await this.client.post(`/networks/${networkId}/policies`, data);
    return response.data;
  }

  async updatePolicy(networkId: string, policyId: string, data: { name?: string; description?: string }): Promise<Policy> {
    const response = await this.client.put(`/networks/${networkId}/policies/${policyId}`, data);
    return response.data;
  }

  async deletePolicy(networkId: string, policyId: string): Promise<void> {
    await this.client.delete(`/networks/${networkId}/policies/${policyId}`);
  }

  async addRuleToPolicy(networkId: string, policyId: string, rule: Omit<PolicyRule, 'id'>): Promise<PolicyRule> {
    const response = await this.client.post(`/networks/${networkId}/policies/${policyId}/rules`, rule);
    return response.data;
  }

  async removeRuleFromPolicy(networkId: string, policyId: string, ruleId: string): Promise<void> {
    await this.client.delete(`/networks/${networkId}/policies/${policyId}/rules/${ruleId}`);
  }

  // Routes
  async getAllRoutes(): Promise<Route[]> {
    // Get all routes from all networks
    const networks = await this.getNetworks(1, 100); // Get up to 100 networks
    const allRoutes: Route[] = [];
    
    for (const network of networks.data) {
      try {
        const response = await this.client.get(`/networks/${network.id}/routes`);
        const routes = response.data || [];
        // Add network info to each route
        for (const route of routes) {
          route.network_id = network.id;
          route.network_name = network.name;
        }
        allRoutes.push(...routes);
      } catch (error) {
        console.warn(`Failed to fetch routes for network ${network.id}:`, error);
      }
    }
    
    return allRoutes;
  }

  async getRoutes(networkId: string): Promise<Route[]> {
    const response = await this.client.get(`/networks/${networkId}/routes`);
    return response.data;
  }

  async getRoute(networkId: string, routeId: string): Promise<Route> {
    const response = await this.client.get(`/networks/${networkId}/routes/${routeId}`);
    return response.data;
  }

  async createRoute(networkId: string, data: {
    name: string;
    description?: string;
    /** IPv4 destination CIDR (optional if destination_cidr_v6 is set) */
    destination_cidr?: string;
    /** IPv6 destination CIDR (optional if destination_cidr is set).  At least one is required. */
    destination_cidr_v6?: string;
    jump_peer_id: string;
    domain_suffix?: string;
  }): Promise<Route> {
    const response = await this.client.post(`/networks/${networkId}/routes`, data);
    return response.data;
  }

  async updateRoute(networkId: string, routeId: string, data: {
    name?: string;
    description?: string;
    destination_cidr?: string;
    destination_cidr_v6?: string;
    jump_peer_id?: string;
    domain_suffix?: string;
  }): Promise<Route> {
    const response = await this.client.put(`/networks/${networkId}/routes/${routeId}`, data);
    return response.data;
  }

  async deleteRoute(networkId: string, routeId: string): Promise<void> {
    await this.client.delete(`/networks/${networkId}/routes/${routeId}`);
  }

  // DNS Mappings
  async getDNSMappings(networkId: string, routeId: string): Promise<DNSMapping[]> {
    const response = await this.client.get(`/networks/${networkId}/routes/${routeId}/dns`);
    return response.data;
  }

  async createDNSMapping(networkId: string, routeId: string, data: {
    name: string;
    /** IPv4 address (optional if ip_address_v6 is set) */
    ip_address?: string;
    /** IPv6 address (optional if ip_address is set).  At least one is required. */
    ip_address_v6?: string;
  }): Promise<DNSMapping> {
    const response = await this.client.post(`/networks/${networkId}/routes/${routeId}/dns`, data);
    return response.data;
  }

  async updateDNSMapping(networkId: string, routeId: string, dnsId: string, data: {
    name?: string;
    ip_address?: string;
    ip_address_v6?: string;
  }): Promise<DNSMapping> {
    const response = await this.client.put(`/networks/${networkId}/routes/${routeId}/dns/${dnsId}`, data);
    return response.data;
  }

  async deleteDNSMapping(networkId: string, routeId: string, dnsId: string): Promise<void> {
    await this.client.delete(`/networks/${networkId}/routes/${routeId}/dns/${dnsId}`);
  }

  // DNS records of any type, in any zone
  async getDNSRecords(networkId: string): Promise<DNSRecord[]> {
    const response = await this.client.get(`/networks/${networkId}/dns/records`);
    return response.data ?? [];
  }

  async createDNSRecord(networkId: string, data: DNSRecordInput): Promise<DNSRecord> {
    const response = await this.client.post(`/networks/${networkId}/dns/records`, data);
    return response.data;
  }

  /** Replaces every field of the record. */
  async updateDNSRecord(networkId: string, recordId: string, data: DNSRecordInput): Promise<DNSRecord> {
    const response = await this.client.put(`/networks/${networkId}/dns/records/${recordId}`, data);
    return response.data;
  }

  async deleteDNSRecord(networkId: string, recordId: string): Promise<void> {
    await this.client.delete(`/networks/${networkId}/dns/records/${recordId}`);
  }

  // API Tokens
  async listAPITokens(): Promise<APIToken[]> {
    const response = await this.client.get('/users/me/tokens');
    return response.data ?? [];
  }

  async createAPIToken(data: { name: string; expires_at?: string }): Promise<APIToken> {
    const response = await this.client.post('/users/me/tokens', data);
    return response.data;
  }

  async deleteAPIToken(tokenId: string): Promise<void> {
    await this.client.delete(`/users/me/tokens/${tokenId}`);
  }
}

export const api = new ApiClient();
export default api;
