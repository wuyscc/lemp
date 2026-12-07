<script lang="ts">
	import { defaults, setError, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { Save } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import IniFields from '#lib/components/IniFields.svelte';
	import { api, ApiError } from '#lib/api/client.js';
	import { iniFromApi, iniSchema, iniToApi } from '#lib/schemas/php.js';
	import type { PhpInfo } from '#lib/api/sites.js';

	let { version, limits }: { version: PhpInfo['versions'][number]; limits: PhpInfo['ini_limits'] } = $props();
	let formError = $state('');
	let saved = $state(false);

	// svelte-ignore state_referenced_locally
	const schema = iniSchema(limits);
	// svelte-ignore state_referenced_locally
	const { form, errors, enhance, submitting } = superForm(defaults(iniFromApi(version.ini, Object.keys(limits)), zod4(schema)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(schema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			saved = false;
			if (!form.valid) return;
			try {
				await api('PUT', `php/${version.version}/ini`, { ini: iniToApi(form.data) });
			} catch (e) {
				if (!(e instanceof ApiError)) throw e;
				if (e.fields.length) for (const f of e.fields) setError(form, f.field.replace(/^ini\./, '') as never, f.message);
				else formError = e.message;
				return;
			}
			saved = true;
		}
	});
</script>

<form method="POST" use:enhance novalidate class="border bg-card" aria-labelledby="php-{version.version}-title">
	<div class="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-3">
		<h2 id="php-{version.version}-title" class="text-[11px] font-medium tracking-[0.14em] uppercase">PHP {version.version}</h2>
		<span class="text-xs text-muted-foreground">{version.fpm_service}</span>
	</div>
	<div class="grid gap-4 p-4">
		<IniFields bind:ini={$form} errors={$errors as never} {limits} prefix="php{version.version}" />
		{#if formError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{formError}</p>{/if}
		<div class="flex items-center gap-3">
			<Button type="submit" disabled={$submitting} class="h-9 text-[11px] tracking-[0.14em] uppercase"><Save />Save</Button>
			{#if saved}<span role="status" class="text-xs text-ok">Saved</span>{/if}
		</div>
	</div>
</form>
