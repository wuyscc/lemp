import { api } from './client.js';

export type PhpInfo = {
	versions: { version: string; fpm_service: string; active?: boolean; default?: boolean; ini: Record<string, number>; current_ini?: Record<string, string> }[];
	available_versions?: string[];
	ini_limits: Record<string, { min: number; max: number; unit?: string }>;
	pool_limits: { pm: string[]; max_children: { min: number; max: number } };
};

export type LegacyPhpVersion = { version: string; eol?: string };

export const listLegacyPhpVersions = async (f: typeof fetch = fetch) =>
	(await api<{ versions: LegacyPhpVersion[] }>('GET', 'php/legacy', undefined, f)).versions;
export const getPhpInfo = (f: typeof fetch = fetch) => api<PhpInfo>('GET', 'php', undefined, f);
export const updatePhpIni = (version: string, body: { ini: Record<string, number> }, f: typeof fetch = fetch) =>
	api<PhpInfo['versions'][number]>('PUT', `php/${version}/ini`, body, f);
export const listPhpExtensions = async (ver: string, f: typeof fetch = fetch) =>
	(await api<{ extensions: string[] }>('GET', `php/${ver}/extensions`, undefined, f)).extensions;
export const addPhpExtensions = (ver: string, extensions: string[], f: typeof fetch = fetch) =>
	api<{ job: string }>('POST', `php/${ver}/extensions`, { extensions }, f);
export const removePhpExtension = (ver: string, ext: string, f: typeof fetch = fetch) =>
	api<{ job: string }>('DELETE', `php/${ver}/extensions/${encodeURIComponent(ext)}`, undefined, f);
export const installPhpVersion = (version: string, allowEol = false, f: typeof fetch = fetch) =>
	api<{ job: string }>('POST', 'php/install', allowEol ? { version, allow_eol: true } : { version }, f);
export const removePhpVersion = (version: string, force = false, f: typeof fetch = fetch) =>
	api<{ job: string }>('DELETE', `php/${version}${force ? '?force=true' : ''}`, undefined, f);
export const setDefaultPhpVersion = (version: string, f: typeof fetch = fetch) =>
	api<void>('POST', `php/${version}/default`, undefined, f);

export type PhpPackage = { name: string; version: string; modules?: string[]; removable?: boolean };
export type PhpPackageCatalog = { available: PhpPackage[]; installed: PhpPackage[]; stale: boolean; error?: string };
export const listPhpPackages = (ver: string) => api<PhpPackageCatalog>('GET', `php/${ver}/packages`);
export const installPhpPackage = (ver: string, name: string) =>
	api<{ job: string }>('POST', `php/${ver}/packages`, { package: name });
export const removePhpPackage = (ver: string, name: string) =>
	api<{ job: string }>('DELETE', `php/${ver}/packages/${encodeURIComponent(name)}`);
