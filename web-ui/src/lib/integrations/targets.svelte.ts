/**
 * The targets of Settings › Integrations, loaded once for the whole tab:
 * the webhooks and the notification channels share the routes and are
 * told apart by kind. The tab's notice reads every kind; each section
 * reads its own and calls put/drop after a change, so the notice follows
 * without loading again. The organizations and device groups a target can
 * be scoped to load once too, for both sheets.
 */

import { listDeviceGroups } from '#lib/api/devices.ts';
import { listEventTypes, listTargets, type Target } from '#lib/api/integrations.ts';
import { listOrgs } from '#lib/api/orgs.ts';
import { t } from '#lib/i18n/i18n.svelte.ts';
import { errorText } from '#lib/util/error-text.ts';
import type { ScopeChoice, ScopeErrors } from './ScopeFields.svelte';

export class IntegrationTargets {
	targets = $state.raw<Target[]>([]);
	/** The events a target can subscribe to, in the server's order */
	events = $state.raw<string[]>([]);
	loaded = $state(false);
	error = $state('');
	orgs = $state.raw<ScopeChoice[]>([]);
	groups = $state.raw<ScopeChoice[]>([]);
	/** Why a scope list couldn't be read */
	scopeErrors = $state.raw<ScopeErrors>({ organization: '', device_group: '' });

	async load(): Promise<void> {
		try {
			const [targets, events] = await Promise.all([listTargets(), listEventTypes()]);
			this.targets = targets;
			this.events = events;
			this.error = '';
			this.loaded = true;
		} catch (err) {
			this.error = errorText(err, t('errors.server_error'));
		}
	}

	/** The scope lists; one that can't be read stays as it was (a stored scope still shows by its id) */
	async loadScopes(): Promise<void> {
		const [orgs, groups] = await Promise.allSettled([listOrgs(), listDeviceGroups()]);
		if (orgs.status === 'fulfilled') this.orgs = orgs.value.map((o) => ({ id: o.id, name: o.name || o.id }));
		if (groups.status === 'fulfilled')
			this.groups = groups.value
				// Only groups the server stores have an id a scope can name (folders don't)
				.filter((g) => g.id !== undefined && g.id !== null && /^\d+$/.test(String(g.id)))
				.map((g) => ({ id: String(g.id), name: g.name || g.guid || String(g.id) }));
		const why = (x: PromiseSettledResult<unknown>) =>
			x.status === 'rejected' ? errorText(x.reason, t('errors.server_error')) : '';
		this.scopeErrors = { organization: why(orgs), device_group: why(groups) };
	}

	ofKind(...kinds: string[]): Target[] {
		return this.targets.filter((x) => kinds.includes(x.kind));
	}

	/** A new or changed target, as the server answered it */
	put(target: Target): void {
		const at = this.targets.findIndex((x) => x.id === target.id);
		this.targets = at < 0 ? [...this.targets, target] : this.targets.map((x, i) => (i === at ? target : x));
	}

	drop(id: string): void {
		this.targets = this.targets.filter((x) => x.id !== id);
	}
}
