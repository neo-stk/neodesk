<!--
  New or edit a support package: name, description, the time it includes
  each month (an amount in hours or minutes), the rounding step (a custom
  step shows its own field), the overage rate with its currency, and the
  package's own billing rules: each takes the server's rule (shown with
  its value) unless the package sets its own.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { getBillingRules, savePackage, type BillingPackage, type BillingRules } from '#lib/api/billing.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { currencyOptions, moneyExample, moneyInput, parseMoney } from '#lib/i18n/format.ts';
	import {
		amountFromMinutes,
		DEFAULT_CURRENCY,
		minutesFromAmount,
		DEFAULT_ROUNDING_MINUTES,
		ROUNDING_STEPS,
		roundingChoice,
		roundingMinutes
	} from '#lib/serverarea/billing.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import ShowWhen from '#lib/ui/ShowWhen.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import { createForm, FormError } from '#lib/ui/form.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import {
		effectiveRules,
		PACKAGE_RULES,
		packageRuleForm,
		packageRulesBody,
		RULE_RANGE,
		ruleErrors,
		ruleFormat,
		ruleLabel,
		type PackageRule,
		type PackageRuleForm
	} from './rules.ts';

	let {
		pkg,
		assigned = false,
		onclose,
		onsaved
	}: {
		pkg: BillingPackage | null;
		/** The package has assignments: their rates are in its currency, which then stays */
		assigned?: boolean;
		onclose: () => void;
		onsaved: () => void;
	} = $props();

	const uid = $props.id();

	// svelte-ignore state_referenced_locally
	const amount = amountFromMinutes(pkg ? (pkg.included_minutes ?? 0) : 600);
	// svelte-ignore state_referenced_locally
	const rounding = roundingChoice(pkg ? pkg.rounding_minutes : DEFAULT_ROUNDING_MINUTES);

	/** The server's rules, for what "Server rule" means; null until loaded */
	let server = $state<BillingRules | null>(null);
	// svelte-ignore state_referenced_locally
	const ownRules = packageRuleForm(pkg?.rules);
	const ruleField = (k: PackageRule) => `rule_${k}` as const;
	type RuleFields = { [K in PackageRule as `rule_${K}`]: string | number };

	const form = createForm({
		initial: untrack(() => ({
			...(Object.fromEntries(PACKAGE_RULES.map((k) => [ruleField(k), ownRules[k]])) as RuleFields),
			name: pkg?.name ?? '',
			description: pkg?.description ?? '',
			amount: amount.amount,
			unit: amount.unit as 'hours' | 'minutes',
			rounding: rounding.choice,
			custom: rounding.custom,
			overage: pkg ? moneyInput(pkg.overage_rate_minor ?? 0, pkg.currency) : '100',
			currency: pkg?.currency || DEFAULT_CURRENCY
		})),
		validate: (v) => ({
			...ownRuleErrors(v),
			name: v.name.trim() ? undefined : t('commercialization.ui.name_required'),
			overage:
				parseMoney(v.overage, v.currency) === null
					? t('commercialization.ui.amount_invalid', { example: moneyExample(v.currency) })
					: undefined
		}),
		submit: async (v) => {
			const body = {
				name: v.name.trim(),
				description: v.description.trim(),
				included_minutes: minutesFromAmount(v.amount, v.unit),
				overage_rate_minor: parseMoney(v.overage, v.currency) ?? 0,
				currency: v.currency,
				rounding_minutes: roundingMinutes(v.rounding, v.custom),
				rules: packageRulesBody(rulesOf(v))
			};
			try {
				await savePackage(pkg?.id ?? null, body);
			} catch (err) {
				throw new FormError(
					err instanceof Error && err.message ? err.message : t('commercialization.ui.save_failed')
				);
			}
			toast.success(pkg ? t('commercialization.packages.updated') : t('commercialization.packages.created'));
			onsaved();
		}
	});

	function rulesOf(v: RuleFields): PackageRuleForm {
		return Object.fromEntries(PACKAGE_RULES.map((k) => [k, v[ruleField(k)]])) as PackageRuleForm;
	}

	/** Why a rule the package sets is refused, with the server's rules it combines with */
	function ownRuleErrors(v: RuleFields): Partial<Record<keyof RuleFields, string>> {
		const own = packageRulesBody(rulesOf(v));
		if (!own || !server) return {};
		const errors = ruleErrors(effectiveRules(server, own));
		const out: Partial<Record<keyof RuleFields, string>> = {};
		for (const [k, message] of Object.entries(errors) as [PackageRule, string][]) {
			if (k in own) out[ruleField(k)] = message;
			// The package's own minimum is above the server's cap
			else if (k === 'cap_minutes' && 'minimum_minutes' in own) out.rule_minimum_minutes = message;
		}
		return out;
	}

	$effect(() => {
		const ctl = new AbortController();
		getBillingRules(ctl.signal).then(
			(rules) => {
				server = rules;
				// A new package starts with the server's rounding and currency while it is untouched
				if (!pkg && !form.dirty) {
					const start = roundingChoice(rules.default_rounding_minutes);
					form.values.rounding = start.choice;
					form.values.custom = start.custom;
					form.values.currency = rules.default_currency || DEFAULT_CURRENCY;
				}
			},
			() => {}
		);
		return () => ctl.abort();
	});

	const serverValue = (k: PackageRule) =>
		server
			? tf('commercialization.rules.server_value', 'Server rule ({value})', {
					value: ruleFormat(k, server[k])
				})
			: tf('commercialization.rules.server', 'Server rule');

	/** The choices of a rule: the server's, or the package's own value */
	function choicesOf(k: PackageRule) {
		const first = { value: 'server', label: serverValue(k) };
		if (k === 'idle_exclude' || k === 'require_work_report')
			return [
				first,
				{ value: 'on', label: ruleFormat(k, true) },
				{ value: 'off', label: ruleFormat(k, false) }
			];
		if (k === 'idle_bill_threshold')
			return [
				first,
				{ value: 'whole', label: ruleFormat(k, false) },
				{ value: 'past', label: ruleFormat(k, true) }
			];
		return [first, { value: 'own', label: tf('commercialization.rules.own', 'Own value') }];
	}
	const isNumberRule = (k: PackageRule): k is PackageRule & keyof typeof RULE_RANGE => k in RULE_RANGE;

	const unitOptions = $derived([
		{ value: 'hours' as const, label: t('commercialization.packages.unit_hours') },
		{ value: 'minutes' as const, label: t('commercialization.packages.unit_minutes') }
	]);
	const currencies = currencyOptions();
	const roundingOptions = $derived([
		...ROUNDING_STEPS.map((s) => ({ value: s as string, label: s })),
		{ value: 'custom', label: t('commercialization.packages.rounding_custom') }
	]);
