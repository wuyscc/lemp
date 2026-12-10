import { afterNavigate, replaceState } from '$app/navigation';
import { page } from '$app/state';
import { onMount, tick, untrack } from 'svelte';

export function localTabs<T extends string>(values: readonly T[], keys: Partial<Record<T, readonly string[]>> = {}) {
	const defaultTab = values[0];
	const read = (url: URL) => values.find((value) => value === url.searchParams.get('tab')) ?? defaultTab;
	const filters = (url: URL, tab: T) => {
		const params = new URLSearchParams();
		for (const key of keys[tab] ?? []) {
			const value = url.searchParams.get(key);
			if (value) params.set(key, value);
		}
		return params.toString();
	};
	const initial = untrack(() => new URL(page.url.href));
	const initialTab = read(initial);
	let tab = $state(initialTab);
	let queries = $state<Partial<Record<T, string>>>({});
	queries[initialTab] = filters(initial, initialTab);
	const allKeys = new Set(['tab', ...values.flatMap((value) => keys[value] ?? [])]);

	function consumeLink() {
		const url = new URL(page.url.href);
		if (url.pathname !== initial.pathname) return;
		const next = read(url);
		if (!url.searchParams.has('tab') && !filters(url, next)) return;
		queries[next] = filters(url, next);
		tab = next;
		for (const key of allKeys) url.searchParams.delete(key);
		replaceState(url, page.state);
	}

	afterNavigate(consumeLink);
	onMount(() => {
		// Site detail can mount after its route has already finished navigating.
		let mounted = true;
		void tick().then(() => { if (mounted) consumeLink(); });
		return () => { mounted = false; };
	});

	return {
		get tab() { return tab; },
		get params() { return new URLSearchParams(queries[tab]); },
		select(value: string) {
			const next = values.find((candidate) => candidate === value);
			if (next) tab = next;
		},
		update(changes: Record<string, string | null>) {
			const params = new URLSearchParams(queries[tab]);
			for (const [key, value] of Object.entries(changes)) {
				if (value) params.set(key, value);
				else params.delete(key);
			}
			if (!('page' in changes)) params.delete('page');
			queries[tab] = params.toString();
		}
	};
}
