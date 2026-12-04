import { z } from 'zod';

// Mirrors helper.IniLimits (internal/helper/validate.go). Values are integers; memory/size keys are in MB.
export const iniLimits = {
	memory_limit: { min: 32, max: 4096, unit: 'M' },
	upload_max_filesize: { min: 1, max: 2048, unit: 'M' },
	post_max_size: { min: 1, max: 2048, unit: 'M' },
	max_execution_time: { min: 1, max: 3600, unit: 's' },
	max_input_vars: { min: 100, max: 100000, unit: '' }
} as const;

export type IniKey = keyof typeof iniLimits;
export const iniKeys = Object.keys(iniLimits) as IniKey[];

// null / empty means "no override": the key is omitted from the request.
const iniField = (k: IniKey) =>
	z
		.number('must be a number')
		.int('must be a whole number')
		.min(iniLimits[k].min, `must be at least ${iniLimits[k].min}`)
		.max(iniLimits[k].max, `must be at most ${iniLimits[k].max}`)
		.nullable();

export const iniSchema = z.object({
	memory_limit: iniField('memory_limit'),
	upload_max_filesize: iniField('upload_max_filesize'),
	post_max_size: iniField('post_max_size'),
	max_execution_time: iniField('max_execution_time'),
	max_input_vars: iniField('max_input_vars')
});
export type IniForm = z.infer<typeof iniSchema>;

/** Form values (null = unset) to the API map (unset keys omitted). */
export function iniToApi(v: IniForm): Record<string, number> {
	const out: Record<string, number> = {};
	for (const k of iniKeys) if (v[k] != null) out[k] = v[k];
	return out;
}

/** API map to form values. */
export function iniFromApi(m: Record<string, number> | null | undefined): IniForm {
	const out = {} as IniForm;
	for (const k of iniKeys) out[k] = m?.[k] ?? null;
	return out;
}

// PUT /php/:version/ini body shape.
export const phpIniSchema = z.object({ ini: iniSchema });
