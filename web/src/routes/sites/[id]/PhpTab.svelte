<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { FieldSet, FieldLegend } from '#lib/components/ui/field/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { panelForm } from '#lib/panel-form.svelte.js';
	import { Save } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Field from '#lib/components/Field.svelte';
	import IniFields from '#lib/components/IniFields.svelte';
	import type { PHPRules } from '#lib/api/rules.js';
	import { iniFromApi, iniToApi } from '#lib/schemas/php.js';
	import { poolSchema, siteBody, siteFormError } from '#lib/schemas/sites.js';
	import type { PhpInfo } from '#lib/api/php.js';
	import { updateSite, type Site } from '#lib/api/sites.js';

	let { site, php, rules, saved }: { site: Site; php: PhpInfo; rules: PHPRules; saved: () => Promise<void> } = $props();
	// The site's version can be missing from the server. It still needs an option, or the select renders blank.
	const missing = $derived(site.php_version !== '' && !php.versions.some((v) => v.version === site.php_version));

	// Initial values only: the parent remounts this tab when the site changes.
	// svelte-ignore state_referenced_locally
	const schema = poolSchema(rules);
	// svelte-ignore state_referenced_locally
	const initial = {
		php_version: site.php_version,
		pm: site.pool.pm,
		max_children: site.pool.max_children,
		ini: iniFromApi(site.ini, Object.keys(php.ini_limits))
	};
	const pf = panelForm(schema, {
		initial,
		mapError: siteFormError,
		refresh: () => saved(),
		submit: (d) =>
			updateSite(
				site.id,
				siteBody(site, { php_version: d.php_version, pool: { pm: d.pm, max_children: d.max_children }, ini: iniToApi(d.ini) })
			)
	});
	const { form, errors, enhance, submitting } = pf;
	const versionHint = $derived(
		missing && $form.php_version === site.php_version
			? `PHP ${site.php_version} is not installed. Install it under PHP, or choose another version and save.`
			: undefined
	);
	const versionDescribedBy = $derived(
		[versionHint && 'p-version-hint', $errors.php_version && 'p-version-err'].filter(Boolean).join(' ') || undefined
	);
</script>

<form method="POST" use:enhance novalidate class="grid gap-5">
	<div class="grid gap-5">
		<FieldSet class="gap-4 border bg-card/50 p-4">
			<FieldLegend variant="label" class="font-semibold data-[variant=label]:text-sm">PHP runtime</FieldLegend>
			<div class="grid gap-4 sm:grid-cols-3">
				<Field id="p-version" label="PHP version" error={$errors.php_version} hint={versionHint}>
					<NativeSelect id="p-version" class="w-full" bind:value={$form.php_version} aria-invalid={$errors.php_version ? 'true' : undefined} aria-describedby={versionDescribedBy}>
						<option value="">None (static site)</option>
						{#each php.versions as v}<option value={v.version}>{v.version}</option>{/each}
						{#if missing}<option value={site.php_version}>{site.php_version} (not installed)</option>{/if}
					</NativeSelect>
				</Field>
				<Field id="p-pm" label="Process manager" error={$errors.pm}>
					<NativeSelect id="p-pm" class="w-full" bind:value={$form.pm}>
						{#each rules.pms as pm}<option value={pm}>{pm}</option>{/each}
					</NativeSelect>
				</Field>
				<Field id="p-children" label="Max children" error={$errors.max_children} hint="{rules.children.min} to {rules.children.max}.">
					<Input id="p-children" type="number" class="w-full tabular-nums" inputmode="numeric" bind:value={$form.max_children} aria-invalid={$errors.max_children ? 'true' : undefined} aria-describedby="p-children-hint{$errors.max_children ? ' p-children-err' : ''}" />
				</Field>
			</div>
		</FieldSet>
		<FieldSet class="gap-3 border bg-card/50 p-4">
			<FieldLegend variant="label" class="font-semibold data-[variant=label]:text-sm">Per-site PHP INI overrides</FieldLegend>
			<p class="text-xs text-muted-foreground">Leave a field blank to inherit the PHP {$form.php_version || site.php_version || ''} setting. The inherited value stays visible below each field.</p>
			<IniFields showInherited current={php.versions.find((v) => v.version === $form.php_version)?.current_ini ?? {}} bind:ini={$form.ini} errors={$errors.ini as never} limits={php.ini_limits} prefix="p-ini" />
		</FieldSet>
	</div>
	{#if pf.error}<Alert.Root variant="destructive">{pf.error}</Alert.Root>{/if}
	<div class="border-t pt-4"><Button type="submit" disabled={$submitting} class="text-xs"><Save />Save changes</Button></div>
</form>
