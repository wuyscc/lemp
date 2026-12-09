<script lang="ts">
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';

	let { detail }: { detail: boolean } = $props();
</script>

<div aria-busy="true" aria-label={detail ? 'Loading site settings' : 'Loading sites'}>
	<span role="status" class="sr-only">{detail ? 'Loading site settings' : 'Loading sites'}</span>
	<div aria-hidden="true" class="grid gap-4">
		{#if detail}<Skeleton class="h-4 w-16" />{/if}
		<div class="flex items-start justify-between gap-4 border-b pb-4">
			<div class="grid gap-2">
				<Skeleton class="h-7 {detail ? 'w-44 sm:w-60' : 'w-20'}" />
				<Skeleton class="h-3 w-36" />
			</div>
			<Skeleton class="h-9 w-24" />
		</div>
		{#if detail}
			<div class="grid gap-4 border bg-card p-4">
				<div class="flex flex-wrap gap-2 border-b pb-3">
					{#each ['w-16', 'w-32', 'w-12', 'w-28', 'w-16'] as width}
						<Skeleton class="h-8 {width}" />
					{/each}
				</div>
				<div class="grid max-w-2xl gap-4">
					<Skeleton class="h-9 w-full" />
					<div class="grid gap-3 sm:grid-cols-2">
						<Skeleton class="h-9 w-full" /><Skeleton class="h-9 w-full" />
					</div>
					<Skeleton class="h-9 w-full" />
				</div>
			</div>
		{:else}
			<div class="flex flex-wrap items-end gap-3">
				<Skeleton class="h-9 w-44 sm:w-64" /><Skeleton class="h-9 w-28" /><Skeleton class="h-9 w-20" />
			</div>
			<div class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3 2xl:grid-cols-4">
				{#each [1, 2, 3, 4] as row (row)}
					<div class="grid gap-3 border bg-card p-4 {row > 2 ? 'hidden lg:grid' : ''}">
						<div class="flex items-center justify-between gap-3">
							<Skeleton class="h-5 w-32" /><Skeleton class="h-5 w-14" />
						</div>
						<Skeleton class="h-3 w-20" />
						<div class="grid gap-2 border-y py-3">
							<Skeleton class="h-3 w-2/3" /><Skeleton class="h-3 w-1/2" />
						</div>
						<Skeleton class="h-8 w-20" />
					</div>
				{/each}
			</div>
		{/if}
	</div>
</div>
