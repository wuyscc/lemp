<script lang="ts">
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { Save, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Field from '#lib/components/Field.svelte';
	import type { SiteRules } from '#lib/api/rules.js';
	import { generalSchema, siteBody, siteFormError } from '#lib/schemas/sites.js';
	import { updateSite, type Site } from '#lib/api/sites.js';

	let { site, rules, saved, ondelete }: { site: Site; rules: SiteRules; saved: () => Promise<void>; ondelete: () => void } = $props();
	let formError = $state('');

	// Initial values only: the parent remounts this tab when the site changes.
	// svelte-ignore state_referenced_locally
	const schema = generalSchema(rules);
	// svelte-ignore state_referenced_locally
	const { form, errors, enhance, submitting } = superForm(defaults({ status: site.status, root: site.root, ssl: site.ssl, monitor: site.monitor, monitor_path: site.monitor_path }, zod4(schema)), {
		SPA: true,
		validators: zod4Client(schema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			if (!form.valid) return;
			try {
				await updateSite(site.id, siteBody(site, { status: form.data.status, root: form.data.root, ssl: form.data.ssl, monitor: form.data.monitor, monitor_path: form.data.monitor_path || '/' }));
			} catch (e) {
				formError = siteFormError(form, e);
				return;
			}
			await saved();
		}
	});
	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
</script>

<form method="POST" use:enhance novalidate class="grid gap-4">
	<Field id="g-domain" label="Domain" hint="The domain cannot be changed.">
		<Input id="g-domain" value={site.domain} readonly aria-describedby="g-domain-hint" />
	</Field>
	<Field id="g-status" label="Status" error={$errors.status} hint="Disabling a site removes its vhost and PHP pool but keeps the site and its files.">
		<NativeSelect id="g-status" class={sel} bind:value={$form.status} aria-describedby="g-status-hint{$errors.status ? ' g-status-err' : ''}">
			<option value="active">Active</option>
			<option value="disabled">Disabled</option>
		</NativeSelect>
	</Field>
	<Field id="g-root" label="Document root folder" error={$errors.root} hint="Currently serving {site.doc_root}. Relative to the site folder; blank serves the site folder itself.">
		<Input id="g-root" bind:value={$form.root} autocomplete="off" spellcheck="false" aria-invalid={$errors.root ? 'true' : undefined} aria-describedby="g-root-hint{$errors.root ? ' g-root-err' : ''}" />
	</Field>
	<label class="flex items-center gap-2 text-sm">
		<Checkbox bind:checked={$form.ssl} />
		Serve over HTTPS (redirect HTTP to HTTPS)
	</label>
	<p class="-mt-2 text-xs text-muted-foreground">Needs a certificate for this domain under Certificates (Let's Encrypt or uploaded).</p>
	<label class="flex items-center gap-2 text-sm">
		<Checkbox bind:checked={$form.monitor} />
		Monitor uptime
	</label>
	<p class="-mt-2 text-xs text-muted-foreground">
		The panel requests this site's own domain every minute and raises an incident on connection or TLS errors and 5xx answers. <a href="/monitoring" class="text-primary hover:underline">Monitoring</a>
	</p>
	{#if $form.monitor}
		<Field id="g-mpath" label="Probe path" error={$errors.monitor_path} hint="Path and optional query, e.g. /health. Redirects within the site are followed; anything below 500 counts as up.">
			<Input id="g-mpath" bind:value={$form.monitor_path} autocomplete="off" spellcheck="false" aria-invalid={$errors.monitor_path ? 'true' : undefined} aria-describedby="g-mpath-hint{$errors.monitor_path ? ' g-mpath-err' : ''}" />
		</Field>
	{/if}
	{#if formError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{formError}</p>{/if}
	<div class="flex flex-wrap items-center justify-between gap-3">
		<Button type="submit" disabled={$submitting} class="h-9 text-[11px] tracking-[0.14em] uppercase"><Save />Save</Button>
		<Button variant="outline" onclick={ondelete} class="h-9 text-[11px] tracking-[0.14em] text-destructive uppercase"><Trash2 />Delete site</Button>
	</div>
</form>
