import { goto } from '$app/navigation';
import { page } from '$app/state';

/** Next query string for a list page: apply changes, and drop `page` unless the change sets it. */
export function listHref(current: URL | string, changes: Record<string, string | null>): URL {
	const u = new URL(current);
	for (const [k, v] of Object.entries(changes)) {
		if (v) u.searchParams.set(k, v);
		else u.searchParams.delete(k);
	}
	if (!('page' in changes)) u.searchParams.delete('page');
	return u;
}

/** Next `sort` value after clicking `field`. The default field's descending state falls back to the default (null). */
export function nextSort(sort: string, field: string, defaultField: string): string | null {
	if (sort === field) return `-${field}`;
	if (field === defaultField && sort === `-${field}`) return null;
	return field;
}

/** Search-param navigation and sort toggling for a list page whose default sort field is `defaultSort`. */
export function listQuery(defaultSort: string) {
	const sort = $derived(page.url.searchParams.get('sort') ?? defaultSort);
	function go(changes: Record<string, string | null>) {
		goto(listHref(page.url.href, changes));
	}
	return {
		get sort() {
			return sort;
		},
		go,
		toggleSort: (field: string) => go({ sort: nextSort(sort, field, defaultSort) })
	};
}
