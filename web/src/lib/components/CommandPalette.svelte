<script lang="ts">
	import { goto } from '$app/navigation';
	import * as Command from '#lib/components/ui/command/index.js';
	import { search, type SearchHit } from '#lib/api/system.js';
	import { requestError } from '#lib/errors.js';
	import { navFor } from '#lib/nav.js';
	import type { Role } from '#lib/api/auth.js';

	const GROUPS: [string, string][] = [
		['site', 'Sites'],
		['database', 'Databases'],
		['db_user', 'Database users'],
		['backup_job', 'Backup jobs']
	];
	const QUICK_ACTIONS = [
		{ label: 'Add site', href: '/sites' },
		{ label: 'Manage PHP & extensions', href: '/php' },
		{ label: 'Test nginx / service config', href: '/services' },
		{ label: 'Run backup', href: '/backups' },
		{ label: 'Inspect logs', href: '/logs' },
		{ label: 'Security & 2FA', href: '/security' }
	];
	const DEBOUNCE_MS = 200;
	const MIN_Q = 2;

	let { open = $bindable(false), role }: { open: boolean; role?: Role } = $props();
	let query = $state('');
	let hits = $state<SearchHit[]>([]);
	let loading = $state(false);
	let error = $state('');
	let seq = 0; // responses for an older query are dropped

	const term = $derived(query.trim());
	const searching = $derived(term.length >= MIN_Q);
	const pages = $derived(navFor(role).flatMap((g) => g.items).filter((n) => n.label.toLowerCase().includes(term.toLowerCase())));
	const actions = $derived(QUICK_ACTIONS.filter((a) => a.label.toLowerCase().includes(term.toLowerCase())));
	const grouped = $derived(GROUPS.map(([type, label]) => ({ label, items: hits.filter((h) => h.type === type) })).filter((g) => g.items.length > 0));

	$effect(() => {
		const q = term;
		const mine = ++seq;
		hits = [];
		error = '';
		loading = false;
		if (q.length < MIN_Q) return;
		loading = true;
		const timer = setTimeout(async () => {
			try {
				const r = await search(q);
				if (mine !== seq) return;
				hits = r;
			} catch (e) {
				if (mine !== seq) return;
				error = requestError(e);
			} finally {
				if (mine === seq) loading = false;
			}
		}, DEBOUNCE_MS);
		return () => clearTimeout(timer);
	});

	$effect(() => {
		if (!open) query = '';
	});

	function go(href: string) {
		open = false;
		goto(href);
	}

	function onkeydown(e: KeyboardEvent) {
		if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
			e.preventDefault();
			open = !open;
		}
	}
</script>

<svelte:window {onkeydown} />

<Command.Dialog bind:open shouldFilter={false}>
	<Command.Input placeholder="Search sites, databases, or go to..." bind:value={query} />
	<Command.List>
		{#each grouped as g (g.label)}
			<Command.Group heading={g.label}>
				{#each g.items as h (h.type + h.id)}
					<Command.Item value="{h.type}-{h.id}" onSelect={() => go(h.href)}>
						<span class="truncate">{h.title}</span>
						<span class="ml-auto truncate text-xs text-muted-foreground">{h.subtitle}</span>
					</Command.Item>
				{/each}
			</Command.Group>
		{/each}
		{#if searching && (loading || error || (grouped.length === 0 && pages.length === 0 && actions.length === 0))}
			<div class="py-4 text-center text-sm text-muted-foreground" role="status">
				{#if error}<span class="text-destructive">{error}</span>
				{:else if loading}Searching…
				{:else}No results.{/if}
			</div>
		{/if}
		{#if actions.length > 0}
			<Command.Group heading="Quick actions">
				{#each actions as action (action.label)}
					<Command.Item value="action-{action.label}" onSelect={() => go(action.href)}>{action.label}</Command.Item>
				{/each}
			</Command.Group>
		{/if}
		{#if pages.length > 0}
			<Command.Group heading="Go to">
				{#each pages as item (item.href)}
					<Command.Item value="page-{item.href}" onSelect={() => go(item.href)}>{item.label}</Command.Item>
				{/each}
			</Command.Group>
		{/if}
		{#if !searching && pages.length === 0 && actions.length === 0}
			<div class="py-4 text-center text-sm text-muted-foreground">No results.</div>
		{/if}
	</Command.List>
</Command.Dialog>
