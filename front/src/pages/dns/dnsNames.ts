// Names and addresses of DNS records, as the server and the agents see them.

// sanitizeDNSLabel mirrors server-side sanitizeDNSLabel:
// lowercase + replace any non-alphanumeric / non-hyphen char with '-'.
// Used so the FQDN we display in the UI matches exactly what the agent's
// DNS server actually serves.
function sanitizeDNSLabel(s: string): string {
  if (!s) return 'peer';
  const out = s.toLowerCase().replace(/[^a-z0-9-]/g, '-');
  return out || 'peer';
}

/**
 * The full DNS name (FQDN) a peer queries to resolve a record:
 * <name>.<network-name>.<network-domain-suffix or "internal">. The route of
 * the record intentionally does NOT appear — routes are an internal grouping
 * concept and renaming a route must not change the resolved name. Wildcard
 * names keep their "*." prefix intact so the preview matches what the agent
 * serves.
 *
 *   name="nas"     → "nas.mynet.internal"
 *   name="*"       → "*.mynet.internal"
 *   name="*.api"   → "*.api.mynet.internal"
 */
export function recordFQDN(name: string, networkName: string, domainSuffix?: string): string {
  const network = sanitizeDNSLabel(networkName);
  const suffix = domainSuffix?.trim() || 'internal';
  if (name === '*') {
    return network ? `*.${network}.${suffix}` : `*.${suffix}`;
  }
  if (name.startsWith('*.')) {
    const sub = name.slice(2).toLowerCase();
    return network ? `*.${sub}.${network}.${suffix}` : `*.${sub}.${suffix}`;
  }
  const label = sanitizeDNSLabel(name);
  return network ? `${label}.${network}.${suffix}` : `${label}.${suffix}`;
}

const LABEL = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/i;

/**
 * Mirrors the server's validateDNSName: a single hostname label, or a
 * wildcard ("*" or "*.label[.label…]").
 */
export function isValidRecordName(name: string): boolean {
  if (name === '*') return true;
  if (name.startsWith('*.')) return name.slice(2).split('.').every((label) => LABEL.test(label));
  return LABEL.test(name);
}

/**
 * The network's own DNS zone, where peers get their names and where a record
 * without a zone lives: <network-name>.<domain-suffix or "internal">.
 */
export function networkZone(networkName: string, domainSuffix?: string): string {
  return `${networkName}.${domainSuffix?.trim() || 'internal'}`.toLowerCase();
}

/** The zone as stored: lower case, without the trailing dot. */
export function normalizeZone(zone: string): string {
  return zone.trim().toLowerCase().replace(/\.$/, '');
}

/** The name peers query for a record of a zone ("@" is the zone itself). */
export function zoneRecordFQDN(zone: string, name: string, ownZone: string): string {
  const z = normalizeZone(zone) || ownZone;
  const n = name.trim().toLowerCase();
  return n === '@' ? z : `${n}.${z}`;
}

// A label of a zone or record name: letters, digits, hyphens and underscores
// (service names such as _sip._tcp), not starting or ending with a hyphen.
const ZONE_LABEL = /^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$/i;

/** Mirrors the server's zone check: one or more labels. */
export function isValidZone(zone: string): boolean {
  const z = normalizeZone(zone);
  return z.length <= 253 && z.split('.').every((label) => ZONE_LABEL.test(label));
}

/**
 * Mirrors the server's check of a record name, relative to its zone: "@", or
 * labels the first of which may be "*".
 */
export function isValidZoneRecordName(name: string): boolean {
  if (name === '@') return true;
  if (!name || name.endsWith('.') || name.length > 253) return false;
  return name.split('.').every((label, i) => (i === 0 && label === '*') || ZONE_LABEL.test(label));
}

/** The record types the form offers, with an example of their value. */
export const RECORD_TYPES: { type: string; description: string; example: string }[] = [
  { type: 'A', description: 'IPv4 address', example: '10.0.0.50' },
  { type: 'AAAA', description: 'IPv6 address', example: 'fd00::50' },
  { type: 'CNAME', description: 'Alias of another name', example: 'target.example.com' },
  { type: 'MX', description: 'Mail server: priority and host', example: '10 mail.example.com' },
  { type: 'TXT', description: 'Text', example: 'v=spf1 include:_spf.example.com ~all' },
  { type: 'SRV', description: 'Service: priority, weight, port and host', example: '10 5 5060 sip.example.com' },
  { type: 'CAA', description: 'Certificate authorities allowed', example: '0 issue "letsencrypt.org"' },
  { type: 'NS', description: 'Name server', example: 'ns1.example.com' },
  { type: 'PTR', description: 'Name of an address', example: 'host.example.com' },
  { type: 'HTTPS', description: 'HTTPS service parameters', example: '1 . alpn=h2' },
  { type: 'SVCB', description: 'Service binding', example: '1 svc.example.com alpn=h2' },
  { type: 'SSHFP', description: 'SSH host key fingerprint', example: '4 2 9b5e…' },
  { type: 'TLSA', description: 'TLS certificate association (DANE)', example: '3 1 1 0d6f…' },
];
