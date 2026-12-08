import { toast as sonner } from 'svelte-sonner';
import ToastMessage from '#lib/components/ToastMessage.svelte';

// Duration defaults to the Toaster's (4500ms); errors stay longer. The message is a component so
// each toast keeps its role: alert for errors, status for the rest.
const show = (kind: 'success' | 'error' | 'info', message: string, duration?: number) =>
	sonner[kind](ToastMessage, {
		componentProps: { role: kind === 'error' ? 'alert' : 'status', message },
		duration
	});

export const toast = {
	success: (message: string) => show('success', message),
	error: (message: string) => show('error', message, 6000),
	info: (message: string) => show('info', message)
};
