// Pure label logic for keyboard shortcuts. No DOM access at import time so it
// stays SSR-safe and unit-testable.

export type ShortcutLabel = { parts: string[]; text: string };

const MAC_PLATFORM = /mac|iphone|ipad|ipod/i;

const MAC_KEYS: Record<string, string> = {
	mod: '⌘',
	cmd: '⌘',
	meta: '⌘',
	ctrl: '⌃',
	control: '⌃',
	alt: '⌥',
	option: '⌥',
	shift: '⇧'
};

const OTHER_KEYS: Record<string, string> = {
	mod: 'Ctrl',
	cmd: 'Win',
	meta: 'Win',
	ctrl: 'Ctrl',
	control: 'Ctrl',
	alt: 'Alt',
	option: 'Alt',
	shift: 'Shift'
};

const NAMED_KEYS: Record<string, string> = {
	enter: '↵',
	return: '↵',
	esc: 'Esc',
	escape: 'Esc',
	tab: 'Tab',
	space: 'Space',
	up: '↑',
	down: '↓',
	left: '←',
	right: '→',
	backspace: '⌫',
	delete: 'Del'
};

/** True when the platform string (navigator.platform / userAgentData) is Apple. */
export function isMacPlatform(platform: string | null | undefined): boolean {
	return !!platform && MAC_PLATFORM.test(platform);
}

/** Reads the platform lazily; returns false on the server. */
export function detectMac(): boolean {
	if (typeof navigator === 'undefined') return false;
	const nav = navigator as Navigator & { userAgentData?: { platform?: string } };
	return isMacPlatform(nav.userAgentData?.platform || nav.platform);
}

/**
 * Formats "mod+k" into display parts. Single-character keys are upper-cased;
 * other unknown keys (F5, ...) pass through. A literal '+' key cannot be
 * expressed because '+' is the separator.
 */
export function formatShortcut(keys: string, mac: boolean): ShortcutLabel {
	const table = mac ? MAC_KEYS : OTHER_KEYS;
	const parts = keys
		.split('+')
		.map((key) => key.trim())
		.filter(Boolean)
		.map((key) => {
			const lower = key.toLowerCase();
			return table[lower] ?? NAMED_KEYS[lower] ?? (key.length === 1 ? key.toUpperCase() : key);
		});
	return { parts, text: mac ? parts.join('') : parts.join(' ') };
}
