<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { ExternalLink, Save, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Field as UIField, FieldContent, FieldDescription, FieldLabel } from '#lib/components/ui/field/index.js';
	import Field from '#lib/components/Field.svelte';
	import type { SiteRules } from '#lib/api/rules.js';
	import { generalSchema, siteBody, siteFormError } from '#lib/schemas/sites.js';
	import { siteURL, updateSite, type Site } from '#lib/api/sites.js';
	import { enableWWWMessage } from '#lib/www.js';
	import { toast } from '#lib/toast.js';

	let { site, rules, saved, ondelete }: { site: Site; rules: SiteRules; saved: () => Promise<void>; ondelete: () => void } = $props();
	let formError = $state('');

	// Initial values only: the parent remounts this tab when the site changes.
	// svelte-ignore state_referenced_locally
	const schema = generalSchema(rules);
	// svelte-ignore state_referenced_locally
	const { form, errors, enhance, submitting } = superForm(defaults({ status: site.status, root: site.root, monitor: site.monitor, monitor_path: site.monitor_path }, zod4(schema)), {
		SPA: true,
		validators: zod4Client(schema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			if (!form.valid) return;
			const reenabling = site.status !== 'active' && form.data.status === 'active';
			let wwwMessage = '';
			try {
				const next = await updateSite(site.id, siteBody(site, { status: form.data.status, root: form.data.root, monitor: form.data.monitor, monitor_path: form.data.monitor_path || '/' }));
				if (reenabling) wwwMessage = enableWWWMessage(next);
			} catch (e) {
				formError = siteFormError(form, e);
				return;
			}
			await saved();
			if (wwwMessage) toast.info(wwwMessage);
		}
	});
</script>

<form method="POST" use:enhance novalidate class="grid gap-4 xl:grid-cols-2">
	<Field id="g-domain" label="Domain" hint="The domain cannot be changed.">
		<div class="flex gap-2">
			<Input id="g-domain" value={site.domain} readonly aria-describedby="g-domain-hint" />
			<a href={siteURL(site)} target="_blank" rel="noopener noreferrer"
				class="inline-flex shrink-0 items-center gap-1.5 border px-3 text-xs font-medium uppercase tracking-[0.14em] hover:bg-accent">
				<ExternalLink class="size-3.5" aria-hidden="true" />Open
			</a>
		</div>
	</Field>
	<div class="grid gap-4 sm:grid-cols-2">
		<Field id="g-user" label="System user">
			<Input id="g-user" value={site.user} readonly />
		</Field>
		<Field id="g-dir" label="Site folder">
			<Input id="g-dir" value={site.dir} readonly />
		</Field>
	</div>
	<Field id="g-status" label="Status" error={$errors.status} hint="Disabling a site removes its vhost and PHP pool but keeps the site and its files.">
		<NativeSelect id="g-status" class="w-full" bind:value={$form.status} aria-describedby="g-status-hint{$errors.status ? ' g-status-err' : ''}">
			<option value="active">Active</option>
			<option value="disabled">Disabled</option>
		</NativeSelect>
	</Field>
	<Field id="g-root" label="Document root folder" error={$errors.root} hint="Currently serving {site.doc_root}. Relative to the site folder; blank serves the site folder itself.">
		<Input id="g-root" bind:value={$form.root} autocomplete="off" spellcheck="false" aria-invalid={$errors.root ? 'true' : undefined} aria-describedby="g-root-hint{$errors.root ? ' g-root-err' : ''}" />
	</Field>
	<UIField orientation="horizontal" class="gap-2">
		<Checkbox id="g-monitor" bind:checked={$form.monitor} aria-describedby="g-monitor-hint" />
		<FieldContent class="gap-1">
			<FieldLabel for="g-monitor" class="font-normal">Monitor uptime</FieldLabel>
			<FieldDescription id="g-monitor-hint" class="text-xs">The panel requests this site's own domain every minute and raises an incident on connection or TLS errors and 5xx answers. <a href="/monitoring">Monitoring</a></FieldDescription>
		</FieldContent>
	</UIField>
	{#if $form.monitor}
		<Field id="g-mpath" label="Probe path" error={$errors.monitor_path} hint="Path and optional query, e.g. /health. Redirects within the site are followed; anything below 500 counts as up.">
			<Input id="g-mpath" bind:value={$form.monitor_path} autocomplete="off" spellcheck="false" aria-invalid={$errors.monitor_path ? 'true' : undefined} aria-describedby="g-mpath-hint{$errors.monitor_path ? ' g-mpath-err' : ''}" />
		</Field>
	{/if}
	{#if formError}<Alert.Root variant="destructive" class="xl:col-span-2">{formError}</Alert.Root>{/if}
	<div class="flex flex-wrap items-center justify-between gap-3 xl:col-span-2">
		<Button type="submit" disabled={$submitting} class="h-9 text-[11px] tracking-[0.14em] uppercase"><Save />Save</Button>
		<Button variant="outline" onclick={ondelete} class="h-9 text-[11px] tracking-[0.14em] text-destructive uppercase"><Trash2 />Delete site</Button>
	</div>
</form>
