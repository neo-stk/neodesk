<!--
  The device's Wazuh agent on each connection that sees the device (the
  device route's agent_states): its state, why it failed or is not in a
  rollout or waits for its job, the last upgrade, and the actions that
  apply. Install, upgrade, remove and manage need org.manage_devices
  besides the Security tab's device.security_view; each asks first and
  says what happens on the device. An agent of a connection the account
  isn't told the name and id of has neither, and no actions.
-->
<script lang="ts">
	import { agentAction, type AgentAction, type AgentJobState } from '#lib/api/wazuh.ts';
	import { formatDateTime } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import Notice from '#lib/ui/Notice.svelte';
	import { link } from '#lib/nav.ts';
	import { needsAgentsSync } from './client-policy.ts';
	import { agentActions as actions, agentReason, waitReason } from './rollout.ts';

	let { id, states, onchange }: { id: string; states: AgentJobState[]; onchange: () => void } = $props();

	let busy = $state('');
	let error = $state('');
	const allowed = $derived(can('org.manage_devices'));
	const offered = (s: AgentJobState) => (allowed && s.connection_id ? actions(s) : []);
	const heading = (s: AgentJobState) =>
		s.connection_name
			? t('wazuh_rollout.agent_on', { connection: s.connection_name })
			: t('wazuh_agents.agent');
	// The connection's page, at its agents sync switch
	const syncHref = (s: AgentJobState) =>
		link(`/settings?tab=integrations&wazuhConnection=${encodeURIComponent(s.connection_id)}#wazuh-agents`);

	function reason(s: AgentJobState): string {
		const why = agentReason(s);
		if (!why) return '';
		const text = t(why.key);
		return text === why.key ? t('wazuh_rollout.code_other') : text;
	}

	function waiting(s: AgentJobState): string {
		const w = waitReason(s);
		return w ? t(w.key, { time: w.at ? formatDateTime(w.at) : '' }) : '';
	}

	/** An install over a former server's agent is called what it is */
	const named = (s: AgentJobState, action: AgentAction) =>
		s.former_server && action === 'install' ? 'takeover' : action;

	async function act(s: AgentJobState, action: AgentAction) {
		const name = named(s, action);
		const message = s.former_server && action === 'remove' ? 'remove_former' : name;
		const ok = await confirm({
			title: t(`wazuh_rollout.confirm_${name}_title`),
			message: t(`wazuh_rollout.confirm_${message}`, { connection: s.connection_name }),
			items:
				action === 'manage'
					? [
							t('wazuh_rollout.manage_labels'),
							t('wazuh_rollout.manage_enrolment'),
							t('wazuh_rollout.manage_audit_file')
						]
					: undefined,
			after: action === 'manage' ? t('wazuh_rollout.manage_after') : undefined,
			confirmLabel: t(`wazuh_rollout.action_${name}`),
			danger: action === 'remove'
		});
		if (!ok) return;
		busy = `${s.connection_id}:${action}`;
		error = '';
		try {
			await agentAction(id, action, s.connection_id);
			onchange();
		} catch (err) {
			error = err instanceof Error ? err.message : t('errors.server_error');
		} finally {
			busy = '';
		}
	}
</script>

{#each states as s, i (s.connection_id || i)}
	{@const why = reason(s)}
	{@const wait = waiting(s)}
	<section class="agent-job" aria-label={heading(s)}>
		<h3>{heading(s)}</h3>
		<p class="state">
			{t(
				`wazuh_rollout.state_${s.former_server && s.state === 'missing' ? 'former' : s.state}`
			)}{#if s.version && s.state !== 'missing'}<span class="note">{s.version}</span>{/if}
		</p>
		{#if why}<p class="note">{why}</p>{/if}
		{#if s.upgrade}
			<p class="note">
				{t(`wazuh_rollout.upgrade_${s.upgrade.state}`, { version: s.upgrade.to_version })}
			</p>
		{/if}
		{#if wait}
			<p class="note">{wait}</p>
		{:else if s.rollout?.next_try_at}
			<p class="note">{t('wazuh_rollout.next_try', { time: formatDateTime(s.rollout.next_try_at) })}</p>
		{/if}
		{#if offered(s).some((action) => needsAgentsSync(s, action))}
			<p class="note">
				{t('wazuh_rollout.needs_agents_sync')}
				{#if can('server.config')}<a href={syncHref(s)}>{t('wazuh_rollout.agents_sync_link')}</a>{/if}
			</p>
		{/if}
		{#if offered(s).length}
			<div class="buttons">
				{#each offered(s) as action (action)}
					<Button
						size="sm"
						variant={action === 'remove' ? 'danger' : undefined}
						disabled={!!busy || needsAgentsSync(s, action)}
						busy={busy === `${s.connection_id}:${action}`}
						onclick={() => act(s, action)}>{t(`wazuh_rollout.action_${named(s, action)}`)}</Button
					>
				{/each}
			</div>
		{/if}
	</section>
{/each}
{#if error}<Notice tone="danger" message={error} />{/if}

<style>
	.agent-job {
		display: grid;
		gap: var(--space-2);
		min-width: 0;
		overflow-wrap: anywhere;
	}
	h3 {
		margin: 0;
		font-size: var(--text-md);
	}
	p {
		margin: 0;
	}
	.note {
		display: block;
		color: var(--text-secondary);
	}
	.buttons {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
</style>
