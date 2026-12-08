<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import Modal from './Modal.svelte';
	import { ApiError } from '#lib/api/client.js';
	import { deleteSite, type Site } from '#lib/api/sites.js';

	let { site = $bindable(), ondone }: { site: Site | null; ondone: () => void | Promise<void> } = $props();
	let open = $state(false);
	let busy = $state(false);
	let error = $state('');
	$effect(() => {
		open = site !== null;
		error = '';
	});
	$effect(() => {
		if (!open) site = null;
	});

	async function remove() {
		if (!site) return;
		busy = true;
		error = '';
		try {
			await deleteSite(site.id);
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			error = e.message;
			busy = false;
			return;
		}
		busy = false;
		open = false;
		await ondone();
	}
</script>

<Modal bind:open title="Delete site">
	<div class="grid gap-4">
		<p class="text-sm">
			Delete <strong>{site?.domain}</strong>? Its nginx vhost, PHP pool and system user are removed. The site files under
			<code>{site?.dir || `/meow/${site?.domain}/`}</code> are <strong>not</strong> deleted.
		</p>
		{#if error}<Alert.Root variant="destructive">{error}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (open = false)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
			<Button disabled={busy} onclick={remove} class="bg-destructive text-background text-[11px] tracking-[0.14em] uppercase hover:bg-destructive/80">
				<Trash2 />Delete site
			</Button>
		</div>
	</div>
</Modal>
