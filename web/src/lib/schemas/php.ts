import { z } from 'zod';
import type { IniLimit } from '#lib/api/rules.js';

export type IniForm = Record<string, number | null>;

// null / empty means "no override": the key is omitted from the request.
const iniField = (l: IniLimit) =>
	z
		.number('must be a number')
		.int('must be a whole number')
		.min(l.min, `must be at least ${l.min}`)
		.max(l.max, `must be at most ${l.max}`)
		.nullable();

export function iniSchema(limits: Record<string, IniLimit>) {
	const shape: Record<string, ReturnType<typeof iniField>> = {};
	for (const [k, l] of Object.entries(limits)) shape[k] = iniField(l);
	return z.object(shape);
}

/** Form values (null = unset) to the API map (unset keys omitted). */
export function iniToApi(v: IniForm): Record<string, number> {
	const out: Record<string, number> = {};
	for (const [k, val] of Object.entries(v)) if (val != null) out[k] = val;
	return out;
}

/** API map to form values. */
export function iniFromApi(m: Record<string, number> | null | undefined, keys: string[]): IniForm {
	const out: IniForm = {};
	for (const k of keys) out[k] = m?.[k] ?? null;
	return out;
}
