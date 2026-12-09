<script lang="ts">
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';

	let {
		label, kind = 'table', class: className = ''
	}: { label: string; kind?: 'table' | 'cards' | 'form'; class?: string } = $props();

	let visible = $state(false);
	$effect(() => {
		const timer = setTimeout(() => (visible = true), 150);
		return () => clearTimeout(timer);
	});
</script>

<span role="status" class="sr-only">{visible ? label : ''}</span>
{#if visible}
	<div aria-hidden="true" class={className}>
		{#if kind === 'cards'}
			<div class="grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-4">
				{#each [0, 1, 2, 3] as row (row)}
					<div class="grid gap-3 border bg-card p-4">
						<Skeleton class="h-4 w-2/3" />
						<Skeleton class="h-8 w-1/3" />
						<Skeleton class="h-3 w-1/2" />
					</div>
				{/each}
			</div>
		{:else if kind === 'form'}
			<div class="grid gap-4 border bg-card p-4">
				<Skeleton class="h-4 w-28" />
				<Skeleton class="h-9 w-full max-w-lg" />
				<Skeleton class="h-9 w-full max-w-lg" />
				<Skeleton class="h-8 w-24" />
			</div>
		{:else}
			<div class="divide-y border bg-card">
				{#each ['w-2/3', 'w-1/2', 'w-3/5', 'w-2/5', 'w-7/12'] as width}
					<div class="flex items-center justify-between gap-4 p-3">
						<Skeleton class="h-4 {width}" />
						<Skeleton class="h-4 w-14" />
					</div>
				{/each}
			</div>
		{/if}
	</div>
{/if}
