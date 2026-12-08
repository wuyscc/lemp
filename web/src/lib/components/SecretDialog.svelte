<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Check, Copy } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import Modal from './Modal.svelte';

	type Item = { label: string; value: string };
	/**
	 * Shows a generated password once (user + password), or several generated values (items, e.g. the
	 * database name, user and password a tool job created). It lives only in this prop and is dropped
	 * when the dialog closes.
	 */
	let { secret = $bindable() }: { secret: { user: string; password: string; items?: Item[] } | null } = $props();
	let copied = $state('');
 let revealed = $state(false);
	let failed = $state(false);

	const rows = $derived<Item[]>(secret?.items ?? [{ label: `Password for ${secret?.user}`, value: secret?.password ?? '' }]);

	async function copy(v: string) {
		failed = false;
		try {
			await navigator.clipboard.writeText(v);
			copied = v;
		} catch {
			failed = true;
		}
	}
</script>

<Modal
	bind:open={() => secret !== null, (v) => { if (!v) { secret = null; copied = ''; failed = false; revealed = false; } }}
	title={secret?.items ? 'Generated credentials' : 'Generated password'}
>
	<div class="grid gap-4">
		<Alert.Root variant="destructive">
			{secret?.items ? 'These values are' : 'This password is'} shown only once. {secret?.items ? 'They are' : 'It is'} not stored and cannot be shown again. Copy {secret?.items ? 'them' : 'it'} now.
		</Alert.Root>
		{#each rows as r (r.label)}
			<div class="grid gap-1.5">
				<span class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">{r.label}</span>
				<div class="flex gap-2">
					<code class="block min-w-0 flex-1 border bg-background px-3 py-2 text-sm break-all select-all">{revealed ? r.value : '••••••••••••'}</code>
					<Button variant="outline" size="icon" aria-label="Copy {r.label}" onclick={() => copy(r.value)}>
						{#if copied === r.value}<Check />{:else}<Copy />{/if}
					</Button>
				</div>
			</div>
		{/each}
		<Button type="button" variant="outline" onclick={() => (revealed = !revealed)}>{revealed ? 'Hide' : 'Reveal'}</Button>
  {#if copied}<p role="status" class="text-xs">Copied to clipboard.</p>{/if}
  {#if failed}<p role="alert" class="text-xs text-destructive">Could not copy. Select the value and copy it manually.</p>{/if}
		<div class="flex justify-end gap-2">
			<Button onclick={() => (secret = null)} class="text-[11px] tracking-[0.14em] uppercase">Done</Button>
		</div>
	</div>
</Modal>
