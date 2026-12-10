<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { invalidateAll } from '$app/navigation';
	import { Save } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Field from '#lib/components/Field.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import { formError as mapFormError } from '#lib/errors.js';
	import { settingsSchema } from '#lib/schemas/monitoring.js';
	import { updateMonitoringSettings, type MonitorSettings } from '#lib/api/monitoring.js';

	let { settings }: { settings: MonitorSettings } = $props();
	let saved = $state(false);
	let formError = $state('');
	// Initial values only; a save re-reads the page data.
	// svelte-ignore state_referenced_locally
	const sf = superForm(defaults(settings, zod4(settingsSchema)), {
		SPA: true,
		validators: zod4Client(settingsSchema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			saved = false;
			if (!form.valid) return;
			try {
				await updateMonitoringSettings(form.data);
			} catch (e) {
				formError = mapFormError(form, e);
				return;
			}
			saved = true;
			await invalidateAll();
		}
	});
	const { form, errors, enhance, submitting } = sf;
</script>

<Panel title="Thresholds and timing">
	<form method="POST" use:enhance novalidate class="grid gap-4">
		<label class="flex items-center gap-2 text-sm"><Checkbox bind:checked={$form.enabled} />Run checks</label>
		<div class="grid items-start gap-4 sm:grid-cols-2 xl:grid-cols-3">
			<Field id="s-interval" label="Check interval (seconds)" error={$errors.interval_seconds} hint="30 to 3600.">
				<Input id="s-interval" type="number" bind:value={$form.interval_seconds} aria-invalid={$errors.interval_seconds ? 'true' : undefined} />
			</Field>
			<Field id="s-failures" label="Consecutive failures" error={$errors.failures} hint="Failed checks in a row before an incident opens. One success closes it.">
				<Input id="s-failures" type="number" bind:value={$form.failures} aria-invalid={$errors.failures ? 'true' : undefined} />
			</Field>
			<Field id="s-disk" label="Disk usage alert (%)" error={$errors.disk_percent} hint="Usage of the sites volume at or above this fails.">
				<Input id="s-disk" type="number" bind:value={$form.disk_percent} aria-invalid={$errors.disk_percent ? 'true' : undefined} />
			</Field>
			<Field id="s-cert" label="Certificate expiry (days)" error={$errors.cert_days} hint="Certificates with this many days left or fewer fail.">
				<Input id="s-cert" type="number" bind:value={$form.cert_days} aria-invalid={$errors.cert_days ? 'true' : undefined} />
			</Field>
			<Field id="s-cool" label="Alert cooldown (minutes)" error={$errors.cooldown_minutes} hint="Minimum gap between alerts of one check. At most 20 alerts per hour overall.">
				<Input id="s-cool" type="number" bind:value={$form.cooldown_minutes} aria-invalid={$errors.cooldown_minutes ? 'true' : undefined} />
			</Field>
		</div>
		<p class="text-xs text-muted-foreground">Site probes are switched on per site under Sites, General.</p>
		{#if formError}<Alert.Root variant="destructive">{formError}</Alert.Root>{/if}
		<div class="flex items-center gap-3">
			<Button type="submit" disabled={$submitting} class="text-xs"><Save />{$submitting ? 'Saving…' : 'Save settings'}</Button>
			{#if saved}<span role="status" class="text-xs text-ok">Saved.</span>{/if}
		</div>
	</form>
</Panel>
