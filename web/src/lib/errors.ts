import { setError } from 'sveltekit-superforms';
import { ApiError } from '#lib/api/client.js';

export type SuperForm = Parameters<typeof setError>[0];
export type FieldRename = Record<string, string> | ((field: string) => string);
export type FormErrorOptions = {
	rename?: FieldRename;
	/** Append unmapped field error details to the returned message (default true). */
	includeUnmappedFields?: boolean;
};

export const NETWORK_ERROR = 'Request failed. Check your connection and try again.';

/** Message for a failed request; non-API failures (network) get a generic text. */
export function requestError(e: unknown, includeFields = false): string {
	if (!(e instanceof ApiError)) return NETWORK_ERROR;
	const message = e.message || NETWORK_ERROR;
	if (!includeFields || e.fields.length === 0) return message;
	return `${message}: ${e.fields.map((f) => `${f.field} ${f.message}`).join('; ')}`;
}

function resolveField(field: string, rename?: FieldRename): string {
	if (!rename) return field;
	return typeof rename === 'function' ? rename(field) : (rename[field] ?? field);
}

/**
 * Puts API field errors onto the form. Returns the message to show in the
 * non-field alert block (empty when every field error mapped to a form input).
 */
export function applyApiError(form: SuperForm, e: unknown, rename?: FieldRename): string {
	if (!(e instanceof ApiError)) return NETWORK_ERROR;
	let unmapped = e.fields.length === 0;
	for (const f of e.fields) {
		const name = resolveField(f.field, rename);
		// A field this form has no input for would be swallowed; surface the API message instead.
		if (name.split(/[.[]/)[0] in form.data) setError(form, name as never, f.message);
		else unmapped = true;
	}
	return unmapped ? e.message : '';
}

/**
 * Like applyApiError, but also lists messages of field errors when any field
 * has no input in the form.
 */
export function formError(form: SuperForm, e: unknown, opts?: FormErrorOptions): string {
	const msg = applyApiError(form, e, opts?.rename);
	if (!msg || !(e instanceof ApiError) || e.fields.length === 0) return msg;
	if (opts?.includeUnmappedFields === false) return msg;
	return requestError(e, true);
}