</script>

<Sheet
	title={pkg ? t('commercialization.packages.edit_title') : t('commercialization.packages.create_title')}
	subtitle={tf(
		'commercialization.ui.package_sheet_desc',
		'Support time a device group gets each month, and the price for time beyond it.'
	)}
	status={form.status.state === 'saving' ? t('commercialization.ui.saving') : form.status.message}
	statusTone={form.status.state === 'error' ? 'error' : 'neutral'}
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<Field
			label={t('commercialization.packages.name')}
			hint={t('commercialization.ui.package_name_hint')}
			error={form.errors.name}
		>
			{#snippet children(f)}
				<Input {...f} maxlength={128} required autocomplete="off" bind:value={form.values.name} />
			{/snippet}
		</Field>
		<Field
			label={t('commercialization.packages.description')}
			hint={t('commercialization.ui.package_description_hint')}
		>
			{#snippet children(f)}
				<Textarea {...f} rows={3} maxlength={512} bind:value={form.values.description} />
			{/snippet}
		</Field>
		<FormSection title={t('commercialization.ui.included_time')}>
			<div class="pair">
				<Field label={t('commercialization.packages.included_amount')}>
					{#snippet children(f)}
						<Input
							{...f}
							describedby="{uid}-amount-hint"
							width="short"
							type="number"
							min={0}
							step={1}
							required
							bind:value={form.values.amount}
						/>
					{/snippet}
				</Field>
				<Field label={t('commercialization.packages.unit')}>
					{#snippet children(f)}
						<Select {...f} width="medium" options={unitOptions} bind:value={form.values.unit} />
					{/snippet}
				</Field>
			</div>
			<p class="hint" id="{uid}-amount-hint">{t('commercialization.ui.included_hint')}</p>
		</FormSection>
		<FormSection title={t('commercialization.ui.section_billing')}>
			<Field label={t('commercialization.packages.rounding')} hint={t('commercialization.ui.rounding_hint')}>
				{#snippet children(f)}
					<Select
						{...f}
						width="medium"
						aria-controls="{uid}-custom"
						options={roundingOptions}
						bind:value={form.values.rounding}
					/>
				{/snippet}
			</Field>
			<ShowWhen id="{uid}-custom" when={form.values.rounding === 'custom'}>
				<Field label={t('commercialization.packages.rounding_custom_value')}>
					{#snippet children(f)}
						<Input {...f} width="short" type="number" min={1} step={1} bind:value={form.values.custom} />
					{/snippet}
				</Field>
			</ShowWhen>
			<div class="pair">
				<Field label={t('commercialization.packages.overage_rate')} error={form.errors.overage}>
					{#snippet children(f)}
						<Input
							{...f}
							describedby="{uid}-overage-hint"
							width="medium"
							inputmode="decimal"
							autocomplete="off"
							required
							bind:value={form.values.overage}
						/>
					{/snippet}
				</Field>
				<Field label={t('commercialization.packages.currency')}>
					{#snippet children(f)}
						<Select
							{...f}
							describedby="{uid}-overage-hint"
							width="medium"
							options={currencies}
							disabled={!!pkg && assigned}
							bind:value={form.values.currency}
						/>
					{/snippet}
				</Field>
			</div>
			<p class="hint" id="{uid}-overage-hint">
				{pkg && assigned ? t('commercialization.ui.currency_locked') : t('commercialization.ui.overage_hint')}
			</p>
		</FormSection>
		<FormSection title={tf('commercialization.rules.package_title', 'Billing rules')}>
			<p class="hint lead">
				{tf(
					'commercialization.rules.package_hint',
					'Each rule follows Billing settings unless this package sets its own.'
				)}
			</p>
			{#each PACKAGE_RULES as k (k)}
				{@const field = ruleField(k)}
				<div class="pair">
					<Field label={ruleLabel(k)} error={isNumberRule(k) ? undefined : form.errors[field]}>
						{#snippet children(f)}
							<Select
								{...f}
								width="medium"
								options={choicesOf(k)}
								value={isNumberRule(k) && form.values[field] !== 'server' ? 'own' : form.values[field]}
								onchange={(e) => {
									const to = e.currentTarget.value;
									form.values[field] =
										to === 'own' && isNumberRule(k) ? String(server?.[k] ?? RULE_RANGE[k][0]) : to;
								}}
							/>
						{/snippet}
					</Field>
					{#if isNumberRule(k) && form.values[field] !== 'server'}
						<Field
							label={k === 'free_seconds'
								? tf('commercialization.rules.seconds', 'Seconds')
								: tf('commercialization.rules.minutes', 'Minutes')}
							error={form.errors[field]}
						>
							{#snippet children(f)}
								<Input
									{...f}
									width="short"
									type="number"
									min={RULE_RANGE[k][0]}
									max={RULE_RANGE[k][1]}
									step={1}
									bind:value={form.values[field]}
								/>
							{/snippet}
						</Field>
					{/if}
				</div>
			{/each}
		</FormSection>
	</form>
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('commercialization.form.cancel')}</Button>
		<Button class="package-save" variant="primary" type="submit" form={form.id} busy={form.busy}
			>{pkg ? t('commercialization.actions.save') : t('commercialization.packages.create_submit')}</Button
		>
	{/snippet}
</Sheet>

<style>
	/* Two controls that belong together: amount and unit, rate and currency */
	.pair {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: var(--space-3);
	}
	.pair > :global(*) {
		margin: 0;
	}
	.hint.lead {
		margin: 0;
	}
	.hint {
		margin: calc(-1 * var(--space-2)) 0 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
</style>
