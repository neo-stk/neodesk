/**
 * The words of Settings › Integrations › Notification channels in the
 * console language: each service's one-line description and hint, the
 * labels of its fields, the quick picks of events, and what is wrong with
 * a value. The services' names are their own (SERVICE_NAMES) and are not
 * translated.
 */

import { tf } from '#lib/i18n/i18n.svelte.ts';
import type { ChannelField, ChannelKind, ChannelProblem, QuickPickId } from './channels.ts';
import { problemText } from './words.ts';

export function serviceBlurb(kind: ChannelKind): string {
	switch (kind) {
		case 'slack':
			return tf('channels.ui.blurb_slack', 'A message in a Slack channel');
		case 'teams':
			return tf('channels.ui.blurb_teams', 'A card in a Teams channel or chat');
		case 'discord':
			return tf('channels.ui.blurb_discord', 'A message in a Discord channel');
		case 'ntfy':
			return tf('channels.ui.blurb_ntfy', 'A push notification through a topic');
		case 'gotify':
			return tf('channels.ui.blurb_gotify', 'A push notification from your Gotify server');
		case 'pushover':
			return tf('channels.ui.blurb_pushover', 'A push notification to your phones');
	}
}

/** Where to get the URL or token, one sentence next to the service's fields */
export function serviceHint(kind: ChannelKind): string {
	switch (kind) {
		case 'slack':
			return tf(
				'channels.ui.hint_slack',
				'Create an incoming webhook for a channel in your Slack app and paste its URL.'
			);
		case 'teams':
			return tf(
				'channels.ui.hint_teams',
				'In the Teams channel, add the Workflows template "Send webhook alerts to a channel" and paste the URL it shows.'
			);
		case 'discord':
			return tf(
				'channels.ui.hint_discord',
				'In the Discord channel settings, open Integrations, create a webhook and copy its URL.'
			);
		case 'ntfy':
			return tf(
				'channels.ui.hint_ntfy',
				'Pick a topic that is hard to guess: on a public server, anyone who knows it can read it. A protected topic needs an access token.'
			);
		case 'gotify':
			return tf('channels.ui.hint_gotify', 'In Gotify, open Apps, create an application and copy its token.');
		case 'pushover':
			return tf(
				'channels.ui.hint_pushover',
				'Your user key is on the Pushover dashboard. Create an application there to get the API token.'
			);
	}
}

export function fieldLabel(kind: ChannelKind, f: ChannelField): string {
	switch (f.key) {
		case 'webhook_url':
			return tf('channels.ui.field_webhook_url', 'Webhook URL');
		case 'server':
			return tf('channels.ui.field_server', 'Server address');
		case 'topic':
			return tf('channels.ui.field_topic', 'Topic');
		case 'priority':
			return tf('channels.ui.field_priority', 'Priority');
		case 'token':
			return kind === 'gotify'
				? tf('channels.ui.field_app_token_gotify', 'Application token')
				: tf('channels.ui.field_access_token', 'Access token');
		case 'user_key':
			return tf('channels.ui.field_user_key', 'User key');
		case 'app_token':
			return tf('channels.ui.field_api_token', 'API token');
	}
}

/** The line under a field, or '' */
export function fieldHint(kind: ChannelKind, f: ChannelField, stored: boolean): string {
	if (stored)
		return f.required
			? tf('channels.ui.secret_stored', 'Saved. Leave it as it is to keep it, or paste a new one.')
			: tf(
					'channels.ui.secret_stored_optional',
					'Saved. Leave it as it is to keep it, paste a new one, or empty the field to remove it.'
				);
	if (kind === 'teams' && f.key === 'webhook_url')
		return tf(
			'channels.ui.teams_url_hint',
			'A Workflows (Power Automate) URL. The old Office 365 connector URLs no longer work.'
		);
	if (kind === 'ntfy' && f.key === 'server')
		return tf('channels.ui.ntfy_server_hint', 'Leave it empty for https://ntfy.sh.');
	if (kind === 'ntfy' && f.key === 'token')
		return tf('channels.ui.ntfy_token_hint', 'Only for a topic that needs a sign-in.');
	if (kind === 'gotify' && f.key === 'server')
		return tf(
			'channels.ui.gotify_server_hint',
			'The address of your Gotify server, such as https://gotify.example.com.'
		);
	return '';
}

/** "3 (default)" */
export function priorityLabel(n: number, f: ChannelField): string {
	return n === f.default ? tf('channels.ui.priority_default', '{n} (default)', { n: String(n) }) : String(n);
}

export function quickPickLabel(id: QuickPickId): string {
	switch (id) {
		case 'alerts':
			return tf('channels.ui.pick_alerts', 'Alerts');
		case 'help':
			return tf('channels.ui.pick_help', 'Help requests and chat');
		case 'offline':
			return tf('channels.ui.pick_offline', 'Devices going offline');
		case 'tickets':
			return tf('channels.ui.pick_tickets', 'Tickets');
	}
}

export function channelProblemText(p: ChannelProblem): string {
	switch (p) {
		case 'kind_missing':
			return tf('channels.ui.problem_kind', 'Pick a service.');
		case 'name_missing':
			return tf('channels.ui.problem_name_missing', 'Give the channel a name.');
		case 'value_missing':
			return tf('channels.ui.problem_value_missing', 'This service needs this value.');
		case 'topic_invalid':
			return tf(
				'channels.ui.problem_topic',
				'Use up to 64 letters, digits, hyphens and underscores, without spaces.'
			);
		case 'priority_invalid':
			return tf('channels.ui.problem_priority', 'Pick a priority from the list.');
		default:
			return problemText(p);
	}
}
