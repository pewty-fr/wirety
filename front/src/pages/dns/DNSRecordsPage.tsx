import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { PencilSquareIcon, PlusIcon, TrashIcon } from '@heroicons/react/20/solid';
import { GlobeAltIcon, ServerStackIcon } from '@heroicons/react/24/outline';
import api from '../../api/client';
import { networkOption } from '../../utils/networks';
import {
  Alert,
  Button,
  Combobox,
  EmptyState,
  IconButton,
  Page,
  PageHeader,
  Spinner,
  Table,
  TBody,
  TD,
  TH,
  THead,
  TR,
  apiErrorMessage,
  useConfirm,
  useToast,
} from '../../components/ui';
import { useAuth } from '../../contexts/AuthContext';
import { useNetworks, useRoutes } from '../../hooks/useQueries';
import type { DNSMapping, Route } from '../../types';
import DNSRecordModal, { type EditedRecord } from './DNSRecordModal';
import { networkZone, recordFQDN } from './dnsNames';

/**
 * The addresses behind the routes of a network, route by route: the per-route
 * endpoint gives each its id and route, which editing and deleting need.
 */
function useDNSMappings(networkId: string, routes: Route[], enabled: boolean) {
  const routeIds = routes.map((r) => r.id);
  return useQuery({
    queryKey: ['dns', networkId, routeIds],
    queryFn: async () => (await Promise.all(routeIds.map((id) => api.getDNSMappings(networkId, id)))).flat(),
    enabled: enabled && !!networkId,
  });
}

/** The records of any type, in any zone, of a network. */
function useZoneRecords(networkId: string, enabled: boolean) {
  return useQuery({
    queryKey: ['dns', networkId, 'records'],
    queryFn: () => api.getDNSRecords(networkId),
    enabled: enabled && !!networkId,
  });
}

/** A row of the table: an address behind a route, or a record of any type. */
type Row = { fqdn: string; type: string; key: string } & EditedRecord;

/** Sorts names zone by zone: by their labels from the right. */
const zoneOrder = (fqdn: string) => fqdn.split('.').reverse().join('.');

/** Whether a name is in a zone, or is the zone itself. */
const inZone = (fqdn: string, zone: string) => fqdn === zone || fqdn.endsWith(`.${zone}`);

function Loading({ label }: { label: string }) {
  return (
    <div className="flex justify-center py-16 text-ink-muted" role="status">
      <Spinner className="size-5" />
      <span className="sr-only">{label}</span>
    </div>
  );
}

