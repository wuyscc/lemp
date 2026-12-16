<script lang="ts">
	import { ShieldCheck } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import Field from '#lib/components/Field.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import SecurityTrial from '#lib/components/SecurityTrial.svelte';
	import { requestError } from '#lib/errors.js';
	import { getSSH, stageSSH, type SSHSettings, type SSHStatus } from '#lib/api/host-security.js';

	let { initial, editable }: { initial: SSHStatus; editable: boolean } = $props();
	let current = $derived(initial);
	let port = $derived<number | undefined>(current.port);
	let password = $derived(current.password);
	let interactive = $derived(current.interactive);
	let root = $derived(current.root_login);
	let tries = $derived<number | undefined>(current.max_tries);
	let grace = $derived<number | undefined>(current.grace);
	let busy = $state(false);
	let error = $state('');
	let checkedAccess = $state(false);
	const pending = $derived(current.pending);
	const disabled = $derived(!editable || !current.editable || busy || pending !== null);
	const changed = $derived(port !== current.port || password !== current.password || interactive !== current.interactive
		|| root !== current.root_login || tries !== current.max_tries || grace !== current.grace);

	async function refresh() { current = await getSSH(); }

	async function apply(event: SubmitEvent) {
		event.preventDefault();
		if (disabled || !changed || !checkedAccess || port == null || tries == null || grace == null) return;
		error = '';
		busy = true;
		try {
			const args: SSHSettings = { port, password, interactive, root_login: root, max_tries: tries, grace };
			const staged = await stageSSH(args);
			current = { ...current, pending: staged };
			checkedAccess = false;
			await refresh();
		} catch (err) {
			error = requestError(err);
			await refresh().catch(() => {});
		} finally {
			busy = false;
		}
	}
</script>

<div class="max-w-5xl">
	<Panel title="OpenSSH server">
		{#if !pending && current.last_change}
			<p class="mb-3 text-sm text-muted-foreground">
				{current.last_change.state === 'reverted' ? 'Previous settings restored' : 'Last change applied'}
				· {new Date(current.last_change.at).toLocaleString()}
			</p>
		{/if}
		{#if !current.installed}
			<p class="text-sm text-muted-foreground">OpenSSH server is unavailable on this host.</p>
		{:else if !current.available}
			<p class="text-sm text-muted-foreground">Meow could not read the effective OpenSSH configuration.</p>
		{:else}
			<form class="space-y-5" onsubmit={apply}>
				<dl class="grid gap-3 border-b pb-4 text-sm sm:grid-cols-3">
					<div><dt class="text-muted-foreground">Effective ports</dt><dd>{current.ports?.join(', ') || 'Unknown'}</dd></div>
					<div><dt class="text-muted-foreground">Activation</dt><dd>{current.service || 'Unknown'}</dd></div>
					<div><dt class="text-muted-foreground">Public-key authentication</dt><dd>{current.public_key ? 'Enabled' : 'Disabled'}</dd></div>
				</dl>
				{#if pending}
					{#key pending.id}<SecurityTrial change={pending} {editable} {refresh} />{/key}
				{:else if !current.editable}
					<p class="text-sm text-muted-foreground">This SSH configuration must be managed directly on the server.</p>
				{/if}
				<fieldset class="grid gap-3 sm:grid-cols-3">
					<legend class="mb-3 text-sm font-semibold">Connection</legend>
					<Field id="ssh-port" label="SSH port">
						<Input id="ssh-port" type="number" min="1" max="65535" step="1" required bind:value={port} {disabled} />
					</Field>
					<Field id="ssh-tries" label="Max. authentication attempts">
						<Input id="ssh-tries" type="number" min="1" max="20" step="1" required bind:value={tries} {disabled} />
					</Field>
					<Field id="ssh-grace" label="Login grace period (seconds)">
						<Input id="ssh-grace" type="number" min="5" max="600" step="1" required bind:value={grace} {disabled} />
					</Field>
				</fieldset>
				<fieldset class="grid gap-4 text-sm sm:grid-cols-2">
					<legend class="mb-3 text-sm font-semibold">Authentication</legend>
					<label for="ssh-password" class="flex items-center gap-2"><Checkbox id="ssh-password" bind:checked={password} {disabled} /> Password authentication</label>
					<label for="ssh-interactive" class="flex items-center gap-2"><Checkbox id="ssh-interactive" bind:checked={interactive} {disabled} /> Keyboard-interactive authentication</label>
					<Field id="ssh-root" label="Remote root login">
						<NativeSelect id="ssh-root" class="w-full" bind:value={root} {disabled}>
							<option value="no">Disabled</option>
							<option value="prohibit-password">Keys only</option>
							{#if current.root_login === 'yes'}<option value="yes">Existing policy allows passwords</option>{/if}
							{#if current.root_login === 'forced-commands-only'}<option value="forced-commands-only">Existing forced-command policy</option>{/if}
						</NativeSelect>
					</Field>
				</fieldset>
				{#if editable && current.editable && !pending}
					<div class="space-y-3 border-t pt-4">
						<p class="max-w-prose text-sm text-muted-foreground">
							Keep your current SSH connection open. Apply changes for five minutes, then confirm them after testing a new connection.
							{#if port !== current.port}Allow the new port through any firewall Meow does not manage, including your cloud firewall, before starting.{/if}
						</p>
						<label for="ssh-recovery" class="flex items-center gap-2 text-sm"><Checkbox id="ssh-recovery" bind:checked={checkedAccess} disabled={busy || !changed} /> I have a separate way to recover access</label>
						<div class="flex flex-wrap items-center gap-3">
							<Button type="submit" disabled={disabled || !changed || !checkedAccess || port == null || tries == null || grace == null}><ShieldCheck />{busy ? 'Applying…' : 'Start SSH trial'}</Button>
							{#if !changed}<span class="text-xs text-muted-foreground">Change a setting to start a trial.</span>{/if}
						</div>
					</div>
				{/if}
				{#if error}<p class="text-sm text-destructive" role="alert">{error}</p>{/if}
			</form>
		{/if}
	</Panel>
</div>
