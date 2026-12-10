<script lang="ts">
	import SitePicker from '#lib/components/SitePicker.svelte';
	import type { SiteSelectionPage } from '#lib/site-selection.svelte.js';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { goto } from '$app/navigation';
	import { Play } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import { ApiError } from '#lib/api/client.js';
	import type { SiteRules } from '#lib/api/rules.js';
	import { emptyToolForm, toolFormSchema, toolRunBody, type ToolForm } from '#lib/schemas/tools.js';
	import { runTool, type Tool } from '#lib/api/tools.js';

	/**
	 * Run dialog generated from a tool's argument list (GET /tools). `sites` are the domains offered for
	 * tools that need an existing site. Starting a job navigates to its page.
	 */
	let { tool = $bindable(), sites, siteRules }: { tool: Tool | null; sites: SiteSelectionPage; siteRules: SiteRules } = $props();

	let f = $state<ToolForm>(emptyToolForm());
	let errors = $state<Record<string, string>>({});
	let formError = $state('');
	let busy = $state(false);

	// A fresh form each time a tool is picked.
	$effect(() => {
		const t = tool;
		if (!t) return;
		const fresh = emptyToolForm();
		for (const a of t.args) if (a.type === 'php_settings') fresh.settings = Object.fromEntries((a.fields ?? []).map((x) => [x.key, '']));
		f = fresh;
		errors = {};
		formError = '';
	});

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (!tool) return;
		formError = '';
		const parsed = toolFormSchema(tool, siteRules).safeParse(f);
		if (!parsed.success) {
			errors = Object.fromEntries(parsed.error.issues.map((i) => [i.path.join('.'), i.message]).reverse());
			return;
		}
		errors = {};
		busy = true;
		try {
			const r = await runTool(tool.id, toolRunBody(tool, f));
			tool = null;
			await goto(`/tools/jobs/${r.job}`);
		} catch (err) {
			if (!(err instanceof ApiError)) formError = 'Could not reach the panel.';
			else {
				// Helper field names: "settings.memory_limit", "admin.user", "domain".
				for (const x of err.fields) errors[x.field] = x.message;
				if (err.fields.length === 0) formError = err.message;
			}
		} finally {
			busy = false;
		}
	}

	const check = 'flex items-start gap-2 text-sm';
</script>

<Modal bind:open={() => tool !== null, (v) => { if (!v) tool = null; }} title={tool?.label ?? ''}>
	{#if tool}
		<form onsubmit={submit} novalidate class="grid gap-4">
			<p class="text-xs text-muted-foreground">{tool.description}</p>
			{#if tool.confirm}
				<Alert.Root variant="destructive">This changes the server and cannot be undone from the panel.</Alert.Root>
			{/if}
			{#each tool.args as a (a.name)}
				{#if a.type === 'domain'}
					<Field id="t-domain" label={a.label} error={errors.domain} hint={a.help}>
						{#if tool.site === 'existing'}
							<SitePicker id="t-domain" initial={sites} byDomain value={f.domain} emptyLabel="Select a site" onpick={(v) => (f.domain = v)} invalid={!!errors.domain} />
						{:else}
							<Input id="t-domain" bind:value={f.domain} placeholder="example.com" autocomplete="off" spellcheck="false" aria-invalid={errors.domain ? 'true' : undefined} />
						{/if}
					</Field>
				{:else if a.type === 'php'}
					<Field id="t-php" label={a.label} error={errors.php} hint={a.help}>
						<NativeSelect id="t-php" class="w-full" bind:value={f.php}>
							<option value="">Default</option>
							{#each a.options ?? [] as v}<option value={v}>{v}</option>{/each}
						</NativeSelect>
					</Field>
				{:else if a.type === 'bool'}
					<label class={check}>
						<Checkbox class="mt-0.5 size-4 accent-primary" bind:checked={f.db} />
						<span>{a.label}{#if a.help}<span class="block text-xs text-muted-foreground">{a.help}</span>{/if}</span>
					</label>
				{:else if a.type === 'text' && (a.name === 'user' || a.name === 'db_name' || a.name === 'db_user')}
					{@const key = a.name}
					{#if key === 'user' || tool.id === 'wp_install' || f.db}
						<Field id="t-{key}" label={a.label} error={errors[key]} hint={a.help}>
							<Input id="t-{key}" bind:value={f[key]} maxlength={32} autocomplete="off" spellcheck="false" />
						</Field>
					{/if}
				{:else if a.type === 'wp_admin'}
					<fieldset class="grid gap-3 border p-3">
						<legend class="px-1 text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Admin account</legend>
						<label class={check}>
							<Checkbox class="mt-0.5 size-4 accent-primary" bind:checked={f.admin.enabled} />
							<span>{a.label}{#if a.help}<span class="block text-xs text-muted-foreground">{a.help}</span>{/if}</span>
						</label>
						{#if f.admin.enabled}
							<Field id="t-admin-user" label="Username" error={errors['admin.user']}>
								<Input id="t-admin-user" bind:value={f.admin.user} placeholder="admin" autocomplete="off" spellcheck="false" />
							</Field>
							<Field id="t-admin-email" label="Email (optional)" error={errors['admin.email']}>
								<Input id="t-admin-email" type="email" bind:value={f.admin.email} placeholder="admin@{f.domain || 'example.com'}" autocomplete="off" />
							</Field>
							<Field id="t-admin-pw" label="Password (optional)" error={errors['admin.password']} hint="Leave empty to generate one. A password you type is never shown again or stored.">
								<Input id="t-admin-pw" type="password" bind:value={f.admin.password} autocomplete="new-password" />
							</Field>
							<Field id="t-admin-title" label="Site title (optional)" error={errors['admin.title']}>
								<Input id="t-admin-title" bind:value={f.admin.title} placeholder={f.domain || 'example.com'} autocomplete="off" />
							</Field>
						{/if}
					</fieldset>
				{:else if a.type === 'php_settings'}
					<fieldset class="grid gap-3 border p-3">
						<legend class="px-1 text-[10px] tracking-[0.14em] text-muted-foreground uppercase">{a.label}</legend>
						{#if a.help}<p class="text-xs text-muted-foreground">{a.help}</p>{/if}
						{#if errors.settings}<p class="text-xs text-destructive">{errors.settings}</p>{/if}
						<div class="grid gap-3 sm:grid-cols-2">
							{#each a.fields ?? [] as s (s.key)}
								{#if s.kind === 'onoff'}
									<Field id="t-s-{s.key}" label={s.key} error={errors[`settings.${s.key}`]}>
										<NativeSelect id="t-s-{s.key}" class="w-full" bind:value={f.settings[s.key]}>
											<option value="">Unchanged</option>
											<option value="On">On</option>
											<option value="Off">Off</option>
										</NativeSelect>
									</Field>
								{:else}
									<Field id="t-s-{s.key}" label={s.key} error={errors[`settings.${s.key}`]}>
										<Input id="t-s-{s.key}" bind:value={f.settings[s.key]} placeholder={s.example} autocomplete="off" spellcheck="false" />
									</Field>
								{/if}
							{/each}
						</div>
					</fieldset>
				{/if}
			{/each}
			{#if formError}<Alert.Root variant="destructive">{formError}</Alert.Root>{/if}
			<div class="flex justify-end gap-2">
				<Button variant="outline" onclick={() => (tool = null)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
				<Button type="submit" disabled={busy} variant={tool.confirm ? 'destructive' : 'default'} class="text-[11px] tracking-[0.14em] uppercase"><Play />Run</Button>
			</div>
		</form>
	{/if}
</Modal>
