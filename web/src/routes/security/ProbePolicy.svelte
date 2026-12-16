<script lang="ts">
	import { Save } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import Field from '#lib/components/Field.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
	import { requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.js';
	import { setProbePolicy, type ProbePolicy } from '#lib/api/host-security.js';
	import {
		MAX_TRUSTED_PROXIES,
		PROXY_TEMPLATES,
		mergeTrustedProxies,
		parseTrustedProxies
	} from '#lib/proxy-templates.js';

	let { initial, editable, refresh }: { initial: ProbePolicy; editable: boolean; refresh: () => Promise<void> } = $props();
	let current = $derived(initial);
	let mode = $derived(current.mode);
	let extended = $derived(current.extended_signatures ?? false);
	let extendedAvailable = $derived(current.extended_available ?? true);
	const format = (value: string[] | null) => (value ?? []).join('\n');
	let trusted = $derived(format(current.trusted_proxies));
	let busy = $state(false);
	let error = $state('');
	const parsedTrusted = $derived(parseTrustedProxies(trusted));
	const changed = $derived(
		mode !== current.mode ||
			extended !== (current.extended_signatures ?? false) ||
			(mode === 'proxy' && parsedTrusted.join('\n') !== format(current.trusted_proxies))
	);

	function applyTemplate(entries: readonly string[]) {
		if (!editable || busy) return;
		trusted = mergeTrustedProxies(trusted, entries);
	}

	function clearTrusted() {
		if (!editable || busy) return;
		trusted = '';
	}

	async function save(event: SubmitEvent) {
		event.preventDefault();
		if (!editable || busy || !changed) return;
		busy = true;
		error = '';
		try {
			current = await setProbePolicy({
				mode,
				extended_signatures: extended,
				trusted_proxies: mode === 'proxy' ? parsedTrusted : []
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
			<NativeSelect id="probe-mode" class="w-full max-w-lg" bind:value={mode} disabled={!editable || busy}>
				<option value="direct">Direct connections</option>
				<option value="proxy">Behind a reverse proxy or CDN</option>
			</NativeSelect>
		</Field>
		<div class="space-y-1">
			<label for="probe-extended" class="flex items-center gap-2 text-sm">
				<Checkbox
					id="probe-extended"
					bind:checked={extended}
					disabled={!editable || busy || mode === 'proxy' || (!extendedAvailable && !extended)}
				/>
				Ban repeated requests for additional configuration files
			</label>
			{#if mode === 'direct' && !extendedAvailable}
				<p class="text-xs text-muted-foreground">
					Install the additional probe filter with <code>sudo meow security harden</code> before enabling this option.
				</p>
			{/if}
		</div>
		{#if mode === 'proxy'}
			{#if editable}
				<div class="space-y-1.5">
					<span class="block text-xs font-medium text-muted-foreground">Templates</span>
					<div class="flex flex-wrap items-center gap-1.5">
						{#each PROXY_TEMPLATES as tpl (tpl.id)}
							<Button
								type="button"
								variant="outline"
								size="sm"
								title={tpl.description}
								disabled={busy}
								onclick={() => applyTemplate(tpl.entries)}
							>
								+ {tpl.label}
							</Button>
						{/each}
						{#if parsedTrusted.length > 0}
							<Button type="button" variant="ghost" size="sm" disabled={busy} onclick={clearTrusted}>
								Clear
							</Button>
						{/if}
					</div>
				</div>
			{/if}
			<Field
				id="trusted-proxies"
				label="Trusted proxy addresses"
				hint={`Enter one IPv4 address, IPv6 address, or CIDR per line (${parsedTrusted.length} / ${MAX_TRUSTED_PROXIES}). Review provider IP lists periodically.`}
			>
				<Textarea id="trusted-proxies" rows={6} class="max-w-lg font-mono text-xs" bind:value={trusted} required disabled={!editable || busy} />
			</Field>
			<p class="text-sm text-muted-foreground">Use your proxy or CDN for client blocking. Meow disables its Nginx jails in this mode to avoid blocking proxy traffic at the origin.</p>
		{/if}
		{#if editable}<Button type="submit" disabled={busy || !changed}><Save />{busy ? 'Saving…' : 'Save probe protection'}</Button>{/if}
		{#if error}<p class="text-sm text-destructive" role="alert">{error}</p>{/if}
	</form>
</Panel>
