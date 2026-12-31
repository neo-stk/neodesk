<!--
  Create or edit a task (old fleet.js taskForm): name and type, the devices
  and when it runs (right away, once at a time, or on a cron schedule; the
  time field shows only for the last two), the script, and retries and the
  time limit. A new task can start with its devices filled in (the device
  list's Create task). Without fleet on the server the sheet opens with a note and
  Save is off.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { saveTask, TASK_TYPES, type Task } from '#lib/api/fleet.ts';
	import {
		onceToInput,
		onceToServer,
		taskNumbers,
		taskProblem,
		taskTargets,
		taskType
	} from '#lib/canvas/fleet.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { canHold, holdChosen } from '#lib/maintenance/fleet-hold.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import ShowWhen from '#lib/ui/ShowWhen.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import { createForm, FormError } from '#lib/ui/form.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';

	interface Props {
		/** null: a new task */
		task: Task | null;
		/** The devices a new task starts with (the device list's Create task) */
		targets?: string;
		unavailable: boolean;
		onclose: () => void;
		onsaved: () => void;
	}

	let { task, targets = '', unavailable, onclose, onsaved }: Props = $props();

	const uid = $props.id();
	const noteId = `${uid}-note`;
	const whenId = `${uid}-when`;
	const editing = untrack(() => task);
	const startTargets = untrack(() => targets);

	function parseCopySpec(raw: string): { url: string; path: string; sha256: string } {
		try {
			const parsed = JSON.parse(raw) as Record<string, unknown>;
			if (parsed && typeof parsed === 'object') {
				return {
					url: typeof parsed.url === 'string' ? parsed.url : '',
					path: typeof parsed.path === 'string' ? parsed.path : '',
					sha256: typeof parsed.sha256 === 'string' ? parsed.sha256 : ''
				};
			}
		} catch {
			/* legacy or non-JSON draft */
		}
		return { url: '', path: '', sha256: '' };
	}

	const initialType = (editing && taskType(editing)) || 'script';
	const initialScript = editing?.script || editing?.payload || '';
	const initialCopy =
		initialType === 'file_deploy' ? parseCopySpec(initialScript) : { url: '', path: '', sha256: '' };
	const NO_PAYLOAD_TYPES = new Set(['restart', 'update', 'scan']);
	const isAbsolutePath = (p: string) => /^(\/|[A-Za-z]:[\\/]|\\\\)/.test(p);

	const form = createForm({
		initial: {
			name: editing?.name ?? '',
			type: initialType,
			targets: editing ? taskTargets(editing) : startTargets,
			schedule_type: editing?.schedule_type || 'immediate',
			schedule_value:
				editing?.schedule_type === 'once'
					? onceToInput(editing.schedule_value) || editing.schedule_value
					: editing?.schedule_value || editing?.cron || '',
			script: initialType === 'file_deploy' ? '' : initialScript,
			copy_url: initialCopy.url,
			copy_path: initialCopy.path,
			copy_sha256: initialCopy.sha256,
			retries: String(editing?.retries ?? 0),
			timeout: String(editing?.timeout_seconds ?? 300)
		},
		validate: (v) => {
			const problem = taskProblem({
				name: v.name.trim(),
				targets: v.targets.trim(),
				schedule_type: v.schedule_type,
				schedule_value: v.schedule_value.trim()
			});
			if (problem) {
				const field = problem.field === 'schedule' ? 'schedule_value' : problem.field;
				return { [field]: t(problem.key) };
			}
			if (v.type === 'file_deploy') {
				const errs: Record<string, string> = {};
				const url = v.copy_url.trim();
				const path = v.copy_path.trim();
				const sha = v.copy_sha256.trim();
				if (!/^https:\/\//i.test(url)) errs.copy_url = t('fleet.copy_url_required');
				if (!isAbsolutePath(path)) errs.copy_path = t('fleet.copy_path_required');
				if (sha && !/^[0-9a-fA-F]{64}$/.test(sha)) errs.copy_sha256 = t('fleet.copy_sha256_invalid');
				if (Object.keys(errs).length) return errs;
			}
			return null;
		},
		submit: async (v) => {
			let script = v.script;
			if (v.type === 'file_deploy') {
				const spec: Record<string, string> = {
					url: v.copy_url.trim(),
					path: v.copy_path.trim()
				};
				const sha = v.copy_sha256.trim();
				if (sha) spec.sha256 = sha;
				script = JSON.stringify(spec);
			} else if (NO_PAYLOAD_TYPES.has(v.type)) {
				script = '';
			} else if (v.type === 'install') {
				script = v.script.trim();
			}
			const body = {
				name: v.name.trim(),
				type: v.type,
				targets: v.targets.trim(),
				schedule_type: v.schedule_type,
				schedule_value:
					v.schedule_type === 'immediate'
						? ''
						: v.schedule_type === 'once'
							? onceToServer(v.schedule_value.trim())
							: v.schedule_value.trim(),
				script,
				...taskNumbers(v.retries, v.timeout),
				hold_alerts: holdChosen(v.type, holdPick)
			};
			try {
				await saveTask(editing?.id ?? null, body);
			} catch (err) {
				throw new FormError(t('fleet.save_failed', { error: err instanceof Error ? err.message : '' }));
			}
			toast.success(t('fleet.task_created', { name: body.name }));
			onsaved();
		}
	});

	const typeOptions = $derived(
		TASK_TYPES.map((x) => ({ value: x as string, label: t(`fleet.task_type_${x}`) }))
	);
	const scheduleOptions = $derived(
		(['immediate', 'once', 'cron'] as const).map((x) => ({
			value: x as string,
			label: t(`fleet.schedule_${x}`)
		}))
	);
	const cron = $derived(form.values.schedule_type === 'cron');
	/** "Hold alerts" as the person ticked it, or as the task keeps it; null keeps the type's default */
	let holdPick = $state<boolean | null>(editing ? (editing.hold_alerts ?? false) : null);
	const holdOffered = $derived(canHold(form.values.type));
</script>

<Sheet
	title={editing ? t('fleet.edit_task') : t('fleet.create_task')}
	subtitle={t('fleet.task_sheet_desc')}
	status={form.status.message}
	statusTone={form.status.state === 'error' ? 'error' : 'neutral'}
	{onclose}
>
	<form id={form.id} class="fleet-form" onsubmit={form.onsubmit} novalidate>
		{#if unavailable}
			<Notice tone="warning" id={noteId} message={t('fleet.unavailable_dialog')} />
		{/if}
		<Field label={t('fleet.col_task_name')} hint={t('fleet.task_name_hint')} error={form.errors.name}>
			{#snippet children(f)}<Input
					{...f}
					maxlength={120}
					required
					autocomplete="off"
					bind:value={form.values.name}
				/>{/snippet}
		</Field>
		<Field label={t('fleet.col_task_type')}>
			{#snippet children(f)}<Select
					{...f}
					width="medium"
					options={typeOptions}
					bind:value={form.values.type}
				/>{/snippet}
		</Field>
		<FormSection title={t('fleet.section_where_when')}>
			<Field
				label={t('fleet.target_devices')}
				hint={t('customfields.fleet_target_hint')}
				error={form.errors.targets}
			>
				{#snippet children(f)}<Input
						{...f}
						class="mono"
						required
						autocomplete="off"
						spellcheck="false"
						bind:value={form.values.targets}
					/>{/snippet}
			</Field>
			<Field label={t('fleet.col_schedule')}>
				{#snippet children(f)}<Select
						{...f}
						width="host"
						options={scheduleOptions}
						aria-controls={whenId}
						bind:value={form.values.schedule_type}
					/>{/snippet}
			</Field>
			<ShowWhen id={whenId} when={form.values.schedule_type !== 'immediate'}>
				<Field
					label={cron ? t('fleet.schedule_cron_label') : t('fleet.schedule_when')}
					hint={cron ? t('fleet.cron_hint', { value: t('fleet.cron_placeholder') }) : undefined}
					error={form.errors.schedule_value}
				>
					{#snippet children(f)}<Input
							{...f}
							type={cron ? 'text' : 'datetime-local'}
							class={cron ? 'mono' : ''}
							width="medium"
							autocomplete="off"
							spellcheck="false"
							bind:value={form.values.schedule_value}
						/>{/snippet}
				</Field>
			</ShowWhen>
			{#if holdOffered}
				<Checkbox
					label={t('maintenance.fleet_hold')}
					hint={t('maintenance.fleet_hold_hint')}
					checked={holdChosen(form.values.type, holdPick)}
					onchange={(e) => (holdPick = e.currentTarget.checked)}
				/>
			{/if}
		</FormSection>
		{#if !NO_PAYLOAD_TYPES.has(form.values.type)}
			<FormSection
				title={form.values.type === 'file_deploy'
					? t('fleet.task_type_file_deploy')
					: form.values.type === 'install'
						? t('fleet.task_type_install')
						: t('fleet.section_script')}
			>
				{#if form.values.type === 'file_deploy'}
					<Field
						label={t('fleet.prop_source')}
						hint={form.errors.copy_url ? undefined : t('fleet.copy_url_required')}
						error={form.errors.copy_url}
					>
						{#snippet children(f)}<Input
								{...f}
								class="mono"
								required
								autocomplete="off"
								spellcheck="false"
								bind:value={form.values.copy_url}
							/>{/snippet}
					</Field>
					<Field
						label={t('fleet.prop_destination')}
						hint={form.errors.copy_path ? undefined : t('fleet.copy_path_required')}
						error={form.errors.copy_path}
					>
						{#snippet children(f)}<Input
								{...f}
								class="mono"
								required
								autocomplete="off"
								spellcheck="false"
								bind:value={form.values.copy_path}
							/>{/snippet}
					</Field>
					<Field label={t('fleet.copy_sha256')} error={form.errors.copy_sha256}>
						{#snippet children(f)}<Input
								{...f}
								class="mono"
								autocomplete="off"
								spellcheck="false"
								bind:value={form.values.copy_sha256}
							/>{/snippet}
					</Field>
				{:else if form.values.type === 'install'}
					<Field label={t('fleet.prop_package')} hint={t('fleet.install_hint')}>
						{#snippet children(f)}<Input
								{...f}
								class="mono"
								autocomplete="off"
								spellcheck="false"
								bind:value={form.values.script}
							/>{/snippet}
					</Field>
				{:else}
					<Field label={t('fleet.script_content')} hint={t('fleet.script_hint')}>
						{#snippet children(f)}<Textarea
								{...f}
								class="mono"
								rows={8}
								spellcheck="false"
								bind:value={form.values.script}
							/>{/snippet}
					</Field>
				{/if}
			</FormSection>
		{/if}
		<FormSection title={t('fleet.section_failures')}>
			<Field label={t('fleet.retry_count')} hint={t('fleet.retry_hint')}>
				{#snippet children(f)}<Input
						{...f}
						type="number"
						width="short"
						min="0"
						max="3"
						bind:value={form.values.retries}
					/>{/snippet}
			</Field>
			<Field label={t('fleet.timeout_sec')} hint={t('fleet.timeout_hint')}>
				{#snippet children(f)}<Input
						{...f}
						type="number"
						width="short"
						min="30"
						max="3600"
						bind:value={form.values.timeout}
					/>{/snippet}
			</Field>
		</FormSection>
	</form>
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('fleet.cancel')}</Button>
		<Button
			variant="primary"
			type="submit"
			form={form.id}
			busy={form.busy}
			disabled={unavailable}
			aria-describedby={unavailable ? noteId : undefined}
			>{editing ? t('fleet.save') : t('fleet.create_task')}</Button
		>
	{/snippet}
</Sheet>

<style>
	.fleet-form {
		display: flex;
		flex-direction: column;
		gap: var(--space-4);
	}
	.fleet-form :global(textarea.mono) {
		font-family: var(--mono);
	}
</style>
