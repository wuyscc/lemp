import { getClamAVJob, type ClamAVJobStatus } from '#lib/api/host-security.js';
import { getToolJob, PACKAGE_UPGRADE, toolLabel, type Tool, type ToolJob } from '#lib/api/tools.js';

const destinations = {
	clamav: { href: '/security?tab=clamav', label: 'ClamAV' },
	php: { href: '/php', label: 'PHP' },
	updates: { href: '/updates', label: 'Updates' },
	sites: { href: '/sites', label: 'Sites' },
	tools: { href: '/tools', label: 'Tools' }
} as const;

type Destination = keyof typeof destinations;
export type JobConsoleReference = { id: string; adapter: 'clamav' | 'tools'; fallback: Destination };

export function jobConsoleReference(id: string, source: string | null): JobConsoleReference {
	switch (source) {
		case 'clamav':
			return { id, adapter: 'clamav', fallback: 'clamav' };
		case 'php':
		case 'updates':
		case 'sites':
			return { id, adapter: 'tools', fallback: source };
		default:
			return { id, adapter: 'tools', fallback: 'tools' };
	}
}

export function fetchConsoleJob(reference: JobConsoleReference, offset: number): Promise<ClamAVJobStatus> {
	return reference.adapter === 'clamav'
		? getClamAVJob(reference.id, offset)
		: getToolJob(reference.id, offset);
}

function createsSite(tool: string | undefined) {
	return tool === 'wp_install' || tool === 'laravel_new';
}

export function followsConsoleSite(reference: JobConsoleReference, tool: string | undefined, outputExpired: boolean) {
	// Durable application setup can outlive an in-memory tools job.
	return reference.adapter === 'tools' && (createsSite(tool) || (tool === undefined && outputExpired));
}

export function describeConsoleJob(reference: JobConsoleReference, job: ToolJob | null, tools: Tool[], hasSite: boolean) {
	const tool = job?.tool;
	let destination: Destination = reference.fallback;
	if (reference.adapter === 'clamav') destination = 'clamav';
	else if (tool === PACKAGE_UPGRADE) destination = 'updates';
	else if (tool?.startsWith('php.')) destination = 'php';
	else if (createsSite(tool) || hasSite) destination = 'sites';
	else if (tool !== undefined) destination = 'tools';

	return {
		back: destinations[destination],
		title: tool ? toolLabel(tools, tool) : reference.adapter === 'clamav' ? 'ClamAV job' : 'Job output',
		upgrade: tool === PACKAGE_UPGRADE,
		scan: tool === 'security.clamav.scan'
	};
}
