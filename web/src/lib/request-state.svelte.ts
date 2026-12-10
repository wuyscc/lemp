import type { PageRequest } from './page-request.js';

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
