<script lang="ts">
	import { getClamAVReportFindings } from '#lib/api/host-security.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { requestError } from '#lib/errors.js';

	let { id, count }: { id: string; count: number } = $props();
	let findings = $state<string[]>([]);
	let nextOffset = $state<number | undefined>(0);
	let loading = $state(false);
	let error = $state('');

	async function load() {
		if (loading || nextOffset === undefined) return;
		loading = true;
		error = '';
		try {
			const page = await getClamAVReportFindings(id, nextOffset);
			findings = [...findings, ...page.findings];
			nextOffset = page.next_offset;
		} catch (err) {
			error = requestError(err);
		} finally {
			loading = false;
		}
	}
</script>

<details class="mt-2" ontoggle={(event) => {
	if (event.currentTarget.open && nextOffset === 0) void load();
}}>
	<summary class="cursor-pointer">{count} {count === 1 ? 'finding' : 'findings'}</summary>
	{#if findings.length}
		<ul class="mt-1 list-disc space-y-1 pl-5">
			{#each findings as finding}
				<li class="break-all font-mono text-xs">{finding}</li>
			{/each}
		</ul>
	{/if}
	{#if error}<p class="mt-1 text-xs text-destructive" role="alert">{error}</p>{/if}
	{#if nextOffset !== undefined}
		<Button size="sm" variant="outline" class="mt-2" disabled={loading} onclick={load}>
			{loading ? 'Loading findings…' : error ? 'Retry' : 'Show more findings'}
		</Button>
	{/if}
</details>
