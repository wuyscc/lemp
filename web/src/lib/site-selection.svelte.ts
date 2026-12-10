import { untrack } from 'svelte';
import { ApiError } from '#lib/api/client.js';
import { getSite, listSites, type Site } from '#lib/api/sites.js';
import { requestError } from '#lib/errors.js';

export type SiteSelectionPage = {
	items: Site[];
	page: number;
	totalPages: number;
	activeOnly: boolean;
};

async function sitePage(fetcher: typeof fetch, activeOnly: boolean, page: number, query = ''): Promise<SiteSelectionPage> {
	const params = new URLSearchParams({ per_page: '100', sort: 'domain' });
	if (page !== 1) params.set('page', String(page));
	if (query) params.set('q', query);
	if (activeOnly) params.set('filter[status]', 'active');
	const result = await listSites(params.toString(), fetcher);
	return { items: result.data, page, totalPages: result.meta.total_pages, activeOnly };
}

export const loadSiteOptions = (fetcher: typeof fetch, activeOnly = false) => sitePage(fetcher, activeOnly, 1);

async function findSite(initial: SiteSelectionPage, id: number, fetcher: typeof fetch): Promise<Site | null> {
	const match = initial.items.find((site) => site.id === id);
	if (match) return match;
	if (!Number.isSafeInteger(id) || id < 1) return null;
	try {
		const site = await getSite(id, fetcher);
		return initial.activeOnly && site.status !== 'active' ? null : site;
	} catch (error) {
		if (error instanceof ApiError && error.status === 404) return null;
		throw error;
	}
}

export async function loadSelectedSite(fetcher: typeof fetch, requested: string | null) {
	const sites = await loadSiteOptions(fetcher);
	const requestedID = Number(requested);
	const id = Number.isSafeInteger(requestedID) && requestedID > 0 ? requestedID : sites.items[0]?.id ?? 0;
	return { sites, site: await findSite(sites, id, fetcher) };
}

type PickerSource = {
	initial: SiteSelectionPage;
	value: string | number;
	byDomain: boolean;
	selectedLabel?: string;
};

export function siteSelection(read: () => PickerSource, fetcher: typeof fetch = fetch) {
	let query = $state('');
	let result = $state.raw<{ initial: SiteSelectionPage; query: string; page: SiteSelectionPage }>();
	let resolved = $state.raw<{ initial: SiteSelectionPage; site: Site }>();
	let picked = $state.raw<{ activeOnly: boolean; key: string; label: string }>();
	let pending = $state.raw<SiteSelectionPage>();
	let error = $state('');
	let timer: ReturnType<typeof setTimeout> | undefined;
	let listRequest = 0;
	let selectedRequest = 0;
	let seenInitial = untrack(() => read().initial);

	const firstPage = $derived.by(() => read().initial);
	const currentResult = $derived(result?.initial === firstPage ? result : undefined);
	const page = $derived(currentResult?.page ?? firstPage);
	const options = $derived.by(() => {
		const { byDomain } = read();
		const unique = new Map(page.items.map((site) => [byDomain ? site.domain : String(site.id), site.domain]));
		return [...unique].map(([key, label]) => ({ key, label }));
	});
	const current = $derived(String(read().value));
	const busy = $derived(pending === firstPage);
	const hasMore = $derived((currentResult?.query ?? '') === query && page.page < page.totalPages);

	async function fetchPage(next: number) {
		const request = ++listRequest;
		const initial = firstPage;
		const text = query;
		const isCurrent = () => listRequest === request && firstPage === initial;
		pending = initial;
		error = '';
		try {
			const received = await sitePage(fetcher, initial.activeOnly, next, text);
			if (!isCurrent()) return;
			if (next > 1) received.items = [...page.items, ...received.items];
			result = { initial, query: text, page: received };
		} catch (cause) {
			if (isCurrent()) error = requestError(cause);
		} finally {
			if (isCurrent()) pending = undefined;
		}
	}

	return {
		get query() { return query; },
		get options() { return options; },
		get current() { return current; },
		get busy() { return busy; },
		get error() { return error; },
		get hasMore() { return hasMore; },
		get noMatches() { return currentResult?.query === query && options.length === 0 && !busy && !error; },
		get selectedLabel() {
			const { selectedLabel, byDomain } = read();
			if (selectedLabel !== undefined) return selectedLabel;
			const known = firstPage.items.find((site) => (byDomain ? site.domain : String(site.id)) === current);
			if (known) return known.domain;
			if (resolved?.initial === firstPage && String(resolved.site.id) === current) return resolved.site.domain;
			if (picked?.key === current && picked.activeOnly === firstPage.activeOnly) return picked.label;
			return current;
		},
		pick(key: string) {
			const option = options.find((item) => item.key === key);
			if (option) picked = { ...option, activeOnly: firstPage.activeOnly };
		},
		search(text: string) {
			query = text;
			clearTimeout(timer);
			listRequest++;
			pending = firstPage;
			error = '';
			timer = setTimeout(() => void fetchPage(1), 200);
		},
		refreshInitial() {
			const initial = firstPage;
			if (initial === seenInitial) return;
			seenInitial = initial;

			clearTimeout(timer);
			listRequest++;
			pending = undefined;
			result = undefined;
			error = '';
			return untrack(() => query ? fetchPage(1) : undefined);
		},
		async more() {
			if (!busy && hasMore) await fetchPage(page.page + 1);
		},
		async resolveSelected() {
			const { initial, byDomain, value, selectedLabel } = read();
			const request = ++selectedRequest;
			const id = Number(value);
			if (byDomain || selectedLabel !== undefined || !Number.isSafeInteger(id) || id < 1) return;
			try {
				const site = await findSite(initial, id, fetcher);
				if (request === selectedRequest && initial === firstPage) resolved = site ? { initial, site } : undefined;
			} catch {
				// Keep the selected key visible if the supplemental lookup fails.
			}
		},
		dispose() {
			clearTimeout(timer);
			listRequest++;
			selectedRequest++;
		}
	};
}
