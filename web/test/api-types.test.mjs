// Checks the web's hand-written API types against openapi.json: for each
// pair below, every property the spec gives the schema is a key of the
// TypeScript type, and every key of the type is a spec property. Only the
// top-level keys are compared (nested shapes are separate pairs where the
// web names them); `pnpm check` covers how the pages use the types.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';

const spec = JSON.parse(readFileSync(new URL('../../internal/panel/server/openapi.json', import.meta.url), 'utf8'));
const source = (file) => readFileSync(new URL(`../src/lib/api/${file}`, import.meta.url), 'utf8');

// [spec schema, web file, web type]
const PAIRS = [
	['Site', 'sites.ts', 'Site'],
	['ImportableSite', 'sites.ts', 'ImportableSite'],
	['Redirect', 'sites.ts', 'Redirect'],
	['SiteHTTPSSetup', 'sites.ts', 'SiteHTTPS'],
	['SiteDatabaseCredentials', 'sites.ts', 'SiteDatabase'],
	['Certificate', 'certs.ts', 'Cert'],
	['User', 'auth.ts', 'User'],
	['TOTPSetup', 'auth.ts', 'TotpSetup'],
	['TOTPStatus', 'security.ts', 'TotpStatus'],
	['PasskeyInfo', 'security.ts', 'Passkey'],
	['PasskeyChallengeResponse', 'security.ts', 'PasskeyChallenge'],
	['Session', 'security.ts', 'SessionInfo'],
	['APIToken', 'security.ts', 'ApiToken'],
	['AuditEntry', 'security.ts', 'AuditEntry'],
	['Jail', 'security.ts', 'Jail'],
	['FirewallBackend', 'security.ts', 'FirewallBackend'],
	['Firewall', 'security.ts', 'Firewall'],
	['IPBan', 'security.ts', 'IpBan'],
	['BackupRun', 'backups.ts', 'BackupRun'],
	['BackupJob', 'backups.ts', 'BackupJob'],
	['TargetConfig', 'backups.ts', 'TargetConfig'],
	['BackupTarget', 'backups.ts', 'BackupTarget'],
	['TargetTest', 'backups.ts', 'TargetTest'],
	['FileEntry', 'files.ts', 'FileEntry'],
	['FileListing', 'files.ts', 'FileListing'],
	['FileContent', 'files.ts', 'FileContent'],
	['CronEntry', 'cron.ts', 'CronEntry'],
	['Incident', 'monitoring.ts', 'Incident'],
	['MonitoringStatus', 'monitoring.ts', 'MonitoringStatus'],
	['MonitorSettings', 'monitoring.ts', 'MonitorSettings'],
	['Channel', 'monitoring.ts', 'Channel'],
	['ChannelTest', 'monitoring.ts', 'ChannelTest'],
	['Bounds', 'rules.ts', 'Bounds'],
	['IniLimit', 'rules.ts', 'IniLimit'],
	['SystemRules', 'rules.ts', 'SystemRules'],
	['Database', 'databases.ts', 'Database'],
	['DBUser', 'databases.ts', 'DBUser'],
	['DBServerInfo', 'databases.ts', 'DbServer'],
	['DBRemoteAccess', 'databases.ts', 'RemoteAccess'],
	['DBLive', 'databases.ts', 'DbLive'],
	['NginxFile', 'nginx.ts', 'NginxFile'],
	['NginxFileContent', 'nginx.ts', 'NginxFileContent'],
	['NginxSnippetInfo', 'nginx.ts', 'SnippetInfo'],
	['SiteSnippets', 'nginx.ts', 'SiteSnippets'],
	['NginxSnippetResult', 'nginx.ts', 'SnippetPreview'],
	['ToolArg', 'tools.ts', 'ToolArg'],
	['Tool', 'tools.ts', 'Tool'],
	['ToolJob', 'tools.ts', 'ToolJob'],
	['ToolHTTPSSetup', 'tools.ts', 'ToolHTTPS'],
	['PHPInfo', 'php.ts', 'PhpInfo'],
	['PHPPackage', 'php.ts', 'PhpPackage'],
	['PHPPackageCatalog', 'php.ts', 'PhpPackageCatalog'],
	['SystemEnv', 'system.ts', 'Env'],
	['Metrics', 'system.ts', 'Metrics'],
	['Service', 'system.ts', 'Service'],
	['LogFile', 'system.ts', 'LogFile'],
	['Timezone', 'system.ts', 'Timezone'],
	['ACMEEmail', 'system.ts', 'ACMEEmail'],
	['ReleaseStatus', 'system.ts', 'ReleaseStatus'],
	['PackageStatus', 'system.ts', 'PackageStatus'],
	['AdvisoryReport', 'system.ts', 'AdvisoryReport'],
	['AdvisorySummary', 'system.ts', 'AdvisorySummary'],
	['AdvisoryFinding', 'system.ts', 'AdvisoryFinding'],
	['AdvisoryEOLNotice', 'system.ts', 'AdvisoryEOLNotice'],
	['Meta', 'client.ts', 'Meta'],
	['FieldError', 'client.ts', 'FieldError']
];

const deref = (s) => {
	while (s?.$ref) s = s.$ref.replace(/^#\//, '').split('/').reduce((n, k) => n[k], spec);
	return s;
};

/** The property names of a spec schema, following $ref, allOf and a nullable oneOf. */
function specKeys(name) {
	const keys = new Set();
	const walk = (s) => {
		s = deref(s);
		const alts = (s.oneOf ?? s.anyOf)?.map(deref).filter((a) => a.type !== 'null');
		if (alts?.length === 1) return walk(alts[0]);
		for (const part of s.allOf ?? []) walk(part);
		for (const k of Object.keys(s.properties ?? {})) keys.add(k);
	};
	walk(spec.components.schemas[name]);
	return keys;
}

/** The top-level keys of `export type <name> = { ... };` in a web API file. */
function webKeys(file, name) {
	const text = source(file);
	const start = text.search(new RegExp(`export type ${name} = \\{`));
	assert.ok(start >= 0, `${file}: no "export type ${name} = {"`);
	let depth = 0;
	let key = '';
	let atKey = true;
	let comment = false;
	const keys = new Set();
	for (let i = text.indexOf('{', start); i < text.length; i++) {
		const c = text[i];
		if (comment) {
			if (c === '*' && text[i + 1] === '/') (comment = false), i++;
			continue;
		}
		if (c === '/' && text[i + 1] === '*') {
			comment = true;
			continue;
		}
		if (c === '/' && text[i + 1] === '/') {
			i = text.indexOf('\n', i) - 1; // the newline still ends the member
			continue;
		}
		if ('{[('.includes(c)) depth++;
		else if ('}])'.includes(c)) {
			if (--depth === 0) break;
		} else if (depth === 1) {
			if (c === ';' || c === ',' || c === '\n') (atKey = true), (key = '');
			else if (atKey && (c === ':' || c === '?')) {
				if (key.trim()) keys.add(key.trim().replace(/^'|'$/g, ''));
				atKey = false;
			} else if (atKey) key += c;
		}
	}
	return keys;
}

for (const [schema, file, type] of PAIRS) {
	test(`${file} ${type} has the properties of the spec's ${schema}`, () => {
		assert.ok(spec.components.schemas[schema], `openapi.json has no schema ${schema}`);
		const want = specKeys(schema);
		const have = webKeys(file, type);
		const missing = [...want].filter((k) => !have.has(k));
		const extra = [...have].filter((k) => !want.has(k));
		assert.deepEqual({ missing, extra }, { missing: [], extra: [] });
	});
}