export default function DNSRecordsPage() {
  const { user } = useAuth();
  const isAdmin = user?.role === 'administrator';
  const navigate = useNavigate();
  const [pickedNetworkId, setPickedNetworkId] = useState('');
  const [modal, setModal] = useState<{ open: boolean; edited: EditedRecord | null }>({ open: false, edited: null });
  const { data: networks = [], isLoading: networksLoading } = useNetworks();
  // DNS records live in one network: the first one until another is picked.
  const network = networks.find((n) => n.id === pickedNetworkId) ?? networks[0];
  const networkId = network?.id ?? '';
  const { data: routes = [], isLoading: routesLoading } = useRoutes(networkId, isAdmin && !!networkId);
  const mappings = useDNSMappings(networkId, routes, isAdmin && !routesLoading);
  const zoneRecords = useZoneRecords(networkId, isAdmin);
  const routeById = useMemo(() => new Map(routes.map((r) => [r.id, r])), [routes]);
  const confirm = useConfirm();
  const toast = useToast();
  const queryClient = useQueryClient();

  const addressesOf = (m: DNSMapping) => [m.ip_address, m.ip_address_v6].filter(Boolean).join(', ');

  const rows: Row[] = useMemo(() => {
    const out: Row[] = [
      ...(mappings.data ?? []).map((m) => ({
        kind: 'route' as const,
        mapping: m,
        key: `route-${m.id}`,
        fqdn: recordFQDN(m.name, network?.name ?? '', network?.domain_suffix),
        type: [m.ip_address && 'A', m.ip_address_v6 && 'AAAA'].filter(Boolean).join(' · '),
      })),
      ...(zoneRecords.data ?? []).map((r) => ({ kind: 'record' as const, record: r, key: `record-${r.id}`, fqdn: r.fqdn, type: r.type })),
    ];
    // The network's own names first, then the other zones.
    const own = networkZone(network?.name ?? '', network?.domain_suffix);
    const rank = (row: Row) => (row.kind === 'route' || inZone(row.fqdn, own) ? 0 : 1);
    return out.sort(
      (a, b) => rank(a) - rank(b) || zoneOrder(a.fqdn).localeCompare(zoneOrder(b.fqdn)) || a.type.localeCompare(b.type),
    );
  }, [mappings.data, zoneRecords.data, network?.name, network?.domain_suffix]);

  const deleteRow = useMutation({
    mutationFn: (row: Row) =>
      row.kind === 'route'
        ? api.deleteDNSMapping(networkId, row.mapping.route_id, row.mapping.id)
        : api.deleteDNSRecord(networkId, row.record.id),
    onSuccess: (_, row) => {
      toast.success(`DNS record “${row.fqdn}” deleted`);
      void queryClient.invalidateQueries({ queryKey: ['dns'] });
    },
    onError: (err) => toast.error(apiErrorMessage(err)),
  });

  /** The accessible name of a row's buttons: records of a name differ by type and value. */
  const rowLabel = (row: Row) => (row.kind === 'route' ? row.fqdn : `${row.fqdn} ${row.type} ${row.record.value}`);

  const handleDelete = async (row: Row) => {
    const ok = await confirm({
      title: `Delete DNS record “${row.fqdn}”?`,
      message: (
        <>
          <p className="font-mono text-[13px] break-all text-ink">
            {row.kind === 'route'
              ? `${row.fqdn} → ${addressesOf(row.mapping) || 'no address'}`
              : `${row.fqdn} ${row.type} ${row.record.value}`}
          </p>
          <p className="mt-1">
            {row.kind === 'route' || !row.record.zone
              ? 'Peers will no longer resolve this name.'
              : 'Peers will get this name from the public DNS again.'}
          </p>
        </>
      ),
      confirmLabel: 'Delete record',
      destructive: true,
    });
    if (ok) deleteRow.mutate(row);
  };

  if (!isAdmin) {
    return (
      <Page>
        <PageHeader title="DNS records" />
        <Alert tone="warning" title="Administrators only">
          Only administrators can manage DNS records.
        </Alert>
      </Page>
    );
  }

  const openNew = () => setModal({ open: true, edited: null });
  const canCreate = !!network && !routesLoading;
  const newButton = (
    <Button icon={<PlusIcon className="size-4" />} onClick={openNew} disabled={!canCreate}>
      New record
    </Button>
  );

  let content;
  if (networksLoading || routesLoading || mappings.isLoading || zoneRecords.isLoading) {
    content = <Loading label="Loading DNS records…" />;
  } else if (!network) {
    content = (
      <EmptyState
        icon={ServerStackIcon}
        title="No network yet"
        description="DNS records belong to a network: create a network first."
        action={<Button onClick={() => navigate('/networks')}>Go to networks</Button>}
      />
    );
  } else if (mappings.isError || zoneRecords.isError) {
    content = (
      <Alert tone="danger" title="The DNS records could not be loaded">
        {apiErrorMessage(mappings.error ?? zoneRecords.error)}
      </Alert>
    );
  } else if (!rows.length) {
    content = (
      <EmptyState
        icon={GlobeAltIcon}
        title="No DNS record yet"
        description={`Give the peers of ${network.name} names to resolve, or override what the public DNS says about a name.`}
        action={newButton}
      />
    );
  } else {
    content = (
      <Table>
        <THead>
          <tr>
            <TH>Name</TH>
            <TH>Type</TH>
            <TH>Value</TH>
            <TH>Route</TH>
            <TH>
              <span className="sr-only">Actions</span>
            </TH>
          </tr>
        </THead>
        <TBody>
          {rows.map((row) => {
            const label = rowLabel(row);
            const route = row.kind === 'route' ? routeById.get(row.mapping.route_id) : undefined;
            return (
              <TR key={row.key} onClick={() => setModal({ open: true, edited: row })}>
                <TD>
                  <div className="font-mono text-[13px] font-medium text-ink">{row.fqdn}</div>
                  <div className="text-xs text-ink-muted">
                    {row.kind === 'route' ? `Label ${row.mapping.name}` : `TTL ${row.record.ttl} s`}
                  </div>
                </TD>
                <TD mono>{row.type}</TD>
                <TD mono>
                  {row.kind === 'route' ? (
                    <>
                      {row.mapping.ip_address && <div>{row.mapping.ip_address}</div>}
                      {row.mapping.ip_address_v6 && <div className="text-xs text-ink-muted">{row.mapping.ip_address_v6}</div>}
                    </>
                  ) : (
                    <div className="max-w-md break-all whitespace-normal">{row.record.value}</div>
                  )}
                </TD>
                <TD>
                  {row.kind === 'route' ? (
                    <>
                      <div>{route?.name ?? row.mapping.route_id}</div>
                      {route && (
                        <div className="font-mono text-xs text-ink-muted">
                          {[route.destination_cidr, route.destination_cidr_v6].filter(Boolean).join(' · ')}
                        </div>
                      )}
                    </>
                  ) : (
                    <span className="text-ink-subtle">—</span>
                  )}
                </TD>
                <TD className="w-0 text-right" onClick={(e) => e.stopPropagation()}>
                  <div className="flex justify-end gap-1">
                    <IconButton label={`Edit ${label}`} onClick={() => setModal({ open: true, edited: row })}>
                      <PencilSquareIcon className="size-4" />
                    </IconButton>
                    <IconButton label={`Delete ${label}`} tone="danger" onClick={() => handleDelete(row)}>
                      <TrashIcon className="size-4" />
                    </IconButton>
                  </div>
                </TD>
              </TR>
            );
          })}
        </TBody>
      </Table>
    );
  }

  return (
    <Page>
      <PageHeader
        title="DNS records"
        description="Names the peers of a network resolve inside the VPN: addresses behind its routes, and records of any type, in its zone or overriding any other."
        actions={newButton}
      />

      {networks.length > 0 && (
        <Combobox
          label="Network"
          value={networkId}
          onChange={(id) => id && setPickedNetworkId(id)}
          options={networks.map(networkOption)}
          placeholder="Select a network…"
          className="w-full sm:w-72"
        />
      )}

      {content}

      {network && (
        <DNSRecordModal
          isOpen={modal.open}
          onClose={() => setModal({ open: false, edited: null })}
          edited={modal.edited}
          network={network}
          routes={routes}
        />
      )}
    </Page>
  );
}
