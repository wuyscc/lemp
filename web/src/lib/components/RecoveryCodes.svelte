<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Check, Copy, Download } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { copyText } from '#lib/api/security.js';
	import Modal from './Modal.svelte';

	/** Shows recovery codes once. They live only in this prop and are dropped when the dialog closes. */
	let { codes = $bindable() }: { codes: string[] | null } = $props();
	let copied = $state(false);
	let failed = $state(false);

	async function copy() {
		copied = await copyText(codes!.join('\n'));
		failed = !copied;
	}
	function download() {
		const url = URL.createObjectURL(new Blob([codes!.join('\n') + '\n'], { type: 'text/plain' }));
		const a = document.createElement('a');
		a.href = url;
		a.download = 'meow-recovery-codes.txt';
		a.click();
		URL.revokeObjectURL(url);
	}
</script>

<Modal
	bind:open={() => codes !== null, (v) => { if (!v) { codes = null; copied = false; failed = false; } }}
	title="Recovery codes"
>
	<div class="grid gap-4">
		<Alert.Root variant="destructive">
			These codes are shown only once and cannot be shown again. Each one signs you in once if you lose your authenticator. Store them somewhere safe.
		</Alert.Root>
		<ul class="grid grid-cols-2 gap-x-4 gap-y-1 border bg-background px-3 py-2 text-sm select-all">
			{#each codes ?? [] as c}<li><code>{c}</code></li>{/each}
		</ul>
		{#if failed}<p role="alert" class="text-xs text-destructive">Could not copy. Select the codes and copy them manually.</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={copy} class="text-[11px] tracking-[0.14em] uppercase">
				{#if copied}<Check />Copied{:else}<Copy />Copy{/if}
			</Button>
			<Button variant="outline" onclick={download} class="text-[11px] tracking-[0.14em] uppercase"><Download />Download</Button>
			<Button onclick={() => (codes = null)} class="text-[11px] tracking-[0.14em] uppercase">Done</Button>
		</div>
	</div>
</Modal>
