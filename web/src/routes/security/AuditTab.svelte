<script lang="ts">
	import { Table } from '#lib/components/ui/table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { page } from '$app/state';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Chip from '#lib/components/Chip.svelte';
	import type { Meta } from '#lib/api/client.js';
	import { stamp } from '#lib/api/backups.js';
	import type { AuditEntry } from '#lib/api/security.js';
	import { auditStatusDot } from '#lib/status.js';

	let {
		audit,
		meta,
		ongo
	}: {
		audit: AuditEntry[];
		meta: Meta;
		ongo: (changes: Record<string, string | null>) => void;
	} = $props();

	const params = $derived(page.url.searchParams);
	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
	const td = 'px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5';

	const filtered = $derived([...params.keys()].some((k) => k !== 'tab' && k !== 'page'));
	let filtersKey = $derived(page.url.search);
	let q = $state('');
	let user = $state('');
	$effect(() => {
		filtersKey;
		q = params.get('q') ?? '';
		user = params.get('user') ?? '';
	});
	const applyText = (e: SubmitEvent) => {
		e.preventDefault();
		ongo({ q: q.trim() || null, user: user.trim() || null });
	};
</script>

<form onsubmit={applyText} class="flex flex-wrap items-end gap-3 pb-4">
	<div class="grid gap-1.5">
		<label for="f-q" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Path contains</label>
		<Input id="f-q" bind:value={q} class="w-44" placeholder="/sites" />
	</div>
	<div class="grid gap-1.5">
		<label for="f-user" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">User</label>
		<Input id="f-user" bind:value={user} class="w-32" />
	</div>
	<div class="grid gap-1.5">
		<label for="f-method" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Method</label>
		<NativeSelect id="f-method" class="{sel} w-28" value={params.get('method') ?? ''} onchange={(e) => ongo({ method: e.currentTarget.value || null })}>
			<option value="">All</option>
			{#each ['POST', 'PUT', 'PATCH', 'DELETE'] as m}<option value={m}>{m}</option>{/each}
		</NativeSelect>
	</div>
	<div class="grid gap-1.5">
		<label for="f-status" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Status</label>
		<NativeSelect id="f-status" class="{sel} w-28" value={params.get('status') ?? ''} onchange={(e) => ongo({ status: e.currentTarget.value || null })}>
			<option value="">All</option>
			{#each ['2xx', '3xx', '4xx', '5xx'] as s}<option value={s}>{s}</option>{/each}
		</NativeSelect>
	</div>
	<div class="grid gap-1.5">
		<label for="f-from" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">From</label>
		<Input id="f-from" type="date" class="{sel} w-40" value={params.get('from') ?? ''} onchange={(e) => ongo({ from: e.currentTarget.value || null })} />
	</div>
	<div class="grid gap-1.5">
		<label for="f-to" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">To</label>
		<Input id="f-to" type="date" class="{sel} w-40" value={params.get('to') ?? ''} onchange={(e) => ongo({ to: e.currentTarget.value || null })} />
	</div>
	<Button type="submit" variant="outline" class="h-9 {btn}">Apply</Button>
</form>

{#if audit.length === 0}
	<div class="border bg-card p-8 text-center text-sm">No audit entries{filtered ? ' match' : ' yet'}.</div>
{:else}
	<div class="border bg-card">
		<Table class="w-full text-sm max-md:block">
			<thead class="border-b max-md:sr-only">
				<tr>
					<th scope="col" class={th}>Time (UTC)</th>
					<th scope="col" class={th}>Actor</th>
					<th scope="col" class={th}>Action</th>
					<th scope="col" class={th}>Request</th>
					<th scope="col" class={th}>Status</th>
					<th scope="col" class={th}>IP</th>
				</tr>
			</thead>
			<tbody class="max-md:block">
				{#each audit as a (a.id)}
					<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
						<td class="{td} text-muted-foreground"><time datetime={a.ts}>{stamp(a.ts)}</time></td>
						<td class={td}>
							{a.username || '—'}
							{#if a.token_id !== null}<Chip>token {a.token_id}</Chip>{/if}
						</td>
						<td class={td}>
							{a.action || '—'}
							{#if a.detail}<span class="block text-xs text-muted-foreground">{a.detail}</span>{/if}
						</td>
						<td class="{td} text-xs"><span class="font-medium">{a.method}</span> <code class="break-all">{a.path}</code></td>
						<td class={td}>
							<span class="inline-flex items-center gap-1.5 text-xs tabular-nums"><span class="size-1.5 {auditStatusDot(a.status)}" aria-hidden="true"></span>{a.status}</span>
						</td>
						<td class="{td} text-xs text-muted-foreground">{a.ip || '—'}</td>
					</tr>
				{/each}
			</tbody>
		</Table>
	</div>
	<nav aria-label="Pagination" class="flex items-center justify-between gap-3 pt-3 text-xs text-muted-foreground">
		<span>{meta.total} {meta.total === 1 ? 'entry' : 'entries'} · page {meta.page} of {Math.max(meta.total_pages, 1)}</span>
		<span class="flex gap-2">
			<Button variant="outline" size="sm" disabled={meta.page <= 1} onclick={() => ongo({ page: String(meta.page - 1) })}>Previous</Button>
			<Button variant="outline" size="sm" disabled={meta.page >= meta.total_pages} onclick={() => ongo({ page: String(meta.page + 1) })}>Next</Button>
		</span>
	</nav>
{/if}
