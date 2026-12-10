<script lang="ts">
	import type { Snippet } from 'svelte';
	import * as Dialog from '#lib/components/ui/dialog/index.js';

	let { open = $bindable(false), title, description, wide = false, busy = false, children, footer }: {
		open: boolean;
		title: string;
		description?: string;
		wide?: boolean;
		busy?: boolean;
		children: Snippet;
		footer?: Snippet;
	} = $props();

	let opener: HTMLElement | undefined;
</script>

<Dialog.Root bind:open={() => open, (value) => { if (!busy) open = value; }}>
	<Dialog.Content
		onOpenAutoFocus={() => {
			const focused = document.activeElement;
			opener = focused instanceof HTMLElement ? focused : undefined;
		}}
		onCloseAutoFocus={(event) => {
			if (!opener?.isConnected || opener === document.body) return;
			event.preventDefault();
			opener.focus({ preventScroll: true });
		}}
		onInteractOutside={(event) => {
			if ((event.target as Element | null)?.closest('[data-sonner-toaster]')) event.preventDefault();
		}}
		showCloseButton={!busy}
		class="max-h-[calc(100dvh-2rem)] grid-rows-[auto_minmax(0,1fr)_auto] gap-0 overflow-hidden rounded-none border bg-card p-0 *:data-[slot=dialog-close]:top-2 *:data-[slot=dialog-close]:right-2 {wide ? 'sm:max-w-4xl' : 'sm:max-w-lg'}"
	>
		<Dialog.Title class="min-h-12 border-b px-4 py-3 pr-14 text-base font-semibold wrap-anywhere">{title}</Dialog.Title>
		<div class="min-w-0 overflow-y-auto overscroll-contain p-4">
			{#if description}<Dialog.Description class="mb-4 text-xs leading-relaxed">{description}</Dialog.Description>{/if}
			{@render children()}
		</div>
		{#if footer}
			<div class="flex flex-wrap justify-end gap-2 border-t bg-card px-4 py-3">
				{@render footer()}
			</div>
		{/if}
	</Dialog.Content>
</Dialog.Root>
