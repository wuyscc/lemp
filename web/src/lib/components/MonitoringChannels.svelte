<script lang="ts">
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { Table } from '#lib/components/ui/table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { defaults, setError, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { invalidateAll } from '$app/navigation';
	import { Pencil, Plus, Send, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import { formError as mapFormError, requestError } from '#lib/errors.js';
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

	let { channels, siteRules }: { channels: Channel[]; siteRules: SiteRules } = $props();

	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
	const td = 'px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5';
	const alert = 'border border-destructive px-3 py-2 text-xs text-destructive';

	let open = $state(false);
	let editing = $state<Channel | null>(null);
	let formError = $state('');

	const initial: ChannelForm = {
		name: '', type: 'webhook', enabled: true, host: '', port: 587, security: 'starttls', username: '', password: '', from: '', to: '',
		chat_id: '', bot_token: '', url: '', signing_secret: '', allow_insecure: false
	};

	/** The API reports config.<field> / secrets.<field>; the form is flat. */
	const stripPrefix = (f: string) => f.replace(/^(config|secrets)\./, '');

	const secretField = (t: ChannelType) => (t === 'telegram' ? 'bot_token' : t === 'webhook' ? 'url' : null);

	// svelte-ignore state_referenced_locally
	const schema = channelSchema(siteRules);
	const cf = superForm(defaults(initial, zod4(schema)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(schema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			if (!form.valid) return;
			const d = form.data;
			// Secrets are write-only: required for a new channel, optional (keep) when editing the same type.
			const need = secretField(d.type);
			if (need && !d[need] && !(editing && editing.type === d.type)) {
				setError(form, need, 'is required');
				return;
			}
			if (d.type === 'email' && d.username && !d.password && !(editing && editing.type === 'email' && editing.secrets_set.password)) {
				setError(form, 'password', 'is required with a username');
				return;
			}
			try {
				if (editing) await updateChannel(editing.id, channelBody(d));
				else await createChannel(channelBody(d));
			} catch (e) {
				formError = mapFormError(form, e, { rename: stripPrefix });
				return;
			}
			open = false;
			await invalidateAll();
		}
	});
	const { form, errors, enhance, submitting, reset } = cf;

	function openChannel(c: Channel | null) {
		editing = c;
		formError = '';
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
		busy = true;
		delError = '';
		try {
			await deleteChannel(toDelete.id);
		} catch (e) {
			delError = requestError(e);
			return;
		} finally {
			busy = false;
		}
		toDelete = null;
		await invalidateAll();
	}

	const where = (c: Channel) => (c.type === 'email' ? `${c.config.to} via ${c.config.host}:${c.config.port}` : c.type === 'telegram' ? `chat ${c.config.chat_id}` : 'URL stored');
</script>

{#if channels.length === 0}
	<div class="border bg-card p-8 text-center">
		<p class="text-sm">No notification channels yet. Incidents are recorded here but nobody is told until you add one.</p>
		<Button onclick={() => openChannel(null)} class="mt-4 h-9 {btn}"><Plus />Add channel</Button>
	</div>
{:else}
	<div class="flex justify-end pb-3"><Button onclick={() => openChannel(null)} class="h-9 {btn}"><Plus />Add channel</Button></div>
	<div class="border bg-card">
		<Table class="w-full text-sm max-md:block">
			<thead class="border-b max-md:sr-only">
				<tr>
					<th scope="col" class={th}>Name</th>
					<th scope="col" class={th}>Type</th>
					<th scope="col" class={th}>Destination</th>
					<th scope="col" class={th}>State</th>
					<th scope="col" class={th}><span class="sr-only">Actions</span></th>
				</tr>
			</thead>
			<tbody class="max-md:block">
				{#each channels as c (c.id)}
					<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
						<td class="{td} font-medium">
							{c.name}
							{#if result?.id === c.id}<span class="block text-xs font-normal {result.ok ? 'text-ok' : 'text-destructive'}" role="status">{result.text}</span>{/if}
						</td>
						<td class={td}><Chip>{CHANNEL_LABEL[c.type]}</Chip></td>
						<td class="{td} text-xs break-all">{where(c)}</td>
						<td class={td}><Chip>{c.enabled ? 'Enabled' : 'Disabled'}</Chip></td>
						<td class="px-3 py-2 text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
							<span class="inline-flex gap-1">
								<Button variant="outline" size="icon-sm" disabled={testing === c.id} aria-label="Send test to {c.name}" onclick={() => test(c)}><Send /></Button>
								<Button variant="outline" size="icon-sm" aria-label="Edit channel {c.name}" onclick={() => openChannel(c)}><Pencil /></Button>
								<Button variant="outline" size="icon-sm" aria-label="Delete channel {c.name}" onclick={() => { delError = ''; toDelete = c; }}><Trash2 /></Button>
							</span>
						</td>
					</tr>
				{/each}
			</tbody>
		</Table>
	</div>
{/if}

<Modal bind:open title={editing ? `Edit channel · ${editing.name}` : 'Add channel'}>
	<form method="POST" use:enhance novalidate class="grid gap-4">
		<Field id="ch-name" label="Name" error={$errors.name}>
			<Input id="ch-name" bind:value={$form.name} autocomplete="off" aria-invalid={$errors.name ? 'true' : undefined} />
		</Field>
		<Field id="ch-type" label="Type" error={$errors.type}>
			<NativeSelect id="ch-type" class={sel} bind:value={$form.type}>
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
				<NativeSelect id="ch-sec" class={sel} bind:value={$form.security}>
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
		{#if formError}<p role="alert" class={alert}>{formError}</p>{/if}
		<div class="flex flex-wrap justify-end gap-2">
			<Button variant="outline" onclick={() => (open = false)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$submitting} class={btn}>{editing ? 'Save channel' : 'Add channel'}</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => toDelete !== null, (v) => { if (!v) toDelete = null; }} title="Delete channel">
	<div class="grid gap-4">
		<p class="text-sm">Delete the channel <strong>{toDelete?.name}</strong>? Its stored secrets are removed.</p>
		{#if delError}<p role="alert" class={alert}>{delError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toDelete = null)} class={btn}>Cancel</Button>
			<Button disabled={busy} onclick={del} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Trash2 />Delete channel</Button>
		</div>
	</div>
</Modal>
