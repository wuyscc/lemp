import { getPackageStatus, getSystemPackageStatus, type PackageScope } from '#lib/api/system.js';

export async function loadUpdatesTab(tab: PackageScope, fetch = globalThis.fetch) {
	return { tab, status: await (tab === 'lemp' ? getPackageStatus(fetch) : getSystemPackageStatus(fetch)) };
}
