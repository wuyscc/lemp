import { requestError } from '#lib/errors.js';

export function pageRequest<T extends object>(request: Promise<T>) {
	return request.then(
		(value) => ({ ok: true as const, value, error: null }),
		(error: unknown) => ({ ok: false as const, value: null, error: requestError(error) })
	);
}

export type PageRequest<T extends object> = ReturnType<typeof pageRequest<T>>;
