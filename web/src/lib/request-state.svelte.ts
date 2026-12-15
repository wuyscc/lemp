import { invalidate } from '$app/navigation';
import { requestError } from '#lib/errors.js';

export function pageRequest<T extends object>(request: Promise<T>) {
	return request.then(
		(value) => ({ ok: true as const, value, error: null }),
		(error: unknown) => ({ ok: false as const, value: null, error: requestError(error) })
	);
}

export type PageRequest<T extends object> = ReturnType<typeof pageRequest<T>>;

export type TabRequest<T extends object> = {
	identity: string;
	request: PageRequest<T>;
	retry: () => Promise<void>;
};

export function tabRequest<Tab extends string, Revision, T extends object>(
	tabs: { readonly tab: Tab; readonly params: URLSearchParams },
	dependency: `app:${string}`,
	revision: () => Revision,
	load: (tab: Tab, params: URLSearchParams, revision: Revision) => Promise<T>
) {
	const retry = () => invalidate(dependency);
	const source = $derived.by((): TabRequest<T> => {
		const identity = tabs.tab;
		return { identity, request: pageRequest(load(identity, tabs.params, revision())), retry };
	});

	return {
		get source() { return source; },
		retry
	};
}

type Source<T extends object> = {
	request: PageRequest<T>;
	identity?: string;
};

export type RequestState<T extends object> = ReturnType<typeof requestState<T>>;

// A request revision can update the view only while it is the selected source.
// The last good value can be shown during a refresh of the same selection.
export function requestState<T extends object>(read: () => Source<T>) {
	const source = $derived.by(read);
	let loaded = $state.raw<{ identity: string | undefined; value: T }>();
	let settled = $state.raw<{ source: Source<T>; result: Awaited<PageRequest<T>> }>();
	let slow = $state.raw<Source<T>>();

	$effect(() => {
		const pending = source;
		let active = true;
		const timer = setTimeout(() => {
			if (active && source === pending) slow = pending;
		}, 150);
		void pending.request.then((result) => {
			clearTimeout(timer);
			if (!active || source !== pending) return;
			if (result.ok) loaded = { identity: pending.identity, value: result.value };
			settled = { source: pending, result };
		});
		return () => {
			active = false;
			clearTimeout(timer);
		};
	});

	return {
		get value() { return loaded?.identity === source.identity ? loaded?.value : undefined; },
		get result() { return settled?.source === source ? settled.result : undefined; },
		get refreshing() { return slow === source && settled?.source !== source; }
	};
}
