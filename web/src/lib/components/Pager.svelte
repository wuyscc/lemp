<script lang="ts">
	import * as Pagination from '#lib/components/ui/pagination/index.js';
	import { buttonVariants } from '#lib/components/ui/button/index.js';
	import type { Meta } from '#lib/api/client.js';

	let {
		meta,
		noun,
		plural = `${noun}s`,
		ongo
	}: {
		meta: Meta;
		noun: string;
		plural?: string;
		ongo: (changes: Record<string, string | null>) => void;
	} = $props();

	const button = buttonVariants({ variant: 'outline', size: 'sm' });
</script>

<!-- The page lives in the URL: read it from meta and navigate on change. -->
<Pagination.Root
	count={meta.total}
	perPage={meta.per_page}
	bind:page={() => meta.page, (p) => ongo({ page: String(p) })}
	aria-label="Pagination"
	class="items-center justify-between gap-3 pt-3 text-xs text-muted-foreground"
>
	<span>{meta.total} {meta.total === 1 ? noun : plural} · page {meta.page} of {Math.max(meta.total_pages, 1)}</span>
	<Pagination.Content class="gap-2">
		<!-- aria-label unset: the visible text stays the accessible name. -->
		<Pagination.Item><Pagination.Previous class={button} aria-label={undefined} /></Pagination.Item>
		<Pagination.Item><Pagination.Next class={button} aria-label={undefined} /></Pagination.Item>
	</Pagination.Content>
</Pagination.Root>
