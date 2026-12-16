import { screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import { server } from '../../test/setup';
import { db, requestsTo, seedDNSRecord, seedNetwork, seedPeer, seedRoute } from '../../test/fakeApi';
import { findDialog, pick } from '../../test/helpers';
import { renderApp } from '../../test/renderApp';
import type { DNSMapping } from '../../types';

function seedRecord(routeId: string, over: Partial<DNSMapping> = {}): DNSMapping {
  const record: DNSMapping = {
    id: `rec-${db.dns.length + 1}`,
    route_id: routeId,
    name: 'nas',
    created_at: '2026-10-01T10:00:00Z',
    updated_at: '2026-10-01T10:00:00Z',
    ...over,
  };
  db.dns.push(record);
  return record;
}

function seedCorp() {
  const net = seedNetwork({ name: 'corp', domain_suffix: 'internal' });
  const jump = seedPeer(net.id, { name: 'jump-paris', is_jump: true });
  const dc = seedRoute(net.id, {
    name: 'datacenter',
    destination_cidr: '10.0.0.0/16',
    destination_cidr_v6: 'fd00:10::/64',
    jump_peer_id: jump.id,
  });
  const office = seedRoute(net.id, { name: 'office', destination_cidr: '192.168.1.0/24', jump_peer_id: jump.id });
  return { net, jump, dc, office };
}

const creations = () => requestsTo('POST', /\/dns$/);

async function openNewRecord(user: UserEvent) {
  // Enabled once the routes of the network are known.
  const button = (await screen.findAllByRole('button', { name: 'New record' }))[0];
  await waitFor(() => expect(button).toBeEnabled());
  await user.click(button);
  return findDialog('New DNS record');
}

describe('DNS records', () => {
  it('lists the records of the first network with their full name', async () => {
    const { dc, office } = seedCorp();
    seedRecord(dc.id, { name: 'nas', ip_address: '10.0.0.50', ip_address_v6: 'fd00:10::50' });
    seedRecord(office.id, { name: 'printer', ip_address: '192.168.1.20' });
    renderApp('/dns');

    const table = await screen.findByRole('table');
    expect(screen.getByRole('combobox', { name: 'Network' })).toHaveValue('corp');
    expect(within(table).getByText('nas.corp.internal')).toBeInTheDocument();
    expect(within(table).getByText('10.0.0.50')).toBeInTheDocument();
    expect(within(table).getByText('fd00:10::50')).toBeInTheDocument();
    expect(within(table).getByText('datacenter')).toBeInTheDocument();
    expect(within(table).getByText('printer.corp.internal')).toBeInTheDocument();
    expect(within(table).getByText('office')).toBeInTheDocument();
  });

  it('shows the records of the network picked', async () => {
    const { dc } = seedCorp();
    seedRecord(dc.id, { name: 'nas', ip_address: '10.0.0.50' });
    const lab = seedNetwork({ name: 'lab', domain_suffix: 'test' });
    const labRoute = seedRoute(lab.id, { name: 'bench', destination_cidr: '10.9.0.0/24' });
    seedRecord(labRoute.id, { name: 'scope', ip_address: '10.9.0.7' });
    const { user } = renderApp('/dns');
    await screen.findByText('nas.corp.internal');

    await pick(user, document.body, 'Network', 'lab');

    expect(await screen.findByText('scope.lab.test')).toBeInTheDocument();
    expect(screen.queryByText('nas.corp.internal')).not.toBeInTheDocument();
  });

  it('creates a record', async () => {
    const { net, dc } = seedCorp();
    const { user } = renderApp('/dns');

    const dialog = await openNewRecord(user);
    await pick(user, dialog, 'Route', 'datacenter');
    await user.type(within(dialog).getByLabelText(/^Name/), 'nas');
    expect(within(dialog).getByText('nas.corp.internal')).toBeInTheDocument();
    await user.type(within(dialog).getByLabelText('IPv4 address'), '10.0.0.50');
    await user.type(within(dialog).getByLabelText('IPv6 address'), 'fd00:10::50');

    await user.click(within(dialog).getByRole('button', { name: 'Create record' }));

    expect(await screen.findByText('DNS record “nas.corp.internal” created')).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'New DNS record' })).not.toBeInTheDocument());
    expect(creations()).toEqual([
      {
        method: 'POST',
        path: `/networks/${net.id}/routes/${dc.id}/dns`,
        body: { name: 'nas', ip_address: '10.0.0.50', ip_address_v6: 'fd00:10::50' },
      },
    ]);
    const table = await screen.findByRole('table');
    expect(within(table).getByText('nas.corp.internal')).toBeInTheDocument();
  });

  it('creates a wildcard record with a single address', async () => {
    const { net, office } = seedCorp();
    seedRecord(office.id, { name: 'printer', ip_address: '192.168.1.20' });
    const { user } = renderApp('/dns');

    const dialog = await openNewRecord(user);
    await pick(user, dialog, 'Route', 'office');
    await user.type(within(dialog).getByLabelText(/^Name/), '*.apps');
    expect(within(dialog).getByText('*.apps.corp.internal')).toBeInTheDocument();
    await user.type(within(dialog).getByLabelText('IPv4 address'), '192.168.1.80');
    await user.click(within(dialog).getByRole('button', { name: 'Create record' }));

    await screen.findByText('DNS record “*.apps.corp.internal” created');
    expect(creations()[0].path).toBe(`/networks/${net.id}/routes/${office.id}/dns`);
    expect(creations()[0].body).toEqual({ name: '*.apps', ip_address: '192.168.1.80' });
  });

  it('checks the form before sending anything', async () => {
    seedCorp();
    const { user } = renderApp('/dns');
    const dialog = await openNewRecord(user);

    await user.click(within(dialog).getByRole('button', { name: 'Create record' }));

    expect(within(dialog).getByText('Choose the route the addresses are behind.')).toBeInTheDocument();
    expect(within(dialog).getByText('Give the record a name.')).toBeInTheDocument();
    expect(within(dialog).getByText('Enter an IPv4 or an IPv6 address, or both.')).toBeInTheDocument();
    expect(within(dialog).getByLabelText(/^Name/)).toHaveAttribute('aria-invalid', 'true');

    await pick(user, dialog, 'Route', 'office');
    await user.type(within(dialog).getByLabelText(/^Name/), 'my_nas');
    await user.type(within(dialog).getByLabelText('IPv4 address'), '10.0.0.300');
    await user.type(within(dialog).getByLabelText('IPv6 address'), 'fd00::50');
    await user.click(within(dialog).getByRole('button', { name: 'Create record' }));

    expect(
      within(dialog).getByText('Use letters, digits and hyphens (not at the start or end), or * for a wildcard.'),
    ).toBeInTheDocument();
    expect(within(dialog).getByText('Enter an IPv4 address, e.g. 10.0.0.50.')).toBeInTheDocument();
    // The office route has no IPv6 destination.
    expect(within(dialog).getByText('Route “office” has no IPv6 destination.')).toBeInTheDocument();

    await user.clear(within(dialog).getByLabelText('IPv6 address'));
    await user.type(within(dialog).getByLabelText('IPv6 address'), 'fd00::zz');
    await user.click(within(dialog).getByRole('button', { name: 'Create record' }));
    expect(within(dialog).getByText('Enter an IPv6 address, e.g. fd00::50.')).toBeInTheDocument();
    expect(creations()).toHaveLength(0);
  });

  it('shows the server error in the dialog', async () => {
    seedCorp();
    server.use(
      http.post('*/api/v1/networks/:id/routes/:routeId/dns', () =>
        HttpResponse.json({ error: 'ip_address validation failed: IP 10.9.0.1 is not within CIDR 10.0.0.0/16' }, { status: 400 }),
      ),
    );
    const { user } = renderApp('/dns');
    const dialog = await openNewRecord(user);
    await pick(user, dialog, 'Route', 'datacenter');
    await user.type(within(dialog).getByLabelText(/^Name/), 'nas');
    await user.type(within(dialog).getByLabelText('IPv4 address'), '10.9.0.1');

    await user.click(within(dialog).getByRole('button', { name: 'Create record' }));

    expect(await within(dialog).findByRole('alert')).toHaveTextContent('IP 10.9.0.1 is not within CIDR 10.0.0.0/16');
    expect(screen.getByRole('dialog', { name: 'New DNS record' })).toBeInTheDocument();
  });

  it('closes the form without sending anything on cancel', async () => {
    seedCorp();
    const { user } = renderApp('/dns');
    const dialog = await openNewRecord(user);
    await pick(user, dialog, 'Route', 'datacenter');
    await user.type(within(dialog).getByLabelText(/^Name/), 'nas');

    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));

    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'New DNS record' })).not.toBeInTheDocument());
    expect(creations()).toHaveLength(0);
  });

  it('edits a record, which stays on its route', async () => {
    const { net, dc } = seedCorp();
    const record = seedRecord(dc.id, { name: 'nas', ip_address: '10.0.0.50', ip_address_v6: 'fd00:10::50' });
    const { user } = renderApp('/dns');

    await user.click(await screen.findByRole('button', { name: 'Edit nas.corp.internal' }));
    const dialog = await findDialog('Edit DNS record');
    const route = within(dialog).getByRole('combobox', { name: 'Route' });
    expect(route).toBeDisabled();
    expect(route).toHaveValue('datacenter');
    await user.clear(within(dialog).getByLabelText(/^Name/));
    await user.type(within(dialog).getByLabelText(/^Name/), 'storage');
    expect(within(dialog).getByText('storage.corp.internal')).toBeInTheDocument();
    await user.clear(within(dialog).getByLabelText('IPv4 address'));
    await user.type(within(dialog).getByLabelText('IPv4 address'), '10.0.0.51');

    await user.click(within(dialog).getByRole('button', { name: 'Save changes' }));

    await screen.findByText('DNS record “storage.corp.internal” saved');
    expect(requestsTo('PUT', /\/dns\//)).toEqual([
      {
        method: 'PUT',
        path: `/networks/${net.id}/routes/${dc.id}/dns/${record.id}`,
        body: { name: 'storage', ip_address: '10.0.0.51', ip_address_v6: 'fd00:10::50' },
      },
    ]);
    expect(within(await screen.findByRole('table')).getByText('storage.corp.internal')).toBeInTheDocument();
  });

  it('removes an address from a record', async () => {
    const { dc } = seedCorp();
    const record = seedRecord(dc.id, { name: 'nas', ip_address: '10.0.0.50', ip_address_v6: 'fd00:10::50' });
    const { user } = renderApp('/dns');

    await user.click(await screen.findByRole('button', { name: 'Edit nas.corp.internal' }));
    const dialog = await findDialog('Edit DNS record');
    await user.clear(within(dialog).getByLabelText('IPv6 address'));
    await user.click(within(dialog).getByRole('button', { name: 'Save changes' }));

    await screen.findByText('DNS record “nas.corp.internal” saved');
    // An address sent empty is removed by the server.
    expect(requestsTo('PUT', /\/dns\//)[0].body).toEqual({ name: 'nas', ip_address: '10.0.0.50', ip_address_v6: '' });
    expect(db.dns.find((d) => d.id === record.id)).toMatchObject({ ip_address: '10.0.0.50', ip_address_v6: '' });
  });

  it('shows the server error of an edit in the dialog', async () => {
    const { dc } = seedCorp();
    seedRecord(dc.id, { name: 'nas', ip_address: '10.0.0.50' });
    server.use(
      http.put('*/api/v1/networks/:id/routes/:routeId/dns/:dnsId', () =>
        HttpResponse.json({ error: 'a record with this name already exists' }, { status: 409 }),
      ),
    );
    const { user } = renderApp('/dns');

    await user.click(await screen.findByRole('button', { name: 'Edit nas.corp.internal' }));
    const dialog = await findDialog('Edit DNS record');
    await user.click(within(dialog).getByRole('button', { name: 'Save changes' }));

    expect(await within(dialog).findByRole('alert')).toHaveTextContent('a record with this name already exists');
  });

  it('deletes a record after confirmation', async () => {
    const { net, dc } = seedCorp();
    const record = seedRecord(dc.id, { name: 'nas', ip_address: '10.0.0.50', ip_address_v6: 'fd00:10::50' });
    const { user } = renderApp('/dns');

    await user.click(await screen.findByRole('button', { name: 'Delete nas.corp.internal' }));
    let confirm = await findDialog('Delete DNS record “nas.corp.internal”?');
    expect(within(confirm).getByText('nas.corp.internal → 10.0.0.50, fd00:10::50')).toBeInTheDocument();
    await user.click(within(confirm).getByRole('button', { name: 'Cancel' }));
    expect(requestsTo('DELETE', /\/dns\//)).toHaveLength(0);

    await user.click(screen.getByRole('button', { name: 'Delete nas.corp.internal' }));
    confirm = await findDialog('Delete DNS record “nas.corp.internal”?');
    await user.click(within(confirm).getByRole('button', { name: 'Delete record' }));

    await screen.findByText('DNS record “nas.corp.internal” deleted');
    expect(requestsTo('DELETE', /\/dns\//)[0].path).toBe(`/networks/${net.id}/routes/${dc.id}/dns/${record.id}`);
    expect(await screen.findByText('No DNS record yet')).toBeInTheDocument();
  });

  it('reports a failed deletion', async () => {
    const { dc } = seedCorp();
    seedRecord(dc.id, { name: 'nas', ip_address: '10.0.0.50' });
    server.use(
      http.delete('*/api/v1/networks/:id/routes/:routeId/dns/:dnsId', () =>
        HttpResponse.json({ error: 'DNS mapping not found' }, { status: 404 }),
      ),
    );
    const { user } = renderApp('/dns');

    await user.click(await screen.findByRole('button', { name: 'Delete nas.corp.internal' }));
    await user.click(
      within(await findDialog('Delete DNS record “nas.corp.internal”?')).getByRole('button', { name: 'Delete record' }),
    );

    expect(await screen.findByText('DNS mapping not found')).toBeInTheDocument();
  });

  it('invites to create the first record', async () => {
    seedCorp();
    renderApp('/dns');
    expect(await screen.findByText('No DNS record yet')).toBeInTheDocument();
    expect(screen.getAllByRole('button', { name: 'New record' })[0]).toBeEnabled();
  });

  it('offers records of any type in a network without routes', async () => {
    seedNetwork({ name: 'corp' });
    const { user } = renderApp('/dns');
    expect(await screen.findByText('No DNS record yet')).toBeInTheDocument();

    const dialog = await openNewRecord(user);
    expect(within(dialog).getByRole('combobox', { name: 'Type' })).toHaveValue('A');
    await user.click(within(dialog).getByRole('combobox', { name: 'Type' }));
    expect(await screen.findByRole('option', { name: /^Address behind a route/ })).toHaveAttribute('aria-disabled', 'true');
    expect(screen.getByRole('option', { name: /Create a route first/ })).toBeInTheDocument();
  });

  it('explains that a network is needed first', async () => {
    renderApp('/dns');
    expect(await screen.findByText('No network yet')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'New record' })).toBeDisabled();
  });

  it('is reserved to administrators', async () => {
    db.me = { ...db.me, role: 'user' };
    renderApp('/dns');
    expect(await screen.findByText('Only administrators can manage DNS records.')).toBeInTheDocument();
  });

  describe('of any type, in any zone', () => {
    const recordCreations = () => requestsTo('POST', /\/dns\/records$/);

    it('lists them with the addresses behind routes, zone by zone', async () => {
      const { net, dc } = seedCorp();
      seedRecord(dc.id, { name: 'nas', ip_address: '10.0.0.50' });
      seedDNSRecord(net.id, { zone: 'example.com', name: 'git', type: 'A', value: '10.0.0.5', ttl: 300 });
      seedDNSRecord(net.id, { zone: '', name: '@', type: 'MX', value: '10 mail.example.com.' });
      seedDNSRecord(net.id, { zone: 'example.com', name: '_dmarc', type: 'TXT', value: '"v=DMARC1; p=none"' });
      renderApp('/dns');

      const table = await screen.findByRole('table');
      const names = within(table)
        .getAllByRole('row')
        .slice(1)
        .map((row) => within(row).getAllByRole('cell')[0].firstChild?.textContent);
      // The network's zone (corp.internal) sorts before example.com.
      expect(names).toEqual(['corp.internal', 'nas.corp.internal', '_dmarc.example.com', 'git.example.com']);
      const git = within(table).getByText('git.example.com').closest('tr')!;
      expect(within(git).getByText('A')).toBeInTheDocument();
      expect(within(git).getByText('10.0.0.5')).toBeInTheDocument();
      expect(within(git).getByText('TTL 300 s')).toBeInTheDocument();
      expect(within(table).getByText('"v=DMARC1; p=none"')).toBeInTheDocument();
    });

    it('overrides a name of a public zone', async () => {
      const { net } = seedCorp();
      const { user } = renderApp('/dns');

      const dialog = await openNewRecord(user);
      await pick(user, dialog, 'Type', /^A ?IPv4/);
      expect(within(dialog).queryByRole('combobox', { name: 'Route' })).not.toBeInTheDocument();
      await user.type(within(dialog).getByLabelText(/^Name/), 'git');
      await user.type(within(dialog).getByLabelText('Zone'), 'Example.com.');
      expect(within(dialog).getByText('git.example.com')).toBeInTheDocument();
      await user.type(within(dialog).getByLabelText(/^Value/), '10.0.0.5');
      await user.type(within(dialog).getByLabelText('TTL'), '300');
      await user.click(within(dialog).getByRole('button', { name: 'Create record' }));

      expect(await screen.findByText('DNS record “git.example.com” created')).toBeInTheDocument();
      expect(recordCreations()).toEqual([
        {
          method: 'POST',
          path: `/networks/${net.id}/dns/records`,
          body: { name: 'git', type: 'A', value: '10.0.0.5', zone: 'example.com', ttl: 300 },
        },
      ]);
      expect(within(await screen.findByRole('table')).getByText('git.example.com')).toBeInTheDocument();
    });

    it('creates a record on the network\'s own zone', async () => {
      const { net } = seedCorp();
      const { user } = renderApp('/dns');

      const dialog = await openNewRecord(user);
      await pick(user, dialog, 'Type', 'TXT');
      expect(within(dialog).getByLabelText('Zone')).toHaveAttribute('placeholder', 'corp.internal');
      await user.type(within(dialog).getByLabelText(/^Name/), '@');
      expect(within(dialog).getByText('corp.internal')).toBeInTheDocument();
      await user.type(within(dialog).getByLabelText(/^Value/), 'v=spf1 -all');
      await user.click(within(dialog).getByRole('button', { name: 'Create record' }));

      await screen.findByText('DNS record “corp.internal” created');
      // Neither the zone nor the TTL is sent: the server uses its defaults.
      expect(recordCreations()[0]).toEqual({
        method: 'POST',
        path: `/networks/${net.id}/dns/records`,
        body: { name: '@', type: 'TXT', value: 'v=spf1 -all' },
      });
    });

    it('creates a record of a type the list does not offer', async () => {
      seedCorp();
      const { user } = renderApp('/dns');

      const dialog = await openNewRecord(user);
      await pick(user, dialog, 'Type', 'Other type');
      await user.type(within(dialog).getByLabelText(/^Type name/), 'naptr');
      await user.type(within(dialog).getByLabelText(/^Name/), 'sip');
      await user.type(within(dialog).getByLabelText('Zone'), 'example.com');
      await user.type(within(dialog).getByLabelText(/^Value/), '100 10 "u" "E2U+sip" "!^.*$!sip:info@example.com!" .');
      await user.click(within(dialog).getByRole('button', { name: 'Create record' }));

      await screen.findByText('DNS record “sip.example.com” created');
      expect(recordCreations()[0].body).toMatchObject({ type: 'NAPTR', name: 'sip', zone: 'example.com' });
    });

    it('checks the form before sending anything', async () => {
      seedCorp();
      const { user } = renderApp('/dns');
      const dialog = await openNewRecord(user);
      await pick(user, dialog, 'Type', 'AAAA');

      await user.click(within(dialog).getByRole('button', { name: 'Create record' }));
      expect(within(dialog).getByText('Give the record a name, or @ for the zone itself.')).toBeInTheDocument();
      expect(within(dialog).getByText('Enter the value of the record.')).toBeInTheDocument();

      await user.type(within(dialog).getByLabelText(/^Name/), 'git.example.com.');
      await user.type(within(dialog).getByLabelText('Zone'), 'exa mple.com');
      await user.type(within(dialog).getByLabelText(/^Value/), '10.0.0.5');
      await user.type(within(dialog).getByLabelText('TTL'), '999999');
      await user.click(within(dialog).getByRole('button', { name: 'Create record' }));

      expect(
        within(dialog).getByText('Use labels of letters, digits, hyphens and underscores, relative to the zone, or * for a wildcard.'),
      ).toBeInTheDocument();
      expect(
        within(dialog).getByText('Use labels of letters, digits, hyphens and underscores separated by dots, e.g. example.com.'),
      ).toBeInTheDocument();
      expect(within(dialog).getByText('Enter an IPv6 address, e.g. fd00::50.')).toBeInTheDocument();
      expect(within(dialog).getByText('Enter a number of seconds, from 1 to 604800 (a week).')).toBeInTheDocument();
      expect(recordCreations()).toHaveLength(0);
    });

    it('explains how to write the names of the value, in the record\'s zone', async () => {
      seedCorp();
      const { user } = renderApp('/dns');
      const dialog = await openNewRecord(user);
      await pick(user, dialog, 'Type', /^CNAME/);
      expect(within(dialog).getByText(/written in full \(git\.corp\.internal rather than git\); @ stands for corp\.internal\./)).toBeInTheDocument();

      await user.type(within(dialog).getByLabelText('Zone'), 'Example.com.');
      expect(within(dialog).getByText(/written in full \(git\.example\.com rather than git\); @ stands for example\.com\./)).toBeInTheDocument();
    });

    it('shows the server error in the dialog', async () => {
      seedCorp();
      server.use(
        http.post('*/api/v1/networks/:id/dns/records', () =>
          HttpResponse.json({ error: 'validation failed: value: not valid for a MX record: bad MX Mx' }, { status: 400 }),
        ),
      );
      const { user } = renderApp('/dns');
      const dialog = await openNewRecord(user);
      await pick(user, dialog, 'Type', 'MX');
      await user.type(within(dialog).getByLabelText(/^Name/), '@');
      await user.type(within(dialog).getByLabelText(/^Value/), 'mail.example.com');

      await user.click(within(dialog).getByRole('button', { name: 'Create record' }));

      expect(await within(dialog).findByRole('alert')).toHaveTextContent('not valid for a MX record');
    });

    it('edits a record, which cannot become an address behind a route', async () => {
      const { net } = seedCorp();
      const record = seedDNSRecord(net.id, { zone: 'example.com', name: 'git', type: 'A', value: '10.0.0.5', ttl: 300 });
      const { user } = renderApp('/dns');

      await user.click(await screen.findByRole('button', { name: 'Edit git.example.com A 10.0.0.5' }));
      const dialog = await findDialog('Edit DNS record');
      expect(within(dialog).getByRole('combobox', { name: 'Type' })).toHaveValue('A');
      expect(within(dialog).getByLabelText('Zone')).toHaveValue('example.com');
      expect(within(dialog).getByLabelText('TTL')).toHaveValue('300');
      await user.click(within(dialog).getByRole('combobox', { name: 'Type' }));
      expect(await screen.findByRole('option', { name: /^CNAME/ })).toBeInTheDocument();
      expect(screen.queryByRole('option', { name: /^Address behind a route/ })).not.toBeInTheDocument();
      await user.keyboard('{Escape}');

      await user.clear(within(dialog).getByLabelText(/^Value/));
      await user.type(within(dialog).getByLabelText(/^Value/), '10.0.0.6');
      await user.click(within(dialog).getByRole('button', { name: 'Save changes' }));

      await screen.findByText('DNS record “git.example.com” saved');
      expect(requestsTo('PUT', /\/dns\/records\//)).toEqual([
        {
          method: 'PUT',
          path: `/networks/${net.id}/dns/records/${record.id}`,
          body: { name: 'git', type: 'A', value: '10.0.0.6', zone: 'example.com', ttl: 300 },
        },
      ]);
    });

    it('edits a record of a type the list does not offer', async () => {
      const { net } = seedCorp();
      seedDNSRecord(net.id, { zone: 'example.com', name: 'x', type: 'TYPE65534', value: '\\# 2 abcd' });
      const { user } = renderApp('/dns');

      await user.click(await screen.findByRole('button', { name: /^Edit x\.example\.com TYPE65534/ }));
      const dialog = await findDialog('Edit DNS record');
      expect(within(dialog).getByRole('combobox', { name: 'Type' })).toHaveValue('Other type…');
      expect(within(dialog).getByLabelText(/^Type name/)).toHaveValue('TYPE65534');
    });

    it('deletes a record after confirmation', async () => {
      const { net } = seedCorp();
      const record = seedDNSRecord(net.id, { zone: 'example.com', name: 'git', type: 'A', value: '10.0.0.5' });
      const { user } = renderApp('/dns');

      await user.click(await screen.findByRole('button', { name: 'Delete git.example.com A 10.0.0.5' }));
      const confirm = await findDialog('Delete DNS record “git.example.com”?');
      expect(within(confirm).getByText('git.example.com A 10.0.0.5')).toBeInTheDocument();
      expect(within(confirm).getByText('Peers will get this name from the public DNS again.')).toBeInTheDocument();
      await user.click(within(confirm).getByRole('button', { name: 'Delete record' }));

      await screen.findByText('DNS record “git.example.com” deleted');
      expect(requestsTo('DELETE', /\/dns\/records\//)[0].path).toBe(`/networks/${net.id}/dns/records/${record.id}`);
      expect(await screen.findByText('No DNS record yet')).toBeInTheDocument();
    });
  });
});
