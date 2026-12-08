<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Download } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { requestError } from '#lib/errors.js';

	/** Objects found on the server that the panel does not manage yet. onadopt throws on failure. */
	let {
		title,
		noun,
		items,
		onadopt
	}: {
		title: string;
		noun: string;
		items: { id: string; label: string; detail: string }[];
		onadopt: (id: string) => Promise<void>;
	} = $props();

	let busy = $state<string | null>(null);
	let error = $state('');
	async function adopt(id: string) {
		busy = id;
		error = '';
		try {
			await onadopt(id);
		} catch (e) {
			error = requestError(e);
		} finally {
			busy = null;
		}
	}
</script>

{#if items.length > 0}
	<section class="mt-4 border bg-card" aria-label={title}>
		<h2 class="border-b px-3 py-2 text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase">{title}</h2>
		<p class="px-3 pt-2 text-xs text-muted-foreground">
			These {noun}s exist on the database server but were not created here. Adopt one to manage it from the panel.
		</p>
		{#if error}<Alert.Root variant="destructive" class="mx-3 mt-2">{error}</Alert.Root>{/if}
		<ul class="divide-y">
			{#each items as it (it.id)}
				<li class="flex items-center justify-between gap-3 px-3 py-2 text-sm">
					<span class="min-w-0 truncate"><span class="font-medium">{it.label}</span>{#if it.detail} <span class="text-muted-foreground">{it.detail}</span>{/if}</span>
					<Button variant="outline" size="sm" disabled={busy !== null} aria-label="Adopt {noun} {it.label}" onclick={() => adopt(it.id)} class="text-[11px] tracking-[0.14em] uppercase"><Download />Adopt</Button>
				</li>
			{/each}
		</ul>
	</section>
{/if}
