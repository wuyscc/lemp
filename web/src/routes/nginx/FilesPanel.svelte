<script lang="ts">
	import RetryMessage from '#lib/components/RetryMessage.svelte';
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
		onretry,
		onopen,
		oncreate
	}: {
		files: NginxFile[];
		currentName: string | null;
		listError: string;
		onretry: () => void;
		onopen: (name: string) => void;
		oncreate: (name: string) => boolean;
	} = $props();

	const btn = 'text-xs';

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
		{#if listError}<RetryMessage message={listError} retry={onretry} />{/if}
		{#if files.length === 0}
			<p class="text-xs text-muted-foreground">No editable nginx files yet.</p>
		{:else}
			<ul class="grid max-h-72 gap-px overflow-y-auto border bg-border lg:max-h-[44dvh]" aria-label="nginx files">
				{#each files as f (f.name)}
					<li class="bg-card">
						<button
							type="button"
							onclick={() => onopen(f.name)}
							aria-current={currentName === f.name ? 'true' : undefined}
							class="grid w-full gap-1 border-l-2 border-transparent py-2 pl-2.5 pr-2 text-left text-xs hover:bg-accent focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-ring aria-[current=true]:border-primary aria-[current=true]:bg-accent"
						>
							<span class="flex min-w-0 items-center gap-2"><FileText class="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" /><span class="wrap-anywhere font-mono">{f.name}</span></span>
							<span class="flex flex-wrap gap-x-2 pl-[1.375rem] text-[11px] text-muted-foreground">
								<span>{fmtSize(f.size)}</span>
								{#if f.state}<span>{STATE_LABEL[f.state] ?? f.state}</span>{/if}
							</span>
						</button>
					</li>
				{/each}
			</ul>
		{/if}
		<form onsubmit={createFile} class="grid gap-2 border-t pt-3" novalidate>
			<Field id="ng-new" label="New file" error={newError} hint="NAME.conf or snippets/NAME.conf">
				<Input id="ng-new" bind:value={newName} placeholder="snippets/extra.conf" autocomplete="off" spellcheck="false" class="font-mono text-xs" aria-invalid={!!newError} />
			</Field>
			<div><Button type="submit" variant="outline" class={btn}><FilePlus />Create</Button></div>
		</form>
	</div>
</Panel>
