import { invalidate } from '$app/navigation';
import { pageRequest, type PageRequest } from './page-request.js';

export type TabRequest<T extends object> = {
	identity: string;
	request: PageRequest<T>;
	retry: () => Promise<void>;
};

export function tabRequest<Tab extends string, Revision, T extends object>(
	tabs: { readonly tab: Tab; readonly params: URLSearchParams },
	dependency: `app:${string}`,
	revision: () => Revision,
	load: (tab: Tab, params: URLSearchParams, revision: Revision) => Promise<T>
) {
	const retry = () => invalidate(dependency);
	const source = $derived.by((): TabRequest<T> => {
		const identity = tabs.tab;
		return { identity, request: pageRequest(load(identity, tabs.params, revision())), retry };
	});

	return {
		get source() { return source; },
		retry
	};
}
