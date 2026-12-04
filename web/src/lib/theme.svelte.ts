export const schemes = ['copper', 'indigo', 'emerald', 'amber', 'rose', 'slate'] as const;
export type Scheme = (typeof schemes)[number];

const KEY = 'lemp-scheme';

function initial(): Scheme {
	const s = typeof localStorage === 'undefined' ? null : localStorage.getItem(KEY);
	return (schemes as readonly string[]).includes(s ?? '') ? (s as Scheme) : 'copper';
}

export const theme = $state({ scheme: initial() });

export function setScheme(s: Scheme) {
	theme.scheme = s;
	document.documentElement.dataset.scheme = s;
	localStorage.setItem(KEY, s);
}
