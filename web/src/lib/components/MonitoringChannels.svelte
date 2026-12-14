<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { setError } from 'sveltekit-superforms';
	import { panelForm } from '#lib/panel-form.svelte.js';
	import { Pencil, Plus, Send, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import { requestError } from '#lib/errors.js';
	import { runAction } from '#lib/run-action.js';
	import type { SiteRules } from '#lib/api/rules.js';
	import { channelBody, channelSchema, type ChannelForm } from '#lib/schemas/monitoring.js';
	import {
		CHANNEL_LABEL,
		createChannel,
		deleteChannel,
		testChannel,
		testErrorText,
		updateChannel,
		type Channel,
		type ChannelType
	} from '#lib/api/monitoring.js';
	import { btn } from '#lib/table-classes.js';

	let { channels, siteRules }: { channels: Channel[]; siteRules: SiteRules } = $props();

	let open = $state(false);
	let editing = $state<Channel | null>(null);

	const initial: ChannelForm = {
		name: '', type: 'webhook', enabled: true, host: '', port: 587, security: 'starttls', username: '', password: '', from: '', to: '',
		chat_id: '', bot_token: '', url: '', signing_secret: '', allow_insecure: false
	};

	/** The API reports config.<field> / secrets.<field>; the form is flat. */
	const stripPrefix = (f: string) => f.replace(/^(config|secrets)\./, '');

	const secretField = (t: ChannelType) => (t === 'telegram' ? 'bot_token' : t === 'webhook' ? 'url' : null);

	// svelte-ignore state_referenced_locally
	const schema = channelSchema(siteRules);
	const cf = panelForm(schema, {
		initial,
		rename: stripPrefix,
		beforeSubmit(d, form) {
			// Secrets are write-only: required for a new channel, optional (keep) when editing the same type.
			const need = secretField(d.type);
			if (need && !d[need] && !(editing && editing.type === d.type)) {
				setError(form, need, 'is required');
				return false;
			}
			if (d.type === 'email' && d.username && !d.password && !(editing && editing.type === 'email' && editing.secrets_set.password)) {
				setError(form, 'password', 'is required with a username');
				return false;
			}
		},
		submit: (d) => (editing ? updateChannel(editing.id, channelBody(d)) : createChannel(channelBody(d))),
		onSuccess() {
			open = false;
		}
	});
	const { form, errors, enhance, submitting, reset } = cf;

	function openChannel(c: Channel | null) {
		editing = c;
		const k = c?.config;
		reset({
			data: c
				? { ...initial, name: c.name, type: c.type, enabled: c.enabled, host: k?.host ?? '', port: k?.port || 587, security: k?.security ?? 'starttls',
						username: k?.username ?? '', from: k?.from ?? '', to: k?.to ?? '', chat_id: k?.chat_id ?? '', allow_insecure: k?.allow_insecure ?? false }
				: { ...initial }
		});
		open = true;
	}

	const keeping = $derived(editing !== null && editing.type === $form.type);
	const hint = (set: boolean | undefined) => (keeping && set ? 'A value is stored. Leave empty to keep it.' : 'Stored sealed on the server and never shown again.');

	// ---- test ----
	let result = $state<{ id: number; ok: boolean; text: string } | null>(null);
	let testing = $state<number | null>(null);
	async function test(c: Channel) {
		result = null;
		testing = c.id;
		try {
			const r = await testChannel(c.id);
			result = { id: c.id, ok: r.ok, text: r.ok ? 'Test notification sent.' : testErrorText(r.error) };
		} catch (e) {
			result = { id: c.id, ok: false, text: requestError(e) };
		} finally {
			testing = null;
		}
	}

	// ---- delete ----
	let toDelete = $state<Channel | null>(null);
	let busy = $state(false);
	let delError = $state('');
	async function del() {
		if (!toDelete) return;
		const id = toDelete.id;
		delError = '';
		await runAction(() => deleteChannel(id), {
			busy: (b) => (busy = b),
			onError: (m) => (delError = m),
			onSuccess: () => (toDelete = null)
		});
	}

	const where = (c: Channel) => (c.type === 'email' ? `${c.config.to} via ${c.config.host}:${c.config.port}` : c.type === 'telegram' ? `chat ${c.config.chat_id}` : 'URL stored');
</script>

{#if channels.length === 0}
	<EmptyState title="No notification channels yet" description="Incidents are recorded here but nobody is told until you add a channel.">
		{#snippet actions()}<Button onclick={() => openChannel(null)}><Plus />Add channel</Button>{/snippet}
	</EmptyState>
{:else}
	<div class="flex justify-end pb-3"><Button onclick={() => openChannel(null)} class="h-9 {btn}"><Plus />Add channel</Button></div>
	{#snippet channelNameCell(c: Channel)}
		{c.name}
		{#if result?.id === c.id}<span class="block text-xs font-normal {result.ok ? 'text-ok' : 'text-destructive'}" role="status">{result.text}</span>{/if}
	{/snippet}
	{#snippet channelTypeCell(c: Channel)}
		<Chip>{CHANNEL_LABEL[c.type]}</Chip>
	{/snippet}
	{#snippet channelStateCell(c: Channel)}
		<Chip variant={c.enabled ? 'ok' : 'muted'}>{c.enabled ? 'Enabled' : 'Disabled'}</Chip>
	{/snippet}
	{#snippet channelActionsCell(c: Channel)}
		<span class="inline-flex gap-1">
			<Button variant="outline" size="icon-sm" disabled={testing === c.id} aria-label="Send test to {c.name}" onclick={() => test(c)}><Send /></Button>
			<Button variant="outline" size="icon-sm" aria-label="Edit channel {c.name}" onclick={() => openChannel(c)}><Pencil /></Button>
			<Button variant="outline" size="icon-sm" aria-label="Delete channel {c.name}" onclick={() => { delError = ''; toDelete = c; }}><Trash2 /></Button>
		</span>
	{/snippet}
	{@const channelColumns: ColumnDef<Channel, unknown>[] = [
		{ id: 'name', header: 'Name', meta: { cellClass: 'font-medium' }, cell: ({ row }) => renderSnippet(channelNameCell, row.original) },
		{ id: 'type', header: 'Type', cell: ({ row }) => renderSnippet(channelTypeCell, row.original) },
		{ id: 'destination', header: 'Destination', meta: { cellClass: 'text-xs break-all' }, accessorFn: (row) => where(row) },
		{ id: 'state', header: 'State', cell: ({ row }) => renderSnippet(channelStateCell, row.original) },
		{ id: 'actions', header: 'Actions', meta: { srOnlyHeader: true, cellClass: 'text-right max-md:px-0 max-md:py-1 max-md:text-left' }, cell: ({ row }) => renderSnippet(channelActionsCell, row.original) }
	]}
	<DataTable data={channels} columns={channelColumns} getRowId={(c) => String(c.id)} />
{/if}

<Modal bind:open title={editing ? `Edit channel · ${editing.name}` : 'Add channel'}>
	<form method="POST" use:enhance novalidate class="grid gap-4">
		<Field id="ch-name" label="Name" error={$errors.name}>
			<Input id="ch-name" bind:value={$form.name} autocomplete="off" aria-invalid={$errors.name ? 'true' : undefined} />
		</Field>
		<Field id="ch-type" label="Type" error={$errors.type}>
			<NativeSelect id="ch-type" class="w-full" bind:value={$form.type}>
				{#each Object.entries(CHANNEL_LABEL) as [v, l]}<option value={v as ChannelType}>{l}</option>{/each}
			</NativeSelect>
		</Field>

		{#if $form.type === 'email'}
			<div class="grid grid-cols-[1fr_6rem] gap-4">
				<Field id="ch-host" label="SMTP host" error={$errors.host}>
					<Input id="ch-host" bind:value={$form.host} spellcheck="false" autocomplete="off" placeholder="smtp.example.com" aria-invalid={$errors.host ? 'true' : undefined} />
				</Field>
				<Field id="ch-port" label="Port" error={$errors.port}>
					<Input id="ch-port" type="number" min="1" max="65535" bind:value={$form.port} aria-invalid={$errors.port ? 'true' : undefined} />
				</Field>
			</div>
			<Field id="ch-sec" label="Encryption" hint="The server certificate is always verified.">
				<NativeSelect id="ch-sec" class="w-full" bind:value={$form.security}>
					<option value="starttls">STARTTLS (usually port 587)</option>
					<option value="tls">Implicit TLS (usually port 465)</option>
				</NativeSelect>
			</Field>
			<div class="grid grid-cols-2 gap-4">
				<Field id="ch-user" label="Username" error={$errors.username} hint="Optional.">
					<Input id="ch-user" bind:value={$form.username} spellcheck="false" autocomplete="off" aria-invalid={$errors.username ? 'true' : undefined} />
				</Field>
				<Field id="ch-pw" label="Password" error={$errors.password} hint={hint(editing?.secrets_set.password)}>
					<Input id="ch-pw" type="password" bind:value={$form.password} autocomplete="new-password" aria-invalid={$errors.password ? 'true' : undefined} />
				</Field>
			</div>
			<div class="grid grid-cols-2 gap-4">
				<Field id="ch-from" label="From" error={$errors.from}>
					<Input id="ch-from" type="email" bind:value={$form.from} spellcheck="false" autocomplete="off" aria-invalid={$errors.from ? 'true' : undefined} />
				</Field>
				<Field id="ch-to" label="To" error={$errors.to}>
					<Input id="ch-to" type="email" bind:value={$form.to} spellcheck="false" autocomplete="off" aria-invalid={$errors.to ? 'true' : undefined} />
				</Field>
			</div>
		{:else if $form.type === 'telegram'}
			<Field id="ch-token" label="Bot token" error={$errors.bot_token} hint={hint(editing?.secrets_set.bot_token)}>
				<Input id="ch-token" type="password" bind:value={$form.bot_token} autocomplete="new-password" aria-invalid={$errors.bot_token ? 'true' : undefined} />
			</Field>
			<Field id="ch-chat" label="Chat ID" error={$errors.chat_id} hint="A numeric chat id (negative for groups) or @channelname.">
				<Input id="ch-chat" bind:value={$form.chat_id} spellcheck="false" autocomplete="off" aria-invalid={$errors.chat_id ? 'true' : undefined} />
			</Field>
		{:else}
			<Field id="ch-url" label="Webhook URL" error={$errors.url} hint={hint(editing?.secrets_set.url)}>
				<Input id="ch-url" type="password" bind:value={$form.url} autocomplete="new-password" placeholder="https://" aria-invalid={$errors.url ? 'true' : undefined} />
			</Field>
			<Field id="ch-sign" label="Signing secret" error={$errors.signing_secret} hint="Optional. Requests then carry an X-Signature-256 header: HMAC-SHA256 of the body. {keeping && editing?.secrets_set.signing_secret ? 'A value is stored; leave empty to keep it.' : ''}">
				<Input id="ch-sign" type="password" bind:value={$form.signing_secret} autocomplete="new-password" aria-invalid={$errors.signing_secret ? 'true' : undefined} />
			</Field>
			<label class="flex items-center gap-2 text-sm"><Checkbox bind:checked={$form.allow_insecure} />Allow insecure http (localhost only)</label>
			<p class="-mt-2 text-xs text-muted-foreground">Body: <code>{'{event, check, status, message, ts}'}</code>. Redirects are not followed.</p>
		{/if}

		<label class="flex items-center gap-2 text-sm"><Checkbox bind:checked={$form.enabled} />Enabled</label>
		{#if cf.error}<Alert.Root variant="destructive">{cf.error}</Alert.Root>{/if}
		<div class="flex flex-wrap justify-end gap-2">
			<Button variant="outline" onclick={() => (open = false)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$submitting} class={btn}>{editing ? 'Save channel' : 'Add channel'}</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => toDelete !== null, (v) => { if (!v) toDelete = null; }} title="Delete channel">
	<div class="grid gap-4">
		<p class="text-sm">Delete the channel <strong>{toDelete?.name}</strong>? Its stored secrets are removed.</p>
		{#if delError}<Alert.Root variant="destructive">{delError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toDelete = null)} class={btn}>Cancel</Button>
			<Button disabled={busy} onclick={del} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Trash2 />Delete channel</Button>
		</div>
	</div>
</Modal>
