<script lang="ts">
	import { Check, Copy } from '@lucide/svelte';
	import { toast } from '#lib/toast.js';
	import { Button } from '#lib/components/ui/button/index.js';

	let { command, label = 'Copy command' }: { command: string; label?: string } = $props();
	let copied = $state(false);
	let timer: ReturnType<typeof setTimeout> | undefined;

	async function copy() {
		try {
			await navigator.clipboard.writeText(command);
			copied = true;
			clearTimeout(timer);
			timer = setTimeout(() => (copied = false), 2000);
		} catch {
			toast.error('Could not copy. Select the command and copy it manually.');
		}
	}
</script>

<div class="flex min-w-0 items-stretch border bg-background">
	<code class="flex min-w-0 items-center gap-2 overflow-x-auto px-3 py-2 text-xs whitespace-nowrap">
		<span class="text-muted-foreground select-none" aria-hidden="true">$</span><span>{command}</span>
	</code>
	<Button variant="ghost" size="icon" class="size-auto shrink-0 self-stretch rounded-none border-l px-3" aria-label={copied ? 'Copied' : label} onclick={copy}>
		{#if copied}<Check class="size-4" />{:else}<Copy class="size-4" />{/if}
	</Button>
</div>
