import { waitFor } from '@testing-library/react';
import type { QueryClient } from '@tanstack/react-query';
import type { SetupServer } from 'msw/node';

// A test can end while the app is still talking to the fake API: the peer list
// fetches each peer's session one by one, and signing in fetches the user once
// the session is created, whether or not the page is still mounted. Left
// running, those requests hit the next test's data, or the network once the
// file's fake API is closed, and the errors they log after the file's last
// test fail the whole run. Each test therefore waits for them to finish.

/** The query caches of the apps the current test rendered. */
const queryClients = new Set<QueryClient>();
let requestsInFlight = 0;
let lastRequestActivity = 0;

/** A request chain counts as finished once it stays quiet for this long. */
const QUIET_MS = 30;

export function trackQueryClient(client: QueryClient) {
  queryClients.add(client);
}

export function trackRequests(server: SetupServer) {
  server.events.on('request:start', () => {
    requestsInFlight++;
    lastRequestActivity = Date.now();
  });
  server.events.on('request:end', () => {
    requestsInFlight--;
    lastRequestActivity = Date.now();
  });
}

/** Waits for the requests the current test left in flight. */
export async function settleRequests() {
  await waitFor(
    () => {
      for (const client of queryClients) {
        if (client.isFetching() > 0 || client.isMutating() > 0) throw new Error('queries still running');
      }
      if (requestsInFlight > 0 || Date.now() - lastRequestActivity < QUIET_MS) throw new Error('requests still in flight');
    },
    { timeout: 5000, interval: 10 },
  );
  queryClients.clear();
}
