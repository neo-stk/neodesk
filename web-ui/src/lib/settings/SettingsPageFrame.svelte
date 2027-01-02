<!--
  A page of settings forms that is not a tab of Settings: the Server
  section's Backups, Updates and Configuration files, and Your account. It
  does for one page what the Settings page does for its tabs: the title
  and its sentence, the check for the permission it needs (anyone else
  sees the no-access view; Your account needs none), a #<id> in the
  address scrolls to that setting and marks it (lib/settings/reveal.ts,
  also when the top bar search jumps here), and leaving with unsaved
  changes asks first (lib/settings/dirty.ts).
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { page } from '$app/state';
	import { beforeNavigate, goto } from '$app/navigation';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import { setPageTitle } from '#lib/shell/page.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import { confirmDiscard } from './discard.ts';
	import { warnOnLeave } from '#lib/ui/form.svelte.ts';
	import { anyDirty, mayLeave } from '#lib/settings/dirty.ts';
	import { followHash } from './follow.svelte.ts';
	import { clearAllReveals, onControlChange } from './reveal.ts';

	interface Props {
		title: string;
		description: string;
		/** The permission the page needs; '' for every account (Your account) */
		need?: string;
		/** Decides access instead of `need` (Roles and permissions: super admins only) */
		allowed?: boolean;
		/** Use the whole width (the configuration file editor) */
		wide?: boolean;
		/** A name for the page in tests and styles */
		id: string;
		children: Snippet;
	}

	let {
		title,
		description,
		need = 'server.config',
		allowed: allowedProp,
		wide = false,
		id,
		children
	}: Props = $props();

	const allowed = $derived(allowedProp ?? (need === '' || can(need)));

	$effect(() => setPageTitle(title));

	/* ── #<id>: scroll to the setting and mark it ── */

	followHash(() => (allowed ? page.url.hash : null));
	$effect(() => () => clearAllReveals());

	// A switch that changes ends the "shown for the search" state of what it controls
	$effect(() => {
		const onChange = (e: Event) => onControlChange(e.target);
		document.addEventListener('change', onChange);
		return () => document.removeEventListener('change', onChange);
	});

	/* ── Unsaved changes ── */

	$effect(() => warnOnLeave(anyDirty));

	let leaving = false;
	/** Where the page goes once it may be left; set while that is being decided */
	let leaveTo: URL | null = null;
	beforeNavigate((nav) => {
		if (leaving || nav.willUnload || !nav.to || !anyDirty()) return;
		const to = nav.to.url;
		// Only the #id changes: nothing is lost
		if (to.pathname === page.url.pathname && to.search === page.url.search) return;
		nav.cancel();
		if (leaveTo) {
			leaveTo = to;
			return;
		}
		leaveTo = to;
		void mayLeave(confirmDiscard).then((ok) => {
			const target = leaveTo;
			leaveTo = null;
			if (!ok || !target) return;
			leaving = true;
			// The address the person chose, as it was
			// eslint-disable-next-line svelte/no-navigation-without-resolve
			void goto(target.pathname + target.search + target.hash).finally(() => (leaving = false));
		});
	});
</script>

{#if !allowed}
	<NoAccess />
{:else}
	<div class={['page', 'settings-page', wide ? 'is-wide' : 'settings-page-frame']} data-page={id}>
		<div class="page-head">
			<h1>{title}</h1>
			<p class="page-description">{description}</p>
		</div>
		{@render children()}
	</div>
{/if}

<style>
	.settings-page-frame {
		max-width: calc(2 * var(--measure) + var(--side-w) + 2 * var(--space-7));
	}

	/* A setting reached from the search or a link: outlined for a moment (reveal.ts),
	   as on the Settings page */
	.settings-page
		:global(
			:is(
				.setting-row,
				.form-group,
				.check-field,
				.choice,
				.facts,
				.settings-subgroup,
				.section,
				.danger-zone
			)
		) {
		outline: 2px solid transparent;
		outline-offset: 4px;
		transition: outline-color var(--motion);
	}
	.settings-page :global(.is-found) {
		outline-color: var(--accent);
		border-radius: var(--radius);
	}
</style>
