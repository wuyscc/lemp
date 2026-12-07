import { getPhpInfo, getSite } from '#lib/api/sites.js';

export async function load({ fetch, params }) {
	const [site, php] = await Promise.all([
		getSite(params.id, fetch),
		getPhpInfo(fetch)
	]);
	return { site, php };
}
