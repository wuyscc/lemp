<script lang="ts" module>
	export type LoadingKind = 'table' | 'cards' | 'form' | 'select' | 'editor' | 'log' | 'php';
</script>

<script lang="ts">
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';

	let {
		label, kind = 'table', class: className = ''
	}: { label: string; kind?: LoadingKind; class?: string } = $props();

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
		{:else if kind === 'form' || kind === 'select'}
			<div class="grid gap-4 {kind === 'form' ? 'border bg-card p-4' : ''}">
				<Skeleton class="h-4 w-28" />
				<Skeleton class="h-9 w-full {kind === 'form' ? 'max-w-lg' : ''}" />
				{#if kind === 'form'}
					<Skeleton class="h-9 w-full max-w-lg" />
					<Skeleton class="h-8 w-24" />
				{:else}
					<Skeleton class="h-12 w-full" />
				{/if}
			</div>
		{:else if kind === 'php'}
			<div class="grid gap-4">
				<div class="border bg-card">
					<div class="border-b p-4"><Skeleton class="h-4 w-36" /></div>
					<div class="grid gap-6 p-4 xl:grid-cols-[2fr_3fr]">
						<div class="grid gap-3">
							<Skeleton class="h-4 w-28" />
							<div class="grid grid-cols-2 gap-3">
								<Skeleton class="h-9 w-full max-w-36" />
								<Skeleton class="h-9 w-full max-w-36" />
								<Skeleton class="h-9 w-full max-w-36" />
								<Skeleton class="h-9 w-full max-w-36" />
							</div>
						</div>
						<div class="grid gap-3">
							<Skeleton class="h-4 w-24" />
							<Skeleton class="h-8 w-full max-w-xs" />
							<Skeleton class="h-6 w-full max-w-md" />
						</div>
					</div>
				</div>
				<div class="border bg-card p-4"><Skeleton class="h-4 w-32" /></div>
			</div>
		{:else if kind === 'editor' || kind === 'log'}
			<div class="grid gap-3 {kind === 'editor' ? 'lg:grid-cols-[16rem_minmax(0,1fr)]' : ''}">
				{#if kind === 'editor'}
					<div class="grid content-start gap-3 border bg-card p-4">
						<Skeleton class="h-4 w-24" />
						<Skeleton class="h-9 w-full" />
						<Skeleton class="h-9 w-full" />
					</div>
				{/if}
				<div class="grid min-h-[max(16rem,calc(100dvh-18rem))] content-start gap-3 border bg-card p-4">
					<Skeleton class="mb-3 h-8 w-40 max-w-full" />
					{#each ['w-2/3', 'w-1/2', 'w-3/5', 'w-2/5', 'w-7/12'] as width}
						<Skeleton class="h-3 {width}" />
					{/each}
				</div>
			</div>
		{:else}
			<div class="divide-y border bg-card">
				{#each ['w-2/3', 'w-1/2', 'w-3/5', 'w-2/5', 'w-7/12'] as width, row (row)}
					<div class="grid grid-cols-[minmax(0,2fr)_minmax(0,1fr)_3.5rem] items-center gap-4 p-3 first:bg-muted/30">
						<Skeleton class="h-4 {width}" />
						<Skeleton class="h-4 w-3/4" />
						<Skeleton class="h-4 w-full" />
					</div>
				{/each}
			</div>
		{/if}
	</div>
{/if}
