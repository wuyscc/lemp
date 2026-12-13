import { goto } from '$app/navigation';
import { page } from '$app/state';
import { listHref, nextSort } from '#lib/list-query.js';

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
