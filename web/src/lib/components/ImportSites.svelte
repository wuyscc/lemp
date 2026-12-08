<script lang="ts">
	import { invalidateAll } from '$app/navigation';
	import { Download } from '@lucide/svelte';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import { ApiError } from '#lib/api/client.js';
	import { importSites, type ImportableSite } from '#lib/api/sites.js';

	let { candidates }: { candidates: ImportableSite[] } = $props();
	let open = $state(false);
	let picked = $state<string[]>([]);
	let busy = $state(false);
	let error = $state('');
	const ready = $derived(candidates.filter((c) => c.importable));

	function show() {
		picked = ready.map((c) => c.domain);
		error = '';
		open = true;
	}
	async function run() {
		busy = true;
		error = '';
		try {
			await importSites(picked);
			open = false;
			await invalidateAll();
		} catch (e) {
			error = e instanceof ApiError ? e.message : 'Import failed';
		} finally {
			busy = false;
		}
	}
</script>

{#if candidates.length > 0}
	<div role="status" class="mb-4 flex flex-wrap items-center justify-between gap-3 border border-primary px-3 py-2 text-sm">
		<p>
			{candidates.length}
			{candidates.length === 1 ? 'site was' : 'sites were'} created with the installer (<code>meow site add</code>) and
			{candidates.length === 1 ? 'is' : 'are'} not in the panel yet.
		</p>
		<Button variant="outline" onclick={show} class="h-9 text-[11px] tracking-[0.14em] uppercase"><Download />Import existing sites</Button>
	</div>

	<Modal bind:open title="Import existing sites">
		<div class="grid gap-4">
			<p class="text-xs text-muted-foreground">
				Importing records the site in the panel and leaves its nginx config untouched. When you first save an imported site, the panel
				re-renders the config in its own format; custom nginx directives, redirects and basic auth in the installer's config are replaced.
			</p>
			<ul class="grid gap-2">
				{#each candidates as c (c.domain)}
					<li>
						<label class="flex items-start gap-2 text-sm {c.importable ? '' : 'text-muted-foreground'}">
							<Checkbox class="mt-0.5" disabled={!c.importable} bind:checked={() => picked.includes(c.domain), (on) => (picked = on ? [...picked, c.domain] : picked.filter((d) => d !== c.domain))} />
							<span>
								<span class="font-medium">{c.domain}</span>
								<span class="text-xs text-muted-foreground">
									{c.type}{c.php ? `, PHP ${c.php}` : ''}{c.ssl ? ', HTTPS' : ''}
									{#if !c.importable}· not importable: {c.reason}{/if}
								</span>
							</span>
						</label>
					</li>
				{/each}
			</ul>
			{#if error}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{error}</p>{/if}
			<div class="flex justify-end gap-2">
				<Button variant="outline" onclick={() => (open = false)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
				<Button onclick={run} disabled={busy || picked.length === 0} class="text-[11px] tracking-[0.14em] uppercase"><Download />Import {picked.length}</Button>
			</div>
		</div>
	</Modal>
{/if}
