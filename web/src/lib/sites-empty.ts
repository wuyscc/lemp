// Pure choice of the empty-state variant for the sites list.

export type SitesEmpty =
	| { kind: 'none' }
	| { kind: 'page' }
	| { kind: 'filtered'; description: string }
	| { kind: 'empty' };

export function sitesEmpty(count: number, total: number, q: string | null, status: string | null): SitesEmpty {
	if (count > 0) return { kind: 'none' };
	if (total > 0) return { kind: 'page' };
	const search = q?.trim();
	if (!search && !status) return { kind: 'empty' };
	const parts: string[] = [];
	if (search) parts.push(`the search “${search}”`);
	if (status) parts.push(`status ${status}`);
	return { kind: 'filtered', description: `Nothing matches ${parts.join(' and ')}.` };
}
