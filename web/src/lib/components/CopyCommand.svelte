<script lang="ts">
	import { onDestroy } from 'svelte';
	import { Check, Copy } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';

	let { command, label = 'Copy command' }: { command: string; label?: string } = $props();
	let copied = $state(false);
	let copyFailed = $state(false);
	let timer: ReturnType<typeof setTimeout> | undefined;
	let commandEl = $state<HTMLElement>();

	onDestroy(() => clearTimeout(timer));

	function selectCommand(): boolean {
		if (!commandEl) return false;
		const range = document.createRange();
		range.selectNodeContents(commandEl);
		const sel = getSelection();
		sel?.removeAllRanges();
		sel?.addRange(range);
		return true;
	}

	async function copy() {
		let ok = false;
		try {
			await navigator.clipboard.writeText(command);
			ok = true;
		} catch {
			// Plain-HTTP origins have no clipboard API; select the text and try the legacy copy.
			try {
				ok = selectCommand() && document.execCommand('copy');
			} catch {
				ok = false;
			}
		}
		if (!ok) selectCommand();
		copied = ok;
		copyFailed = !ok;
		clearTimeout(timer);
		timer = setTimeout(
			() => {
				copied = false;
				copyFailed = false;
			},
			ok ? 2000 : 6000
		);
	}
</script>

<div class="grid min-w-0 gap-1.5">
	<div class="flex min-w-0 items-stretch border bg-background">
		<code class="flex min-w-0 items-center gap-2 overflow-x-auto px-3 py-2 text-xs whitespace-nowrap">
			<span class="text-muted-foreground select-none" aria-hidden="true">$</span><span bind:this={commandEl}>{command}</span>
		</code>
		<Button
			variant="ghost"
			size="icon"
			class="size-auto shrink-0 self-stretch rounded-none border-l px-3"
			aria-label={copied ? 'Copied' : label}
			title={copied ? 'Copied' : 'Copy'}
			onclick={copy}
		>
			{#if copied}<Check class="size-4" />{:else}<Copy class="size-4" />{/if}
		</Button>
	</div>
	{#if copyFailed}
		<p role="status" class="text-xs text-destructive">Copy failed: select the command and copy it.</p>
	{/if}
</div>
