<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Check, RefreshCw, Save } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Switch } from '#lib/components/ui/switch/index.js';
	import Field from '#lib/components/Field.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import { getDbLogging, setDbLogging, type DBLogging, type DBLoggingUpdate } from '#lib/api/databases.js';
	import type { User } from '#lib/api/auth.js';
	import { can } from '#lib/access.js';
	import { requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.js';

	let { initial, user }: { initial: DBLogging | null; user?: User | null } = $props();
	let current = $derived(initial);
	let slow = $derived(current?.slow_enabled ?? false);
	let seconds = $derived<number | undefined>(current?.slow_seconds ?? undefined);
	let binlog = $derived(current?.binlog_enabled ?? false);
	let days = $derived<number | undefined>(current?.binlog_expiration_seconds == null ? undefined : current.binlog_expiration_seconds / 86400);
	let pending = $state<DBLoggingUpdate | null>(null);
	let confirm = $state(false);
	let busy = $state(false);
	let error = $state('');
	const disabled = $derived(busy || !can(user, 'admin'));

	const slowChanged = $derived(current?.slow_seconds != null && seconds !== current.slow_seconds);
	const retentionChanged = $derived(current?.binlog_expiration_seconds != null && days !== current.binlog_expiration_seconds / 86400);
	const changed = $derived(slowChanged || retentionChanged || (current?.slow_enabled != null && slow !== current.slow_enabled)
		|| (current?.binlog_enabled != null && binlog !== current.binlog_enabled));
	const decreasesRetention = $derived(pending?.binlog_days != null && pending.binlog_days > 0 &&
		(current?.binlog_expiration_seconds === 0 || current?.binlog_auto_purge === false ||
			(current?.binlog_expiration_seconds ?? 0) > pending.binlog_days * 86400));

	async function reread() {
		busy = true;
		error = '';
		try {
			current = await getDbLogging();
		} catch (err) {
			error = requestError(err);
		} finally {
			busy = false;
		}
	}

	async function apply(update: DBLoggingUpdate) {
		if (disabled) return;
		busy = true;
		error = '';
		try {
			current = await setDbLogging(update);
			toast.success('Database logging settings saved');
		} catch (err) {
			error = requestError(err);
		} finally {
			busy = false;
			confirm = false;
			pending = null;
		}
	}

	function save(event: SubmitEvent) {
		event.preventDefault();
		if (disabled || !changed || !current) return;
		const update: DBLoggingUpdate = {};
		error = '';
		if (current.slow_enabled != null && current.slow_enabled !== slow) update.slow_enabled = slow;
		if (current.binlog_enabled != null && current.binlog_enabled !== binlog) update.binlog_enabled = binlog;
		if (slowChanged) {
			if (seconds == null || !Number.isFinite(seconds) || seconds < 0 || seconds > 3600) {
				error = 'Enter a slow query threshold between 0 and 3600 seconds.';
				return;
			}
			update.slow_seconds = seconds;
		}
		if (retentionChanged) {
			if (days == null || !Number.isInteger(days) || days < 0 || days > 99) {
				error = 'Enter a retention period between 0 and 99 whole days.';
				return;
			}
			update.binlog_days = days;
		}
		pending = update;
		if (update.binlog_enabled != null || decreasesRetention) confirm = true;
		else void apply(update);
	}
</script>

<Panel title="Database logging">
	{#if current}
		<form onsubmit={save} novalidate class="grid gap-5">
			<div class="grid gap-5 lg:grid-cols-2">
				<div class="grid content-start gap-3">
					<div class="flex items-center gap-2">
						<Switch id="slow-log" bind:checked={slow} disabled={disabled || current.slow_enabled == null} />
						<label for="slow-log" class="text-sm font-medium">Slow query log</label>
					</div>
					{#if current.slow_enabled == null}<p class="text-xs text-muted-foreground">Unavailable on this server.</p>{/if}
					<Field id="slow-seconds" label="Query threshold in seconds" hint="New database sessions use the updated threshold.">
						<Input id="slow-seconds" type="number" min="0" max="3600" step="any" bind:value={seconds} disabled={disabled || current.slow_seconds == null} aria-describedby="slow-seconds-hint" />
					</Field>
				</div>
				<div class="grid content-start gap-3">
					<div class="flex items-center gap-2">
						<Switch id="binlog" bind:checked={binlog} disabled={disabled || current.binlog_enabled == null} />
						<label for="binlog" class="text-sm font-medium">Binary log</label>
					</div>
					{#if current.binlog_enabled == null}<p class="text-xs text-muted-foreground">Unavailable on this server.</p>{/if}
					<Field id="binlog-days" label="Retention in days" hint="Enter whole days. Zero disables automatic expiry.">
						<Input id="binlog-days" type="number" min="0" max="99" step="1" bind:value={days} disabled={disabled || current.binlog_expiration_seconds == null} aria-describedby="binlog-days-hint" />
					</Field>
					{#if current.binlog_auto_purge === false}<p class="text-xs text-muted-foreground">Automatic expiry is currently off.</p>{/if}
				</div>
			</div>
			{#if can(user, 'admin')}
				<div class="flex justify-end border-t pt-4"><Button type="submit" disabled={disabled || !changed}><Save />{busy ? 'Saving…' : 'Save logging settings'}</Button></div>
			{/if}
		</form>
	{:else}
		<div class="flex flex-wrap items-center justify-between gap-3">
			<p class="text-xs text-muted-foreground">The database server’s logging settings are unavailable.</p>
			<Button variant="outline" size="sm" onclick={reread} disabled={busy}><RefreshCw />{busy ? 'Reading…' : 'Try again'}</Button>
		</div>
	{/if}
	{#if error}<Alert.Root variant="destructive" class="mt-3">{error}</Alert.Root>{/if}
</Panel>

<Modal bind:open={confirm} title="Apply database logging changes?" {busy}>
	<div class="grid gap-2 text-sm">
		{#if pending?.binlog_enabled != null}
			<p>The database server will restart. Existing connections will be interrupted.</p>
			{#if !pending.binlog_enabled}<p>Turning off the binary log stops recording changes for replication and point-in-time recovery.</p>{/if}
		{/if}
		{#if decreasesRetention}<p>Older binary logs may be purged, shortening the recovery window and affecting replicas that still need them.</p>{/if}
	</div>
	{#snippet footer()}
		<Button variant="outline" disabled={busy} onclick={() => (confirm = false)}>Cancel</Button>
		<Button disabled={busy} onclick={() => { if (pending) void apply(pending); }}><Check />{busy ? 'Applying…' : 'Apply changes'}</Button>
	{/snippet}
</Modal>
