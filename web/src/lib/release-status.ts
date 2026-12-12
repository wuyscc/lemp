import type { ReleaseStatus } from '#lib/api/system.js';

export type ReleaseTone = 'ok' | 'update' | 'error' | 'neutral';

export const updateCommand = 'sudo meow update';

/** The first line of the version popover: what the person needs to know now. */
export function releaseHeadline(release: ReleaseStatus | undefined, failed: boolean): { tone: ReleaseTone; text: string } {
	if (release?.status === 'update_available') {
		const latest = release.latest ? (release.latest.startsWith('v') ? release.latest : `v${release.latest}`) : '';
		return { tone: 'update', text: latest ? `${latest} available` : 'Update available' };
	}
	if (failed) return { tone: 'error', text: 'Could not check' };
	switch (release?.status) {
		case 'up_to_date': return { tone: 'ok', text: 'Up to date' };
		case 'ahead': return { tone: 'neutral', text: 'Running a newer version' };
		case 'development': return { tone: 'neutral', text: 'Development build' };
		default: return { tone: 'neutral', text: 'Not checked yet' };
	}
}

/** The server's clock now: its reported time plus what elapsed locally since the response, so client clock skew does not distort relative times. */
export function serverNow(serverTime: string | undefined, receivedAt: number, clientNow: number): number {
	const t = serverTime ? Date.parse(serverTime) : NaN;
	return Number.isNaN(t) ? clientNow : t + Math.max(0, clientNow - receivedAt);
}
