<script lang="ts">
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import { FilePlus, FileText } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Panel from '#lib/components/Panel.svelte';
	import { fmtSize } from '#lib/api/files.js';
	import { groupNginxFiles, shortNginxName } from '#lib/nginx-files.js';
	import { STATE_LABEL, type NginxFile } from '#lib/api/nginx.js';
	import { newNginxFileSchema } from '#lib/schemas/nginx.js';

	let {
		files,
		currentName,
		dirtyName = null,
		listError,
		creating = $bindable(false),
		onretry,
		onopen,
		oncreate
	}: {
		files: NginxFile[];
		currentName: string | null;
		/** The open file when it has unsaved changes. */
		dirtyName?: string | null;
		listError: string;
		/** Whether the new-file row is showing. */
		creating?: boolean;
		onretry: () => void;
		onopen: (name: string) => void;
		oncreate: (name: string) => boolean;
	} = $props();

	const groups = $derived(groupNginxFiles(files));
	const sections = $derived([
		{ id: 'sites', title: 'Sites', items: groups.sites },
		{ id: 'snippets', title: 'Snippets', items: groups.snippets }
	]);

	let newName = $state('');
	let newError = $state('');
	let input = $state<HTMLInputElement | null>(null);

	$effect(() => {
		if (!creating) return;
		if (newName === '') newName = 'snippets/';
		input?.focus();
	});

	function cancel() {
		creating = false;
		newName = newError = '';
	}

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
		cancel();
	}
</script>

<Panel title="Files" count={files.length}>
	<div class="grid gap-3">
		{#if listError}<RetryMessage message={listError} retry={onretry} />{/if}
		{#if creating}
			<form onsubmit={createFile} class="grid gap-2" novalidate>
				<label for="ng-new" class="text-xs font-medium">New file</label>
				<Input id="ng-new" onkeydown={(e) => e.key === 'Escape' && cancel()} bind:ref={input} bind:value={newName} placeholder="snippets/extra.conf" autocomplete="off" spellcheck="false" class="font-mono text-xs" aria-invalid={!!newError} aria-describedby="ng-new-help" />
				<p id="ng-new-help" class="text-xs {newError ? 'text-destructive' : 'text-muted-foreground'}">{newError || 'NAME.conf or snippets/NAME.conf'}</p>
				<div class="flex gap-2">
					<Button type="submit" size="sm" class="text-xs"><FilePlus />Create</Button>
					<Button type="button" size="sm" variant="ghost" onclick={cancel} class="text-xs">Cancel</Button>
				</div>
			</form>
		{:else}
			<div><Button variant="outline" size="sm" onclick={() => (creating = true)} class="text-xs"><FilePlus />New file</Button></div>
		{/if}
		{#if files.length === 0}
			<p class="text-xs text-muted-foreground">No editable nginx files yet.</p>
		{:else}
			<div class="grid max-h-72 gap-3 overflow-y-auto lg:max-h-[60dvh]">
				{#each sections as g (g.id)}
					{#if g.items.length}
						<section aria-labelledby="ng-g-{g.id}" class="grid gap-1">
							<h3 id="ng-g-{g.id}" class="flex items-center justify-between text-xs font-semibold">{g.title}<span class="font-normal text-muted-foreground">{g.items.length}</span></h3>
							<ul class="grid gap-px border bg-border" aria-label={g.title}>
								{#each g.items as f (f.name)}
									<li class="bg-card">
										<button
											type="button"
											onclick={() => onopen(f.name)}
											aria-current={currentName === f.name ? 'true' : undefined}
											title={f.state ? (STATE_LABEL[f.state] ?? f.state) : undefined}
											class="flex w-full items-center gap-2 border-l-2 border-transparent py-2 pl-2.5 pr-2 text-left text-xs hover:bg-accent focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-ring aria-[current=true]:border-primary aria-[current=true]:bg-accent"
										>
											<FileText class="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
											<span class="min-w-0 flex-1 wrap-anywhere font-mono">{shortNginxName(f.name)}</span>
											{#if dirtyName === f.name}
												<span class="size-2 shrink-0 rounded-full bg-primary" aria-hidden="true"></span>
												<span class="sr-only">Unsaved changes</span>
											{/if}
											<span class="shrink-0 text-[11px] text-muted-foreground">{fmtSize(f.size)}</span>
										</button>
									</li>
								{/each}
							</ul>
						</section>
					{/if}
				{/each}
			</div>
		{/if}
	</div>
</Panel>
