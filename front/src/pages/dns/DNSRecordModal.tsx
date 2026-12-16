import { useEffect, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import api from '../../api/client';
import { Combobox, FormModal, TextInput, apiErrorMessage, useToast } from '../../components/ui';
import type { DNSMapping, DNSRecord, DNSRecordInput, Network, Route } from '../../types';
import { isIPv4, isIPv6 } from '../../utils/validation';
import {
  RECORD_TYPES,
  isValidRecordName,
  isValidZone,
  isValidZoneRecordName,
  networkZone,
  normalizeZone,
  recordFQDN,
  zoneRecordFQDN,
} from './dnsNames';

/** What the dialog edits: an address behind a route, or a record of any type. */
export type EditedRecord = { kind: 'route'; mapping: DNSMapping } | { kind: 'record'; record: DNSRecord };

/** The type choice for an address behind a route (a DNS mapping). */
const ROUTE = 'route';
/** The type choice for a type the list does not offer. */
const OTHER = 'other';
const MAX_TTL = 604800;

interface RecordForm {
  /** ROUTE, a type of RECORD_TYPES, or OTHER. */
  type: string;
  otherType: string;
  name: string;
  // An address behind a route
  routeId: string;
  ip: string;
  ipV6: string;
  // A record of any type
  zone: string;
  value: string;
  ttl: string;
}

type FieldErrors = Partial<Record<keyof RecordForm, string>>;

const offeredTypes = new Set(RECORD_TYPES.map((t) => t.type));

function formFrom(edited: EditedRecord | null, hasRoutes: boolean): RecordForm {
  const empty: RecordForm = {
    type: hasRoutes ? ROUTE : 'A',
    otherType: '',
    name: '',
    routeId: '',
    ip: '',
    ipV6: '',
    zone: '',
    value: '',
    ttl: '',
  };
  if (edited?.kind === 'route') {
    const m = edited.mapping;
    return { ...empty, type: ROUTE, name: m.name, routeId: m.route_id, ip: m.ip_address ?? '', ipV6: m.ip_address_v6 ?? '' };
  }
  if (edited?.kind === 'record') {
    const r = edited.record;
    const offered = offeredTypes.has(r.type);
    return {
      ...empty,
      type: offered ? r.type : OTHER,
      otherType: offered ? '' : r.type,
      name: r.name,
      zone: r.zone,
      value: r.value,
      ttl: String(r.ttl),
    };
  }
  return empty;
}

/** How to write the value of a record of a type, in a zone. */
function valueHint(type: string, zone: string): string {
  switch (type) {
    case 'A':
    case 'AAAA':
      return 'Any address: unlike an address behind a route, it is not checked against a route.';
    case 'TXT':
      return 'Typed without quotes, the text is one string.';
    case 'CNAME':
      return `The name this one is an alias of, written in full (git.${zone} rather than git); @ stands for ${zone}. A name with a CNAME record has no other record.`;
    default:
      return `In zone file format, with names written in full (mail.${zone} rather than mail); @ stands for ${zone}.`;
  }
}

/**
 * Creates or edits a DNS record of a network: an address behind a route, in
 * the network's zone, or a record of any type in any zone.
 */
export default function DNSRecordModal({
  isOpen,
  onClose,
  edited,
  network,
  routes,
}: {
  isOpen: boolean;
  onClose: () => void;
  /** The record to edit, or null to create one. */
  edited: EditedRecord | null;
  network: Network;
  /** The routes of the network. */
  routes: Route[];
}) {
  const toast = useToast();
  const queryClient = useQueryClient();
  const hasRoutes = routes.length > 0;
  const [form, setForm] = useState<RecordForm>(() => formFrom(edited, hasRoutes));
  const [errors, setErrors] = useState<FieldErrors>({});
  const [submitError, setSubmitError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);

  useEffect(() => {
    if (!isOpen) return;
    setForm(formFrom(edited, hasRoutes));
    setErrors({});
    setSubmitError(null);
  }, [isOpen, edited, hasRoutes]);

  const set = <K extends keyof RecordForm>(key: K, value: RecordForm[K]) => setForm((f) => ({ ...f, [key]: value }));
  const isRoute = form.type === ROUTE;
  const recordType = form.type === OTHER ? form.otherType.trim().toUpperCase() : form.type;
  const route = routes.find((r) => r.id === form.routeId);
  const name = form.name.trim();
  const ip = form.ip.trim();
  const ipV6 = form.ipV6.trim();
  const value = form.value.trim();
  const ttl = form.ttl.trim();
  const ownZone = networkZone(network.name, network.domain_suffix);
  const fqdn = isRoute ? recordFQDN(name, network.name, network.domain_suffix) : zoneRecordFQDN(form.zone, name, ownZone);
  const example = RECORD_TYPES.find((t) => t.type === recordType)?.example;

  const typeOptions = [
    // An existing record of any type cannot become an address behind a route.
    ...(edited?.kind === 'record'
      ? []
      : [
          {
            value: ROUTE,
            label: 'Address behind a route',
            description: hasRoutes ? `A and AAAA, checked against the route` : 'Create a route first',
            disabled: !hasRoutes,
          },
        ]),
    ...RECORD_TYPES.map((t) => ({ value: t.type, label: t.type, description: t.description })),
    { value: OTHER, label: 'Other type…', description: 'Any type by its name, or TYPE and its number' },
  ];

  const validate = () => {
    const e: FieldErrors = {};
    if (isRoute) {
      if (!form.routeId) e.routeId = 'Choose the route the addresses are behind.';
      if (!name) e.name = 'Give the record a name.';
      else if (!isValidRecordName(name)) e.name = 'Use letters, digits and hyphens (not at the start or end), or * for a wildcard.';
      if (!ip && !ipV6) e.ip = 'Enter an IPv4 or an IPv6 address, or both.';
      else if (ip && !isIPv4(ip)) e.ip = 'Enter an IPv4 address, e.g. 10.0.0.50.';
      else if (ip && route && !route.destination_cidr) e.ip = `Route “${route.name}” has no IPv4 destination.`;
      if (ipV6 && !isIPv6(ipV6)) e.ipV6 = 'Enter an IPv6 address, e.g. fd00::50.';
      else if (ipV6 && route && !route.destination_cidr_v6) e.ipV6 = `Route “${route.name}” has no IPv6 destination.`;
    } else {
      if (form.type === OTHER && !/^[A-Za-z][A-Za-z0-9-]*$/.test(form.otherType.trim()))
        e.otherType = 'Enter the name of a record type, e.g. NAPTR, or TYPE and its number.';
      if (form.zone.trim() && !isValidZone(form.zone))
        e.zone = 'Use labels of letters, digits, hyphens and underscores separated by dots, e.g. example.com.';
      if (!name) e.name = 'Give the record a name, or @ for the zone itself.';
      else if (!isValidZoneRecordName(name))
        e.name = 'Use labels of letters, digits, hyphens and underscores, relative to the zone, or * for a wildcard.';
      if (!value) e.value = 'Enter the value of the record.';
      else if (recordType === 'A' && !isIPv4(value)) e.value = 'Enter an IPv4 address, e.g. 10.0.0.50.';
      else if (recordType === 'AAAA' && !isIPv6(value)) e.value = 'Enter an IPv6 address, e.g. fd00::50.';
      if (ttl && (!/^\d+$/.test(ttl) || Number(ttl) < 1 || Number(ttl) > MAX_TTL))
        e.ttl = `Enter a number of seconds, from 1 to ${MAX_TTL} (a week).`;
    }
    setErrors(e);
    return !Object.values(e).some(Boolean);
  };

  const save = async (): Promise<string> => {
    if (isRoute) {
      // An empty address in an update removes it.
      if (edited?.kind === 'route') {
        const m = edited.mapping;
        await api.updateDNSMapping(network.id, m.route_id, m.id, { name, ip_address: ip, ip_address_v6: ipV6 });
      } else {
        await api.createDNSMapping(network.id, form.routeId, { name, ip_address: ip || undefined, ip_address_v6: ipV6 || undefined });
      }
      return fqdn;
    }
    const body: DNSRecordInput = { name, type: recordType, value };
    const zone = normalizeZone(form.zone);
    if (zone) body.zone = zone;
    if (ttl) body.ttl = Number(ttl);
    const saved =
      edited?.kind === 'record'
        ? await api.updateDNSRecord(network.id, edited.record.id, body)
        : await api.createDNSRecord(network.id, body);
    return saved.fqdn;
  };

  const handleSubmit = async () => {
    setSubmitError(null);
    if (!validate()) return;
    setSubmitting(true);
    let savedName: string;
    try {
      savedName = await save();
    } catch (err) {
      setSubmitError(apiErrorMessage(err));
      setSubmitting(false);
      return;
    }
    toast.success(`DNS record “${savedName}” ${edited ? 'saved' : 'created'}`);
    void queryClient.invalidateQueries({ queryKey: ['dns'] });
    setSubmitting(false);
    onClose();
  };

  const nameHint = name ? (
    <>
      Resolves as <span className="font-mono text-ink-secondary">{fqdn}</span>
    </>
  ) : isRoute ? (
    'A hostname label, or * for a wildcard.'
  ) : (
    'Relative to the zone: @ for the zone itself, * for a wildcard.'
  );

  return (
    <FormModal
      isOpen={isOpen}
      onClose={onClose}
      title={edited ? 'Edit DNS record' : 'New DNS record'}
      description={
        edited
          ? `In network ${network.name}. Changes apply when you save.`
          : `A name the peers of network ${network.name} resolve, in its zone or in any other one, public ones included.`
      }
      onSubmit={handleSubmit}
      submitLabel={edited ? 'Save changes' : 'Create record'}
      submitting={submitting}
      error={submitError}
    >
      <Combobox
        label="Type"
        required
        value={form.type}
        onChange={(type) => {
          set('type', type);
          setErrors({});
        }}
        options={typeOptions}
        disabled={edited?.kind === 'route'}
        hint={
          edited?.kind === 'route'
            ? 'An address behind a route stays one.'
            : isRoute
              ? `In ${ownZone}. For another zone, choose A or AAAA.`
              : undefined
        }
      />
      {form.type === OTHER && (
        <TextInput
          label="Type name"
          required
          mono
          value={form.otherType}
          onChange={(e) => set('otherType', e.target.value)}
          placeholder="NAPTR"
          error={errors.otherType}
        />
      )}

      {isRoute ? (
        <>
          <Combobox
            label="Route"
            required
            value={form.routeId}
            onChange={(id) => set('routeId', id)}
            options={routes.map((r) => ({
              value: r.id,
              label: r.name,
              description: [r.destination_cidr, r.destination_cidr_v6].filter(Boolean).join(' · '),
            }))}
            placeholder="Select a route…"
            disabled={!!edited}
            error={errors.routeId}
            hint={edited ? 'A record stays on its route.' : 'The addresses must be in its destinations.'}
          />
          <TextInput
            label="Name"
            required
            value={form.name}
            onChange={(e) => set('name', e.target.value)}
            placeholder="nas"
            error={errors.name}
            autoFocus={!edited}
            hint={nameHint}
          />
          <div className="grid gap-4 sm:grid-cols-2">
            <TextInput
              label="IPv4 address"
              mono
              value={form.ip}
              onChange={(e) => set('ip', e.target.value)}
              placeholder="10.0.0.50"
              error={errors.ip}
              hint={route?.destination_cidr ? `In ${route.destination_cidr}` : 'At least one address, IPv4 or IPv6.'}
            />
            <TextInput
              label="IPv6 address"
              mono
              value={form.ipV6}
              onChange={(e) => set('ipV6', e.target.value)}
              placeholder="fd00::50"
              error={errors.ipV6}
              hint={route?.destination_cidr_v6 ? `In ${route.destination_cidr_v6}` : undefined}
            />
          </div>
        </>
      ) : (
        <>
          <div className="grid gap-4 sm:grid-cols-2">
            <TextInput
              label="Name"
              required
              mono
              value={form.name}
              onChange={(e) => set('name', e.target.value)}
              placeholder={recordType === 'MX' || recordType === 'CAA' ? '@' : 'git'}
              error={errors.name}
              hint={nameHint}
            />
            <TextInput
              label="Zone"
              mono
              value={form.zone}
              onChange={(e) => set('zone', e.target.value)}
              placeholder={ownZone}
              error={errors.zone}
              hint={`Empty for ${ownZone}. In any other zone, only the names declared here are overridden.`}
            />
          </div>
          <TextInput
            label="Value"
            required
            mono
            value={form.value}
            onChange={(e) => set('value', e.target.value)}
            placeholder={example}
            error={errors.value}
            hint={valueHint(recordType, normalizeZone(form.zone) || ownZone)}
          />
          <TextInput
            label="TTL"
            mono
            inputMode="numeric"
            value={form.ttl}
            onChange={(e) => set('ttl', e.target.value)}
            placeholder="60"
            error={errors.ttl}
            hint="Seconds the peers keep the answer. 60 when empty."
            className="sm:w-48"
          />
        </>
      )}
    </FormModal>
  );
}
