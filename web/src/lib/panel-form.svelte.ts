import { invalidateAll } from '$app/navigation';
import { defaults, superForm, type SuperValidated } from 'sveltekit-superforms';
import { zod4, zod4Client, type ZodValidationSchema } from 'sveltekit-superforms/adapters';
import type { Infer } from 'sveltekit-superforms/adapters';
import { runFormCore, type FormRunnerOptions } from '#lib/form-runner.js';
import { toast } from '#lib/toast.js';

export type { FormInvalidatePolicy, FormResult } from '#lib/form-runner.js';

export type PanelFormOptions<T extends Record<string, unknown>, R = void> = Omit<
	FormRunnerOptions<T, R, SuperValidated<T>>,
	'setError' | 'refresh' | 'notify'
> & {
	id?: string;
	initial?: Partial<T>;
	refresh?: () => Promise<unknown>;
};

/**
 * Panel SPA form wrapper around `superForm`:
 * enforces `SPA: true`, `invalidateAll: false`, `dataType: 'json'`,
 * `validators: zod4Client(schema)`, `resetForm: false`, and owns reactive
 * `error` state that clears before submit and on `reset()`.
 */
export function panelForm<S extends ZodValidationSchema, R = void>(
	schema: S,
	opts: PanelFormOptions<Infer<S, 'zod4'>, R>
) {
	type T = Infer<S, 'zod4'>;
	let formError = $state('');
	const initialData = opts.initial !== undefined ? defaults(opts.initial as T, zod4(schema)) : defaults(zod4(schema));

	const sf = superForm<T>(initialData, {
		...(opts.id !== undefined ? { id: opts.id } : {}),
		SPA: true,
		invalidateAll: false,
		dataType: 'json',
		validators: zod4Client(schema),
		resetForm: false,
		async onUpdate({ form }) {
			await runFormCore(form, {
				...opts,
				setError: (msg) => {
					formError = msg;
				},
				refresh: opts.refresh ?? invalidateAll,
				notify: toast.success
			});
		}
	});

	return {
		...sf,
		get error() {
			return formError;
		},
		set error(value: string) {
			formError = value;
		},
		clearError() {
			formError = '';
		},
		reset(...args: Parameters<typeof sf.reset>) {
			formError = '';
			return sf.reset(...args);
		}
	};
}
