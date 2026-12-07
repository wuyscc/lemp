export type ToastKind = 'success' | 'error' | 'info';

export type Toast = {
	id: number;
	kind: ToastKind;
	message: string;
};

let nextId = 1;

export const toasts = $state<Toast[]>([]);

function push(kind: ToastKind, message: string, durationMs = 4500): number {
	const id = nextId++;
	toasts.push({ id, kind, message });
	if (durationMs > 0 && typeof window !== 'undefined') {
		setTimeout(() => dismiss(id), durationMs);
	}
	return id;
}

export function dismiss(id: number): void {
	const idx = toasts.findIndex((t) => t.id === id);
	if (idx !== -1) toasts.splice(idx, 1);
}

export const toast = {
	success: (message: string, durationMs = 4500) => push('success', message, durationMs),
	error: (message: string, durationMs = 6000) => push('error', message, durationMs),
	info: (message: string, durationMs = 4500) => push('info', message, durationMs),
	dismiss
};
