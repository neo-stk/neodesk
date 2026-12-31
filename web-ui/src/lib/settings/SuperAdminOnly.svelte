<!--
  Settings that only a super admin saves (who signs in and with which
  role, the mail server): everyone else who may open the page reads them,
  with every control inside off and one line that says why. `note` false
  leaves the line out where the page has said it already.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { session } from '#lib/state/session.svelte.ts';
	import Notice from '#lib/ui/Notice.svelte';

	let { note = true, children }: { note?: boolean; children: Snippet } = $props();
</script>

{#if session.isSuperAdmin}
	{@render children()}
{:else}
	{#if note}<Notice message={t('api_errors.only_super_admin_change_settings')} />{/if}
	<fieldset disabled>{@render children()}</fieldset>
{/if}

<style>
	/* It only turns the controls off: the page's layout goes through it */
	fieldset {
		display: contents;
	}
</style>
