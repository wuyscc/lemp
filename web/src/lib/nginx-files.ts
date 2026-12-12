// Pure helpers for the Nginx editor page; no DOM access.

export type NamedFile = { name: string };

/** Splits files into top-level site configs and snippets/*, each sorted by name. */
export function groupNginxFiles<T extends NamedFile>(files: T[]): { sites: T[]; snippets: T[] } {
	const byName = (a: T, b: T) => a.name.localeCompare(b.name);
	return {
		sites: files.filter((f) => !f.name.startsWith('snippets/')).sort(byName),
		snippets: files.filter((f) => f.name.startsWith('snippets/')).sort(byName)
	};
}

/** The name without its snippets/ prefix, for display inside a group. */
export function shortNginxName(name: string): string {
	return name.startsWith('snippets/') ? name.slice('snippets/'.length) : name;
}

/** True when the editor text differs from what was loaded (a new file starts from empty). */
export function isNginxDirty(current: { original: string } | null, text: string): boolean {
	return current !== null && text !== current.original;
}

type KeyLike = { key: string; metaKey: boolean; ctrlKey: boolean; altKey: boolean; shiftKey: boolean };

/** Cmd+S on macOS, Ctrl+S elsewhere (either modifier is accepted). */
export function isSaveShortcut(e: KeyLike): boolean {
	return e.key.toLowerCase() === 's' && (e.metaKey || e.ctrlKey) && !e.altKey && !e.shiftKey;
}
