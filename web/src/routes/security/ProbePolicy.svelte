<script lang="ts">
	import { Button } from '#lib/components/ui/button/index.js';
	import Field from '#lib/components/Field.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
	import { requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.js';
	import { setProbePolicy, type ProbePolicy } from '#lib/api/host-security.js';

	let { initial, editable, refresh }: { initial: ProbePolicy; editable: boolean; refresh: () => Promise<void> } = $props();
	let current = $derived(initial);
	let mode = $derived(current.mode);
	let extended = $derived(current.extended_signatures ?? false);
	const format = (value: string[] | null) => (value ?? []).join('\n');
	let trusted = $derived(format(current.trusted_proxies));
	let busy = $state(false);
	let error = $state('');
	const changed = $derived(mode !== current.mode || extended !== (current.extended_signatures ?? false) ||
		(mode === 'proxy' && trusted.trim() !== format(current.trusted_proxies)));

	async function save(event: SubmitEvent) {
		event.preventDefault();
		if (!editable || busy || !changed) return;
		busy = true;
		error = '';
		try {
			current = await setProbePolicy({
				mode,
				extended_signatures: extended,
				trusted_proxies: mode === 'proxy' ? trusted.trim().split(/[,\s]+/).filter(Boolean) : []
			});
			toast.success('Probe protection saved');
			await refresh();
		} catch (err) {
			error = requestError(err);
		} finally {
			busy = false;
		}
	}
</script>

<Panel title="Passive probe protection">
	<form class="space-y-3" onsubmit={save}>
		<p class="text-sm text-muted-foreground">
			Meow matches inbound requests in Nginx logs and sends repeated high-confidence matches to the probe jail.
		</p>
		<Field id="probe-mode" label="How visitors reach Nginx">
			<select id="probe-mode" class="h-9 w-full max-w-lg rounded border bg-background px-2 text-sm" bind:value={mode} disabled={!editable || busy}>
				<option value="direct">Direct connections</option>
				<option value="proxy">Behind a reverse proxy or CDN</option>
			</select>
		</Field>
		<label class="flex items-center gap-2 text-sm">
			<input type="checkbox" bind:checked={extended} disabled={!editable || busy || mode === 'proxy'} />
			Ban repeated requests for additional configuration files
		</label>
		{#if mode === 'proxy'}
			<Field id="trusted-proxies" label="Trusted proxy addresses" hint="Enter one IPv4 address, IPv6 address, or CIDR per line.">
				<Textarea id="trusted-proxies" class="max-w-lg" bind:value={trusted} required disabled={!editable || busy} />
			</Field>
			<p class="text-sm text-muted-foreground">Use your proxy or CDN for client blocking. Meow disables its Nginx jails in this mode to avoid blocking proxy traffic at the origin.</p>
		{/if}
		{#if editable}<Button type="submit" disabled={busy || !changed}>{busy ? 'Saving…' : 'Save probe protection'}</Button>{/if}
		{#if error}<p class="text-sm text-destructive" role="alert">{error}</p>{/if}
	</form>
</Panel>
