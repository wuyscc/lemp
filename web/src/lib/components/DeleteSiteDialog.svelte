<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import Modal from './Modal.svelte';
	import { ApiError } from '#lib/api/client.js';
	import { toast } from '#lib/toast.js';
	import { databaseWarning, deleteSite, getSite, type Site, type SiteLinkedDatabase } from '#lib/api/sites.js';

	let { site = $bindable(), ondone }: { site: Site | null; ondone: () => void | Promise<void> } = $props();
	let open = $state(false);
	let busy = $state(false);
	let deleteFiles = $state(false);
	let deleteDatabase = $state(false);
	let database = $state<SiteLinkedDatabase | null>(null);
	let error = $state('');
	$effect(() => {
		open = site !== null;
		deleteFiles = false;
		deleteDatabase = false;
		database = null;
		error = '';
		// The list rows carry no database; a failed lookup just means no database option.
		const id = site?.id;
		if (id === undefined) return;
		let stale = false;
		getSite(id)
			.then((detail) => {
				if (!stale) database = detail.database ?? null;
			})
			.catch(() => {});
		return () => (stale = true);
	});
	$effect(() => {
		if (!open) site = null;
	});

	async function remove() {
		if (!site) return;
		busy = true;
		error = '';
		let warning = '';
		try {
			warning = databaseWarning(await deleteSite(site.id, { deleteFiles, deleteDatabase: deleteDatabase && database !== null }));
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			error = e.message;
			busy = false;
			return;
		}
		busy = false;
		open = false;
		if (warning) toast.error(warning);
		await ondone();
	}
</script>

<Modal bind:open {busy} title="Delete site">
	<div class="grid gap-4">
		<p class="text-sm">
			Delete <strong>{site?.domain}</strong>? Its nginx vhost, PHP pool and system user are removed.
		</p>
		<label class="flex items-start gap-2 text-sm">
			<Checkbox bind:checked={deleteFiles} disabled={busy} />
			<span>Permanently delete <code>/meow/{site?.domain}/</code></span>
		</label>
		{#if database}
			<div class="grid gap-1.5">
				<label class="flex items-start gap-2 text-sm">
					<Checkbox bind:checked={deleteDatabase} disabled={busy} />
					<span>Also delete database <code>{database.name}</code> and its user <code>{database.user}</code></span>
				</label>
				<p class="pl-6 text-xs text-destructive">This cannot be undone. Databases not created by meow are never touched.</p>
			</div>
		{/if}
		{#if error}<Alert.Root variant="destructive">{error}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" disabled={busy} onclick={() => (open = false)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
			<Button disabled={busy} onclick={remove} class="bg-destructive text-background text-[11px] tracking-[0.14em] uppercase hover:bg-destructive/80">
				<Trash2 />Delete site
			</Button>
		</div>
	</div>
</Modal>
