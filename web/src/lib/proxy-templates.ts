export type ProxyTemplate = {
	id: string;
	label: string;
	description: string;
	entries: readonly string[];
};

export const MAX_TRUSTED_PROXIES = 128;

export const PROXY_TEMPLATES: readonly ProxyTemplate[] = [
	{
		id: 'cloudflare',
		label: 'Cloudflare',
		description: 'Official Cloudflare IPv4 and IPv6 edge ranges',
		entries: [
			'173.245.48.0/20',
			'103.21.244.0/22',
			'103.22.200.0/22',
			'103.31.4.0/22',
			'141.101.64.0/18',
			'108.162.192.0/18',
			'190.93.240.0/20',
			'188.114.96.0/20',
			'197.234.240.0/22',
			'198.41.128.0/17',
			'162.158.0.0/15',
			'104.16.0.0/13',
			'104.24.0.0/14',
			'172.64.0.0/13',
			'131.0.72.0/22',
			'2400:cb00::/32',
			'2606:4700::/32',
			'2803:f800::/32',
			'2405:b500::/32',
			'2405:8100::/32',
			'2a06:98c0::/29',
			'2c0f:f248::/32'
		]
	},
	{
		id: 'fastly',
		label: 'Fastly',
		description: 'Official Fastly IPv4 and IPv6 edge ranges',
		entries: [
			'23.235.32.0/20',
			'43.249.72.0/22',
			'90.98.0.0/17',
			'90.98.128.0/18',
			'103.244.50.0/24',
			'103.245.222.0/23',
			'103.245.224.0/24',
			'104.156.80.0/20',
			'140.248.64.0/18',
			'140.248.128.0/17',
			'146.75.0.0/17',
			'151.101.0.0/16',
			'157.52.64.0/18',
			'167.82.0.0/17',
			'167.82.128.0/20',
			'167.82.160.0/20',
			'167.82.224.0/20',
			'172.111.64.0/18',
			'185.31.16.0/22',
			'199.27.72.0/21',
			'199.232.0.0/16',
			'2a04:4e40::/32',
			'2a04:4e42::/31',
			'2a04:4e44::/32'
		]
	},
	{
		id: 'private-network',
		label: 'Private network (VPC / LAN)',
		description: 'RFC 1918 and IPv6 ULA ranges for an upstream reverse proxy on your private network',
		entries: ['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', 'fc00::/7']
	},
	{
		id: 'localhost',
		label: 'Localhost',
		description: 'Loopback IPv4 and IPv6 addresses for a local reverse proxy',
		entries: ['127.0.0.1/32', '::1/128']
	}
];

export function parseTrustedProxies(text: string): string[] {
	return text.trim().split(/[,\s]+/).filter(Boolean);
}

export function mergeTrustedProxies(currentText: string, additions: readonly string[]): string {
	const existing = parseTrustedProxies(currentText);
	const seen = new Set(existing);
	for (const entry of additions) {
		if (!seen.has(entry)) {
			seen.add(entry);
			existing.push(entry);
		}
	}
	return existing.join('\n');
}
