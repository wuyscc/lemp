import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
});

after(async () => {
	await server?.close();
});

for (const route of ['files', 'cron']) {
	test(`${route} opens a selected site beyond the first page`, async () => {
		const { load } = await server.ssrLoadModule(`/src/routes/${route}/+page.ts`);
		const selection = { id: 103, domain: 'site-103.example.com' };
		const requests = [];
		const fetch = async (path) => {
			requests.push(path);
			if (path === '/api/v1/sites?per_page=100&sort=domain') {
				return Response.json({ data: [{ id: 1 }], meta: { total_pages: 2 } });
			}
			if (path === '/api/v1/sites/103') return Response.json({ data: selection });
			if (path === '/api/v1/sites/103/cron') return Response.json({ data: [] });
			throw Error(`unexpected request: ${path}`);
		};
		const page = await load({ fetch, url: new URL(`http://localhost/${route}?site=103`) }).request;
		assert.equal(page.ok, true);
		assert.deepEqual(page.value.site, selection);
		assert.equal(requests.includes('/api/v1/sites/103/cron'), route === 'cron');
	});
}

test('site options use server page count and preserve eligibility when fetching more', async () => {
	const { loadSiteOptions, siteSelection } = await server.ssrLoadModule('/src/lib/site-selection.svelte.ts');
	const requests = [];
	const first = { id: 1, domain: 'first.example.com', status: 'active' };
	const last = { id: 2, domain: 'last.example.com', status: 'active' };
	const fetch = async (path) => {
		const params = new URL(path, 'http://localhost').searchParams;
		requests.push(params);
		return Response.json({ data: [params.has('page') ? last : first], meta: { total_pages: 2 } });
	};
	const initial = await loadSiteOptions(fetch, true);
	const selection = siteSelection(() => ({ initial, byDomain: true, value: first.domain }), fetch);
	assert.equal(selection.hasMore, true);
	await selection.more();
	assert.deepEqual(selection.options.map((site) => site.label), [first.domain, last.domain]);
	assert.equal(selection.hasMore, false);
	assert.deepEqual(requests.map((p) => p.get('filter[status]')), ['active', 'active']);
	assert.equal(requests[1].get('page'), '2');
});

test('a late page cannot replace the results of a newer search', async () => {
	const { siteSelection } = await server.ssrLoadModule('/src/lib/site-selection.svelte.ts');
	const first = { id: 1, domain: 'first.example.com' };
	const olderPage = Promise.withResolvers();
	const latestSearch = Promise.withResolvers();
	const startedSearch = Promise.withResolvers();
	const fetch = async (path) => {
		const params = new URL(path, 'http://localhost').searchParams;
		if (params.get('page') === '2') return olderPage.promise;
		assert.equal(params.get('q'), 'selected');
		assert.equal(params.get('filter[status]'), 'active');
		startedSearch.resolve();
		return latestSearch.promise;
	};
	const initial = { items: [first], page: 1, totalPages: 2, activeOnly: true };
	const selection = siteSelection(() => ({ initial, byDomain: false, value: first.id }), fetch);
	const page = selection.more();
	selection.search('selected');
	await startedSearch.promise;
	const selected = { id: 3, domain: 'selected.example.com' };
	latestSearch.resolve(Response.json({ data: [selected], meta: { total_pages: 1 } }));
	await new Promise((resolve) => setImmediate(resolve));
	olderPage.resolve(Response.json({ data: [{ id: 2, domain: 'stale.example.com' }], meta: { total_pages: 2 } }));
	await page;
	assert.deepEqual(selection.options.map((site) => site.label), [selected.domain]);
	assert.equal(selection.selectedLabel, first.domain);
	selection.dispose();
});

test('refreshing initial options reruns an active search and ignores the previous snapshot’s reply', async () => {
	const { siteSelection } = await server.ssrLoadModule('/src/lib/site-selection.svelte.ts');
	const selected = { id: 1, domain: 'selected.example.com' };
	const firstReply = Promise.withResolvers();
	const firstRequest = Promise.withResolvers();
	const refreshedReply = Promise.withResolvers();
	let initial = { items: [selected], page: 1, totalPages: 1, activeOnly: true };
	let value = selected.id;
	let requests = 0;
	const fetch = async (path) => {
		const params = new URL(path, 'http://localhost').searchParams;
		assert.equal(params.get('q'), 'match');
		assert.equal(params.get('filter[status]'), 'active');
		requests++;
		if (requests === 1) {
			firstRequest.resolve();
			return firstReply.promise;
		}
		return refreshedReply.promise;
	};
	const selection = siteSelection(() => ({ initial, value, byDomain: false }), fetch);
	selection.search('match');
	await firstRequest.promise;

	const updated = { id: 2, domain: 'updated.example.com' };
	initial = { ...initial, items: [selected, updated] };
	const refreshed = selection.refreshInitial();
	assert.equal(selection.query, 'match');
	assert.equal(selection.current, String(selected.id));
	assert.deepEqual(selection.options.map((site) => site.label), [selected.domain, updated.domain]);

	const match = { id: 3, domain: 'match.example.com' };
	refreshedReply.resolve(Response.json({ data: [match], meta: { total_pages: 1 } }));
	await refreshed;
	firstReply.resolve(Response.json({ data: [{ id: 4, domain: 'stale.example.com' }], meta: { total_pages: 1 } }));
	await new Promise((resolve) => setImmediate(resolve));
	assert.deepEqual(selection.options.map((site) => site.label), [match.domain]);
	assert.equal(selection.selectedLabel, selected.domain);

	value = updated.id;
	await selection.refreshInitial();
	assert.equal(requests, 2);
	assert.equal(selection.current, String(updated.id));
	selection.dispose();
});
