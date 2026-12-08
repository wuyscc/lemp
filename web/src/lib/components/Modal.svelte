<script lang="ts">
 import type { Snippet } from 'svelte';
 import * as Dialog from '#lib/components/ui/dialog/index.js';

 let { open = $bindable(false), title, wide = false, busy = false, children }: {
  open: boolean; title: string; wide?: boolean; busy?: boolean; children: Snippet;
 } = $props();
</script>

<Dialog.Root bind:open={() => open, (value) => { if (!busy) open = value; }}>
 <Dialog.Content onInteractOutside={(e) => { if ((e.target as Element | null)?.closest('[data-sonner-toaster]')) e.preventDefault(); }} showCloseButton={!busy} class="max-h-[calc(100dvh-2rem)] grid-rows-[auto_minmax(0,1fr)] gap-0 overflow-hidden rounded-none border bg-card p-0 *:data-[slot=dialog-close]:top-2 *:data-[slot=dialog-close]:right-2 {wide ? 'sm:max-w-4xl' : 'sm:max-w-xl'}">
  <Dialog.Title class="flex min-h-12 items-center border-b px-4 py-3 pr-14 text-[11px] font-medium tracking-[0.14em] uppercase">{title}</Dialog.Title>
  <div class="overflow-y-auto p-4">{@render children()}</div>
 </Dialog.Content>
</Dialog.Root>
