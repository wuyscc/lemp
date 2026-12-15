<script lang="ts">
	import { Popover } from 'bits-ui';
	import { ArrowUpCircle, ChevronDown, RefreshCw } from '@lucide/svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import CopyCommand from '#lib/components/CopyCommand.svelte';
	import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
	import Markdown from '#lib/components/Markdown.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import { can } from '#lib/access.js';
	import type { User } from '#lib/api/auth.js';
	import { relativeTime } from '#lib/package-updates.js';
	import { serverNow, updateCommand } from '#lib/release-status.js';
	import { createReleaseStatusController } from '#lib/release-status.svelte.js';

	let { user }: { user?: User | null } = $props();
	const canUpdate = $derived(can(user, 'admin'));
	const ctrl = createReleaseStatusController();
	const updateTarget = $derived(ctrl.notesData?.version || ctrl.release?.latest || 'latest');
	const updateTitle = $derived.by(() => {
		switch (ctrl.updatePhase) {
			case 'restarting': return `Updating meow to ${updateTarget}…`;
			case 'failed':
			case 'timeout': return `Meow update to ${updateTarget}`;
			default: return `Update meow to ${updateTarget}?`;
		}
	});
</script>

<Popover.Root bind:open={ctrl.open}>
	<Popover.Trigger aria-label={`Meow release status ${ctrl.release?.current ?? ''}${ctrl.release?.status === 'update_available' ? ', update available' : ''}`}
		class="inline-flex min-h-9 min-w-0 items-center gap-1 px-1 text-xs text-muted-foreground hover:bg-accent focus-visible:outline-2 focus-visible:outline-ring sm:gap-1.5 sm:px-2">
		<span class="truncate font-mono">{ctrl.release?.current ?? 'Version'}</span>
		<ChevronDown class="size-3 shrink-0" aria-hidden="true" />
		{#if ctrl.release?.status === 'update_available'}
			<span class="shrink-0 whitespace-nowrap border border-primary/40 bg-primary/10 px-1 py-0.5 text-primary">
				<span class="sm:hidden">Update</span><span class="hidden sm:inline">Update available</span>
			</span>
		{/if}
	</Popover.Trigger>
	<Popover.Portal>
		<Popover.Content align="start" sideOffset={8} aria-label="Meow release status"
			class="z-50 grid w-80 min-w-64 max-w-[calc(100vw-1rem)] gap-3 border bg-popover p-4 text-sm text-popover-foreground shadow-md">
			<div class="grid gap-1">
				<p aria-live="polite" class="flex items-center gap-2 font-medium {ctrl.headline.tone === 'update' ? 'text-primary' : ctrl.headline.tone === 'error' ? 'text-destructive' : ''}">
					<span class="size-2 shrink-0 {ctrl.headline.tone === 'ok' ? 'bg-ok' : ctrl.headline.tone === 'update' ? 'bg-primary' : ctrl.headline.tone === 'error' ? 'bg-destructive' : 'bg-muted-foreground'}" aria-hidden="true"></span>
					{ctrl.headline.text}
				</p>
				<p class="font-mono text-xs text-muted-foreground">{ctrl.release?.current ?? (ctrl.loading ? 'Loading…' : 'Version unavailable')}</p>
				<p class="whitespace-nowrap text-xs text-muted-foreground">
					{#if ctrl.release?.checked_at}Checked <time datetime={ctrl.release.checked_at} title={new Date(ctrl.release.checked_at).toLocaleString()}>{relativeTime(ctrl.release.checked_at, serverNow(ctrl.release.server_time, ctrl.receivedAt, ctrl.now))}</time>{:else}Not checked yet{/if}
				</p>
			</div>
			{#if ctrl.release?.status === 'update_available'}
				<div class="grid gap-2">
					{#if canUpdate}
						<Button class="w-full" onclick={ctrl.openUpdateModal}>
							<ArrowUpCircle />Update to {ctrl.release.latest ?? 'latest'}
						</Button>
					{/if}
					<CopyCommand command={updateCommand} label="Copy update command" />
					{#if ctrl.release.release_url}<a class="text-xs text-primary underline underline-offset-4" href={ctrl.release.release_url} target="_blank" rel="noreferrer">Release notes</a>{/if}
				</div>
			{/if}
			<Button variant="outline" class="w-full" disabled={ctrl.loading || ctrl.checking} onclick={() => ctrl.check('force')}>
				<RefreshCw class={ctrl.checking ? 'motion-safe:animate-spin' : undefined} />{ctrl.checking ? 'Checking…' : 'Check for updates'}
			</Button>
		</Popover.Content>
	</Popover.Portal>
</Popover.Root>

<Modal
	bind:open={() => ctrl.updateOpen, (v) => ctrl.setUpdateOpen(v)}
	title={updateTitle}
	busy={ctrl.updating}
>
	{#if ctrl.updatePhase === 'confirm'}
		<div class="grid gap-4 text-sm">
			<p class="text-xs text-muted-foreground">
				Current: <span class="font-mono text-foreground">{ctrl.release?.current}</span> → Target: <span class="font-mono text-primary">{updateTarget}</span>
			</p>

			<div class="grid gap-1.5">
				<div class="flex items-center justify-between gap-2">
					<span class="text-xs font-medium text-muted-foreground">Release notes</span>
					{#if ctrl.notesData?.release_url}
						<a class="text-xs text-primary underline underline-offset-4" href={ctrl.notesData.release_url} target="_blank" rel="noreferrer">View on GitHub</a>
					{/if}
				</div>
				{#if ctrl.notesLoading}
					<LoadingPlaceholder label="Loading release notes" kind="form" />
				{:else if ctrl.notesData?.notes_unavailable || !ctrl.notesData?.notes}
					<Alert.Root variant="notice">
						<p class="text-xs">Release notes are unavailable here.</p>
					</Alert.Root>
				{:else}
					<div class="max-h-64 overflow-auto border bg-background p-3">
						<Markdown source={ctrl.notesData.notes} />
					</div>
				{/if}
			</div>

			{#if !ctrl.notesLoading && !ctrl.notesData?.sha256}
				<Alert.Root variant="notice">
					<p class="text-xs">The release checksum is unavailable. Reopen this dialog to try again.</p>
				</Alert.Root>
			{/if}

			<Alert.Root variant="notice">
				<p class="text-xs">The panel and helper services restart briefly during the update. This page will reconnect automatically once the new version is running.</p>
			</Alert.Root>

			{#if ctrl.updateError}<Alert.Root variant="destructive">{ctrl.updateError}</Alert.Root>{/if}
		</div>
	{:else if ctrl.updatePhase === 'restarting'}
		<div class="grid gap-3 text-sm" role="status">
			<p>Installing <span class="font-mono">{ctrl.notesData?.version}</span> and restarting the panel…</p>
			{#if ctrl.updateUnit}
				<p class="text-xs text-muted-foreground">Systemd unit: <code class="text-foreground">{ctrl.updateUnit}</code></p>
			{/if}
			<p class="text-xs text-muted-foreground">Waiting for this update to finish.</p>
		</div>
	{:else}
		<div class="grid gap-3 text-sm">
			<Alert.Root variant="destructive">
				<p class="text-xs">{ctrl.updatePhase === 'timeout' ? 'The panel has yet to report an update result.' : ctrl.updateError}</p>
			</Alert.Root>
			{#if ctrl.updateUnit}
				<p class="text-xs text-muted-foreground">Check the update log on the server: <code>journalctl -u {ctrl.updateUnit}</code> or <code>/var/log/meow-lemp/cli</code>.</p>
			{/if}
		</div>
	{/if}

	{#snippet footer()}
		{#if ctrl.updatePhase === 'confirm'}
			<Button variant="outline" size="sm" disabled={ctrl.updating} onclick={() => ctrl.setUpdateOpen(false)}>Cancel</Button>
			<Button size="sm" disabled={ctrl.updating || ctrl.notesLoading || !ctrl.notesData?.sha256} onclick={ctrl.confirmUpdate}>
				<ArrowUpCircle />{ctrl.updating ? 'Starting…' : 'Confirm and update'}
			</Button>
		{:else if ctrl.updatePhase === 'timeout' || ctrl.updatePhase === 'failed'}
			<Button variant="outline" size="sm" onclick={() => window.location.reload()}>Reload page</Button>
			<Button size="sm" onclick={() => ctrl.setUpdateOpen(false)}>Close</Button>
		{/if}
	{/snippet}
</Modal>
