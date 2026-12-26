<!--
  The chat's notification settings (A242), per account and kept on the
  server: browser notifications (the browser asks for its permission when
  they are turned on), a short sound, and a mail when a person waits for
  an answer. Accounts with server.config also set when that mail goes out,
  whether it quotes the message, and whether computers may open the chat
  at all ("Chat with computers", A259) in ChatServerDialog.
-->
<script lang="ts">
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import MenuButton from '#lib/ui/MenuButton.svelte';
	import MenuDivider from '#lib/ui/MenuDivider.svelte';
	import MenuItem from '#lib/ui/MenuItem.svelte';
	import { takeIntent } from '#lib/shell/intent.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import * as api from './api.ts';
	import ChatServerDialog from './ChatServerDialog.svelte';
	import { chat } from './client.svelte.ts';
	import TeamsDialog from './TeamsDialog.svelte';
	import type { AccountSettings } from './types.ts';

	const permission = $derived(typeof Notification === 'undefined' ? 'unsupported' : Notification.permission);

	// One save at a time, so that a failed one takes back its own option only
	let saves = Promise.resolve();

	async function toggle(option: keyof AccountSettings) {
		if (
			option === 'browser' &&
			!chat.settings.browser &&
			typeof Notification !== 'undefined' &&
			Notification.permission === 'default'
		) {
			try {
				await Notification.requestPermission();
			} catch {
				/* the browser said no */
			}
		}
		saves = saves.then(async () => {
			const old = chat.settings;
			chat.settings = { ...old, [option]: !old[option] };
			try {
				await api.saveMySettings(chat.settings);
			} catch {
				chat.settings = old;
				toast.error(t('chat.action_failed'));
			}
		});
	}

	let teams = $state(false);
	let editing = $state(false);

	// The top bar search's "Chat settings for this server" opens the dialog
	$effect(() => {
		if (takeIntent('chat-settings') && can('server.config')) editing = true;
	});
</script>

<MenuButton kebab label={t('chat.notifications')} align="end">
	<MenuItem type="checkbox" checked={chat.settings.browser} onselect={() => void toggle('browser')}
		>{t('chat.notify_browser')}</MenuItem
	>
	<MenuItem type="checkbox" checked={chat.settings.sound} onselect={() => void toggle('sound')}
		>{t('chat.notify_sound')}</MenuItem
	>
	<MenuItem type="checkbox" checked={chat.settings.mail} onselect={() => void toggle('mail')}
		>{t('chat.notify_mail')}</MenuItem
	>
	{#if chat.settings.browser && permission === 'denied'}
		<MenuItem disabled>{t('chat.notify_blocked')}</MenuItem>
	{/if}
	{#if (can('chat.teams_manage') && chat.may.team) || can('server.config')}
		<MenuDivider />
	{/if}
	{#if can('chat.teams_manage') && chat.may.team}
		<MenuItem icon="workspaces" onselect={() => (teams = true)}>{t('chat.manage_teams')}</MenuItem>
	{/if}
	{#if can('server.config')}
		<MenuItem icon="settings" onselect={() => (editing = true)}>{t('chat.server_settings')}</MenuItem>
	{/if}
</MenuButton>

{#if teams}
	<TeamsDialog onclose={() => (teams = false)} />
{/if}

{#if editing}
	<ChatServerDialog onclose={() => (editing = false)} />
{/if}
