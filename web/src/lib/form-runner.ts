import { formError, type FieldRename, type SuperForm } from '#lib/errors.js';

/**
 * When to refresh server data after a form submission:
 * - 'success': only when the submission succeeded (default).
 * - 'never': the caller refreshes or navigates itself, or nothing on screen depends on it.
 */
export type FormInvalidatePolicy = 'success' | 'never';

export type FormLike<T extends Record<string, unknown>> = SuperForm & {
	valid: boolean;
	data: T;
};

export type FormRunnerOptions<T extends Record<string, unknown>, R = void, F extends FormLike<T> = FormLike<T>> = {
	/** Called before submit and on failure to update the form's alert message. */
	setError: (message: string) => void;
	/** Optional pre-submit guard (e.g. write-only secret checks); return `false` to abort without submitting. */
	beforeSubmit?: (data: T, form: F) => boolean | void;
	/** Performs the API submission and returns its result. */
	submit: (data: T, form: F) => Promise<R>;
	/** Runs after `submit` succeeds and before `refresh`. */
	onSuccess?: (value: R, form: F) => void | Promise<unknown>;
	/** Called after error mapping when `submit` throws. */
	onError?: (e: unknown, message: string) => void;
	/** Field name mapping passed to `formError`. */
	rename?: FieldRename;
	/** Custom error mapper replacing the default `formError(form, e, { rename })`. */
	mapError?: (form: F, e: unknown) => string;
	invalidate?: FormInvalidatePolicy;
	/** Called per the invalidate policy; the Svelte wrapper defaults it to `invalidateAll`. */
	refresh: () => Promise<unknown>;
	/** Optional success toast message shown after `refresh`. */
	toast?: string | ((value: R, data: T) => string);
	/** Toast callback used when `toast` is set. */
	notify?: (message: string) => void;
};

export type FormResult<R> = { ok: true; value: R } | { ok: false; error: string };

/**
 * Pure submission, error-mapping, and refresh core for SPA forms.
 * Clears the alert before validating/submitting, maps `ApiError` and network
 * failures without rethrowing, and runs the post-success refresh/toast policy.
 */
export async function runFormCore<T extends Record<string, unknown>, R = void, F extends FormLike<T> = FormLike<T>>(
	form: F,
	o: FormRunnerOptions<T, R, F>
): Promise<FormResult<R>> {
	o.setError('');
	if (!form.valid) return { ok: false, error: '' };
	if (o.beforeSubmit?.(form.data, form) === false) return { ok: false, error: '' };

	let value: R;
	try {
		value = await o.submit(form.data, form);
	} catch (e) {
		const error = o.mapError ? o.mapError(form, e) : formError(form, e, o.rename ? { rename: o.rename } : undefined);
		o.setError(error);
		o.onError?.(e, error);
		return { ok: false, error };
	}

	await o.onSuccess?.(value, form);
	if ((o.invalidate ?? 'success') !== 'never') await o.refresh();
	if (o.toast) o.notify?.(typeof o.toast === 'function' ? o.toast(value, form.data) : o.toast);
	return { ok: true, value };
}
