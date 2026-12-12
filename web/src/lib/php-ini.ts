import type { IniLimit } from '#lib/api/rules.js';

type IniValues = Record<string, number | null | undefined>;

/** Unit suffix shown inside an ini input: s for the execution limits, MB for sizes. */
export function iniUnit(key: string, limit?: IniLimit): string {
	if (limit?.unit === 'M') return 'MB';
	if (key.endsWith('_time')) return 's';
	return limit?.unit ?? '';
}

/** Short allowed-range text, e.g. "1-3600 s". */
export function iniRange(key: string, limit?: IniLimit): string {
	if (!limit) return '';
	const unit = iniUnit(key, limit);
	return `${limit.min}–${limit.max}${unit ? ' ' + unit : ''}`;
}

/** Placeholder text: the effective value with any trailing unit letter or unit word dropped. */
export function iniPlaceholder(current: string | undefined): string {
	if (current == null || current === '') return 'default';
	return current.replace(/\s*(M|MB|s)$/i, '');
}

/** True when any key differs between the form and the saved baseline (blank equals unset). */
export function iniDirty(form: IniValues, saved: IniValues): boolean {
	const keys = new Set([...Object.keys(form), ...Object.keys(saved)]);
	for (const k of keys) if ((form[k] ?? null) !== (saved[k] ?? null)) return true;
	return false;
}

/** Tab label with the count appended once it is known. */
export function countLabel(label: string, count: number | undefined): string {
	return count === undefined ? label : `${label} (${count})`;
}
