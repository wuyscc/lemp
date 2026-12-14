<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { panelForm } from '#lib/panel-form.svelte.js';
	import { Save } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import RedirectsEditor from '#lib/components/RedirectsEditor.svelte';
	import AuthFields from '#lib/components/AuthFields.svelte';
	import type { SiteRules } from '#lib/api/rules.js';
	import { accessSchema, authBody, siteBody, siteFormError } from '#lib/schemas/sites.js';
	import { updateSite, type Site } from '#lib/api/sites.js';

	let { site, rules, saved }: { site: Site; rules: SiteRules; saved: () => Promise<void> } = $props();

	// Initial values only: the parent remounts this tab when the site changes.
	// svelte-ignore state_referenced_locally
	const schema = accessSchema(rules, site.basic_auth !== null);
	// svelte-ignore state_referenced_locally
	const initial = {
		redirects: site.redirects.map((r) => ({ ...r })),
		auth_enabled: site.basic_auth !== null,
		auth_user: site.basic_auth?.user ?? '',
		auth_password: ''
	};
	const af = panelForm(schema, {
		initial,
		mapError: siteFormError,
		refresh: () => saved(),
		submit: (d) => updateSite(site.id, siteBody(site, { redirects: d.redirects, basic_auth: authBody(d) }))
	});
	const { form, errors, enhance, submitting } = af;
</script>

<form method="POST" use:enhance novalidate class="grid gap-6">
	<RedirectsEditor bind:redirects={$form.redirects} maxRedirects={rules.max_redirects} errors={$errors.redirects as never} prefix="r" />
	<AuthFields bind:enabled={$form.auth_enabled} bind:user={$form.auth_user} bind:password={$form.auth_password} errors={$errors} hadAuth={site.basic_auth !== null} prefix="a" />
	{#if af.error}<Alert.Root variant="destructive">{af.error}</Alert.Root>{/if}
	<div><Button type="submit" disabled={$submitting} class="h-9 text-[11px] tracking-[0.14em] uppercase"><Save />Save</Button></div>
</form>
