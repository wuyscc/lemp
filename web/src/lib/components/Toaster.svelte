<script lang="ts">
	import { fly } from 'svelte/transition';
	import { X } from '@lucide/svelte';
	import { dismiss, toasts, type ToastKind } from '#lib/toast.svelte.js';

	const ACCENT: Record<ToastKind, string> = {
		success: 'border-l-2 border-l-ok',
		error: 'border-l-2 border-l-destructive',
		info: 'border-l-2 border-l-primary'
	};

	const DOT: Record<ToastKind, string> = {
		success: 'bg-ok',
		error: 'bg-destructive',
		info: 'bg-primary'
	};
</script>

{#if toasts.length > 0}
	<div
		aria-live="polite"
		aria-label="Notifications"
		class="pointer-events-none fixed right-4 bottom-4 z-50 flex w-[calc(100%-2rem)] max-w-sm flex-col gap-2"
	>
		{#each toasts as t (t.id)}
			<div
				role={t.kind === 'error' ? 'alert' : 'status'}
				transition:fly={{ y: 8, duration: 150 }}
				class="pointer-events-auto flex items-start gap-2.5 border bg-card px-3 py-2.5 text-xs text-card-foreground shadow-sm {ACCENT[t.kind]}"
			>
				<span class="mt-1.5 size-1.5 shrink-0 {DOT[t.kind]}" aria-hidden="true"></span>
				<p class="min-w-0 flex-1 leading-relaxed break-words">{t.message}</p>
				<button
					type="button"
					onclick={() => dismiss(t.id)}
					aria-label="Dismiss notification"
					class="-mr-1 flex size-5 shrink-0 items-center justify-center text-muted-foreground transition-colors hover:text-foreground"
				>
					<X class="size-3.5" />
				</button>
			</div>
		{/each}
	</div>
{/if}
