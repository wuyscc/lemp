<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { FilePlus, FileText } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Panel from '#lib/components/Panel.svelte';
	import Field from '#lib/components/Field.svelte';
	import { fmtSize } from '#lib/api/files.js';
	import { STATE_LABEL, type NginxFile } from '#lib/api/nginx.js';
	import { newNginxFileSchema } from '#lib/schemas/nginx.js';

	let {
		files,
		currentName,
		listError,
		discardFor,
		onopen,
		oncreate
	}: {
		files: NginxFile[];
		currentName: string | null;
		listError: string;
		discardFor: string | null;
		onopen: (name: string) => void;
		oncreate: (name: string) => boolean;
	} = $props();

	const btn = 'text-[11px] tracking-[0.14em] uppercase';

	let newName = $state('');
	let newError = $state('');
	function createFile(e: Event) {
		e.preventDefault();
		const r = newNginxFileSchema.safeParse({ name: newName.trim() });
		if (!r.success) {
			newError = r.error.issues[0].message;
			return;
		}
		const name = r.data.name;
		if (files.some((f) => f.name === name)) {
			newError = 'a file with this name exists; open it from the list';
			return;
		}
		if (!oncreate(name)) return;
		newName = newError = '';
	}
</script>

<Panel title="Files" count={files.length}>
	<div class="grid gap-3">
		{#if listError}<Alert.Root variant="destructive">{listError}</Alert.Root>{/if}
		{#if files.length === 0}
			<p class="text-xs text-muted-foreground">No editable nginx files yet.</p>
		{:else}
			<ul class="grid gap-px border bg-border" aria-label="nginx files">
				{#each files as f (f.name)}
					<li class="bg-card">
						<button
							type="button"
							onclick={() => onopen(f.name)}
							aria-current={currentName === f.name ? 'true' : undefined}
							class="flex w-full items-center justify-between gap-2 px-3 py-2 text-left text-xs hover:bg-accent aria-[current=true]:bg-accent"
						>
							<span class="flex min-w-0 items-center gap-2"><FileText class="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" /><span class="truncate font-mono">{f.name}</span></span>
							<span class="shrink-0 text-muted-foreground">{fmtSize(f.size)}</span>
						</button>
						{#if f.state}<p class="px-3 pb-2 text-[10px] tracking-[0.14em] text-muted-foreground uppercase">{STATE_LABEL[f.state] ?? f.state}</p>{/if}
					</li>
				{/each}
			</ul>
		{/if}
		{#if discardFor}<Alert.Root variant="destructive">You have unsaved changes. Choose again to discard them.</Alert.Root>{/if}
		<form onsubmit={createFile} class="grid gap-2 border-t pt-3" novalidate>
			<Field id="ng-new" label="New file" error={newError} hint="NAME.conf or snippets/NAME.conf">
				<Input id="ng-new" bind:value={newName} placeholder="snippets/extra.conf" autocomplete="off" spellcheck="false" class="font-mono text-xs" aria-invalid={!!newError} />
			</Field>
			<div><Button type="submit" variant="outline" class={btn}><FilePlus />Create</Button></div>
		</form>
	</div>
</Panel>
