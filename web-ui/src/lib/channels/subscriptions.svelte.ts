/**
 * The notification channels that subscribe to one event type, for the
 * settings forms that offer them next to their mail (help requests:
 * help_request.opened, chat: chat.waiting). Needs server.config.
 *
 *   const subs = new Subscriptions('chat.waiting');
 *   const ids = await subs.load();      // the ticked channels; [] when they failed (subs.error)
 *   await subs.save(pickedIds);         // PATCHes each channel whose tick changed
 *
 * Saving changes only that one type in each channel's events; channels
 * whose tick stayed are not sent. After a save the channels' events are
 * kept as the server has them, so the next save compares with those.
 */

import { patchChannelEvents, type ChannelName, type ChannelTarget } from '#lib/api/channels.ts';
import { listTargets } from '#lib/api/integrations.ts';
import { t } from '#lib/i18n/i18n.svelte.ts';
import { CHANNEL_KINDS } from '#lib/integrations/channels.ts';
import { eventPatches, subscribed } from './model.ts';

export const HELP_REQUEST_OPENED = 'help_request.opened';
export const CHAT_WAITING = 'chat.waiting';

export class Subscriptions {
	/** The channels with their events; null until loaded */
	targets = $state.raw<ChannelTarget[] | null>(null);
	/** Why they could not be loaded */
	error = $state('');

	constructor(readonly type: string) {}

	/** The channels by name, as the other pickers list them */
	get channels(): ChannelName[] | null {
		return (
			this.targets &&
			[...this.targets].sort((a, b) => a.name.toLowerCase().localeCompare(b.name.toLowerCase()))
		);
	}

	/** Loads the channels; answers the ids of those that subscribe to the type */
	async load(signal?: AbortSignal): Promise<string[]> {
		try {
			this.targets = await listTargets([...CHANNEL_KINDS], signal);
			this.error = '';
			return subscribed(this.targets, this.type);
		} catch (err) {
			this.error = `${t('channels.pick.load_failed')} ${err instanceof Error ? err.message : ''}`.trim();
			return [];
		}
	}

	/** The picked channels by name, for the list of changes */
	names(ids: readonly string[]): string {
		const name = (id: string) => this.targets?.find((c) => c.id === id)?.name ?? t('channels.pick.deleted');
		return ids.map(name).join(', ') || t('channels.notify.none');
	}

	/** Subscribes the picked channels and unsubscribes the others; throws the first refusal */
	async save(picked: readonly string[]): Promise<void> {
		const targets = this.targets;
		if (!targets) return;
		const patches = eventPatches(targets, this.type, picked);
		const { failed, error } = await patchChannelEvents(patches);
		const done = patches.filter((p) => !failed.includes(p.id));
		this.targets = targets.map((c) => {
			const p = done.find((x) => x.id === c.id);
			return p ? { ...c, events: p.events } : c;
		});
		if (failed.length) throw error instanceof Error ? error : new Error(String(error ?? ''));
	}
}
