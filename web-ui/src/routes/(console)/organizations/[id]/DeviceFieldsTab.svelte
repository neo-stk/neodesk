<!--
  Device fields of the organization's page: the fields only its devices
  have. For the accounts that define them, the organization's owners and
  admins and the server-level roles (the page asks definesFieldsOf); the
  same section as under Settings › Device fields (ScopeSection).
-->
<script lang="ts">
	import type { FieldList } from '#lib/api/deviceFields.ts';
	import type { Organization } from '#lib/api/orgs.ts';
	import ScopeSection from '#lib/devicefields/ScopeSection.svelte';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';

	interface Props {
		org: Organization;
		list: FieldList;
		onchange: (list: FieldList) => void;
		onreload: () => Promise<void>;
	}

	let { org, list, onchange, onreload }: Props = $props();

	const name = $derived(org.name || org.id);
</script>

<ScopeSection
	id="org-device-fields"
	orgId={org.id}
	title={t('customfields.tab_title')}
	scopeName={name}
	description={tf(
		'customfields.org_desc',
		'Only the devices of {org} have these fields, and only its members and the server-level roles see them.',
		{ org: name }
	)}
	{list}
	{onchange}
	{onreload}
/>
