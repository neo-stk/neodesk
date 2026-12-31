<!--
  Devices › Add devices › Quick setup (/devices/add?tab=invites):
  the single starting point for installing NeoDesk Companion on new devices.
  - Card 1 (enrollment.approve): inline one-click install link creator
    (name + optional folder, advanced options folded in a Disclosure),
    immediate link + email + QR + copyable one-line commands (Windows
    PowerShell & macOS/Linux), live JoinGuide, and open invites with Revoke.
  - Card 2 (#silent-install, enrollment.manage): 1-click silent Windows MSI
    rollout (auto-creates a rollout token if none is entered), copyable
    one-line PowerShell MSI command using download_url, installer (.zip)
    download, inline "Import latest Companion release" when missing, and
    collapsed advanced MSI properties / custom token input.
  - Compact bottom bar: jump to pairing an already-installed Companion and
    copyable self-service /portal link.
-->
<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import { importRelease } from '#lib/api/companion.ts';
	import type { Folder } from '#lib/api/devices.ts';
	import {
		createInvite,
		getInvite,
		getOnboardStatus,
		listInvites,
		mailInvite,
		revokeInvite,
		type Invite,
		type InviteDetail,
		type NewInvite,
		type OnboardStatus
	} from '#lib/api/onboard.ts';
	import {
		downloadInstaller,
		getSilentInstallSetup,
		type SilentInstallSetup
	} from '#lib/api/silent-install.ts';
	import { createToken, type NewToken } from '#lib/api/tokens.ts';
	import type { KeyRequest } from '#lib/api/key-request.ts';
	import KeyRequestLines from '#lib/devices/KeyRequestLines.svelte';
	import { approveNewKey } from '#lib/devices/actions.svelte.ts';
	import { formatDateTime, formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import CodeResult from '#lib/onboard/CodeResult.svelte';
	import { FOLLOW_MS, nextDevice } from '#lib/onboard/guide.ts';
	import { inviteBody, LIFETIMES, UNLIMITED_USES, USES } from '#lib/onboard/invite.ts';
	import JoinGuide from '#lib/onboard/JoinGuide.svelte';
	import { onRefresh } from '#lib/shell/page.svelte.ts';
	import { poll } from '#lib/state/live.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import CodeBlock from '#lib/ui/CodeBlock.svelte';
	import Disclosure from '#lib/ui/Disclosure.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Input from '#lib/ui/Input.svelte';
	import ListRow from '#lib/ui/ListRow.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import RowList from '#lib/ui/RowList.svelte';
	import Select, { type SelectOption } from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import ValueField from '#lib/ui/ValueField.svelte';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import { folderOptions as placeFolderOptions, loadPlaces, type Places } from './placement.ts';
	import {
		ARCH_LABEL,
		MSI_NAME,
		installCommand,
		msiValue,
		properties,
		tokenLooksRight
	} from './silent-install-command.ts';
	import TokenDialog from './TokenDialog.svelte';

	let { focusSilent = false }: { focusSilent?: boolean } = $props();

	const canApprove = can('enrollment.approve');
	const canManage = can('enrollment.manage');
	const isAdmin = can('server.config');
	const uid = $props.id();

	/* ── Card 1: Install links (enrollment.approve) ── */

	let places = $state<Places>({ folders: [], orgs: [] });
	const folders = $derived<Folder[]>(places.folders);
	let name = $state('');
	let folder = $state<number>(0);
	let email = $state('');
	let hours = $state<number>(168);
	let uses = $state<number>(1);
	let creating = $state(false);
	let inviteError = $state('');
	let made = $state<NewInvite | null>(null);
	let status = $state<OnboardStatus | null>(null);
	let invites = $state.raw<Invite[]>([]);
	let revoking = $state('');
	let detail = $state<InviteDetail | null>(null);
	let walked = $state<Set<string>>(new Set());
	let finished = $state<{ name: string; folder: string } | null>(null);
	let keyApproved = $state('');
	let approving = $state(false);

	$effect(() => {
		const id = made?.invite.id;
		if (!id) return;
		return poll(
			async () => {
				detail = await getInvite(id);
			},
			{ every: FOLLOW_MS, immediate: true, essential: true }
		);
	});

	const guiding = $derived(nextDevice(detail, walked));
	const refused = $derived(detail?.refused ?? null);
	const usesLeft = $derived(detail ? detail.invite.uses_left : (made?.invite.uses_left ?? 0));

	const folderOptions = $derived<SelectOption<number>[]>([
		{ value: 0, label: t('onboard.invite.no_folder') },
		...folders.map((f) => ({ value: f.id, label: f.name }))
	]);
	const lifetimeOptions = $derived<SelectOption<number>[]>(
		LIFETIMES.map((h) => ({ value: h, label: t(`onboard.invite.lifetime_${h}`) }))
	);
	const usesOptions = $derived<SelectOption<number>[]>(
		USES.map((n) => ({
			value: n,
			label:
				n === 1
					? t('onboard.invite.uses_once')
					: n === UNLIMITED_USES
						? t('onboard.invite.uses_unlimited')
						: t('onboard.invite.uses_n', { count: formatNumber(n) })
		}))
	);

	function why(err: unknown): string {
		if (err instanceof ApiError && err.code) return t(`onboard.errors.${err.code}`);
		return t('onboard.invite.create_failed');
	}

	async function refreshInvites() {
		if (!canApprove) return;
		try {
			invites = await listInvites();
		} catch {
			/* extra list */
		}
	}

	async function create(e?: SubmitEvent) {
		e?.preventDefault();
		if (creating) return;
		creating = true;
		inviteError = '';
		try {
			made = await createInvite(inviteBody({ name, folder, email: status?.mail ? email : '', hours, uses }));
			void refreshInvites();
		} catch (err) {
			inviteError = why(err);
		} finally {
			creating = false;
		}
	}

	async function mail(to: string) {
		if (!made) return;
		await mailInvite(made.invite.id, made.code, to);
	}

	async function revoke(inv: Invite) {
		revoking = inv.id;
		try {
			await revokeInvite(inv.id);
			invites = invites.filter((i) => i.id !== inv.id);
			if (made?.invite.id === inv.id) made = null;
			toast.success(t('onboard.invite.revoked'));
		} catch (err) {
			toast.error(why(err));
		} finally {
			revoking = '';
		}
	}

	function another() {
		made = null;
		detail = null;
		walked = new Set();
		finished = null;
		keyApproved = '';
		name = '';
		email = '';
	}

	function walkedThrough(device: string, result: { name: string; folder: string }) {
		walked = new Set([...walked, device]);
		finished = result;
	}

	async function approveKey(device: string, key: KeyRequest) {
		approving = true;
		try {
			if (await approveNewKey({ id: device }, key)) keyApproved = device;
		} finally {
			approving = false;
		}
	}

	const usesLine = (inv: Invite) =>
		inv.max_uses > 1 && inv.max_uses < UNLIMITED_USES
			? t('onboard.invite.uses_left', {
					left: formatNumber(inv.uses_left),
					count: formatNumber(inv.max_uses)
				})
			: '';

	/* ── Card 2: Silent Windows rollout (enrollment.manage) ── */

	let setup = $state.raw<SilentInstallSetup | null>(null);
	let silentError = $state('');
	let silentToken = $state('');
	let silentFolder = $state('0');
	let silentArch = $state('x86_64');
	let creatingTokenDialog = $state(false);
	let generatingRollout = $state(false);
	let importingRelease = $state(false);
	let downloadingZip = $state(false);
	let silentStatus = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' }>({
		message: '',
		tone: 'neutral'
	});

	async function loadSilent() {
		if (!canManage) return;
		try {
			setup = await getSilentInstallSetup();
			silentError = '';
			const archs = setup.release?.packages.map((p) => p.arch) ?? [];
			if (archs.length && !archs.includes(silentArch)) silentArch = archs[0] ?? 'x86_64';
		} catch (err) {
			silentError = err instanceof Error && err.message ? err.message : t('errors.server_error');
		}
	}

	onMount(() => {
		void loadPlaces().then((p) => (places = p));
		if (canApprove) {
			void getOnboardStatus()
				.then((s) => (status = s))
				.catch(() => {});
			void refreshInvites();
		}
		void loadSilent().then(async () => {
			if (focusSilent) {
				await tick();
				document.getElementById('silent-install')?.scrollIntoView({ block: 'start' });
			}
		});
	});
	$effect(() =>
		onRefresh(() => {
			void refreshInvites();
			void loadSilent();
		})
	);

	const tokenOk = $derived(tokenLooksRight(silentToken));
	const selectedPkg = $derived(
		setup?.release?.packages.find((p) => p.arch === silentArch) ?? setup?.release?.packages[0] ?? null
	);
	const msiValues = $derived({
		idServer: setup?.server.id_server ?? '',
		key: setup?.server.key ?? '',
		api: setup?.server.api_server ?? '',
		token: tokenOk ? silentToken.trim() : '',
		group: Number(silentFolder) || 0
	});
	const rawMsiCommand = $derived(installCommand(msiValues));
	const msiProps = $derived(properties(msiValues));
	const psRolloutCommand = $derived.by(() => {
		if (!tokenOk) return '';
		const downloadUrl = selectedPkg?.download_url ?? '';
		if (!downloadUrl) return '';
		const absUrl = /^https?:\/\//i.test(downloadUrl)
			? downloadUrl
			: `${typeof location !== 'undefined' ? location.origin : ''}${downloadUrl}`;
		const psArgs = properties(msiValues)
			.map((p) => `'${`${p.name}=${msiValue(p.value)}`.replaceAll("'", "''")}'`)
			.join(', ');
		const escUrl = absUrl.replaceAll("'", "''");
		return `$m="$env:TEMP\\${MSI_NAME}"; Invoke-WebRequest -UseBasicParsing '${escUrl}' -OutFile $m; Start-Process msiexec.exe -Wait -ArgumentList '/i', $m, '/qn', ${psArgs}; Remove-Item $m -Force`;
	});
	const silentFolderChoices = $derived(placeFolderOptions(places.folders, t('onboard.invite.no_folder')));
	const archChoices = $derived(
		(setup?.release?.packages ?? []).map((p) => ({ value: p.arch, label: t(ARCH_LABEL[p.arch] ?? p.arch) }))
	);

	async function generateRollout() {
		if (generatingRollout) return;
		generatingRollout = true;
		silentStatus = { message: '', tone: 'neutral' };
		try {
			if (!tokenOk) {
				const madeToken = await createToken({
					name: 'Silent rollout',
					max_uses: 100,
					note: '',
					expires_in_seconds: 30 * 86400,
					folder_id: Number(silentFolder) || 0,
					kind: 'rollout'
				});
				if (!madeToken?.token) throw new Error(t('errors.server_error'));
				silentToken = madeToken.token;
			}
			silentStatus = { message: t('silent_install.token_filled'), tone: 'ok' };
		} catch (err) {
			silentStatus = {
				message: err instanceof Error && err.message ? err.message : t('errors.server_error'),
				tone: 'error'
			};
		} finally {
			generatingRollout = false;
		}
	}

	async function importCompanion() {
		if (importingRelease) return;
		importingRelease = true;
		silentStatus = { message: '', tone: 'neutral' };
		try {
			await importRelease();
			await loadSilent();
			silentStatus = { message: t('companion.imported'), tone: 'ok' };
		} catch (err) {
			silentStatus = {
				message: err instanceof Error && err.message ? err.message : t('errors.server_error'),
				tone: 'error'
			};
		} finally {
			importingRelease = false;
		}
	}

	async function downloadZip() {
		if (downloadingZip || !tokenOk) return;
		downloadingZip = true;
		silentStatus = { message: t('silent_install.downloading'), tone: 'neutral' };
		try {
			const { blob, filename } = await downloadInstaller({
				token: silentToken.trim(),
				group: msiValues.group,
				arch: silentArch
			});
			const url = URL.createObjectURL(blob);
			const a = document.createElement('a');
			a.href = url;
			a.download = filename;
			a.click();
			setTimeout(() => URL.revokeObjectURL(url), 0);
			silentStatus = { message: t('silent_install.downloaded'), tone: 'ok' };
		} catch (err) {
			silentStatus = {
				message: err instanceof ApiError || err instanceof Error ? err.message : t('errors.server_error'),
				tone: 'error'
			};
		} finally {
			downloadingZip = false;
		}
	}

	function tokenFromDialog(madeToken: NewToken | null) {
		creatingTokenDialog = false;
		if (madeToken?.token) {
			silentToken = madeToken.token;
			silentStatus = { message: t('silent_install.token_filled'), tone: 'ok' };
		}
	}

	const portalUrl = $derived(
		`${(status?.console.base || (typeof location !== 'undefined' ? location.origin : '')).replace(/\/+$/, '')}/portal`
	);
</script>

<div class="add-tab quick-setup-page">
	{#if canApprove}
		<section class="section" aria-labelledby="{uid}-invite-title">
			<div class="section-head">
				<h2 id="{uid}-invite-title">{t('devices_add.invite_title')}</h2>
			</div>
			<p class="section-note">{t('devices_add.invite_note')}</p>

			{#if made && guiding}
				{#key guiding.id}
					<JoinGuide device={guiding} {folders} onfinish={(r) => walkedThrough(guiding.id, r)} />
				{/key}
			{:else if made && finished && !usesLeft}
				<p class="finished">{t('onboard.guide.finished', { name: finished.name })}</p>
				<p class="hint">
					{finished.folder
						? t('onboard.guide.finished_folder', { folder: finished.folder })
						: t('onboard.guide.finished_plain')}
				</p>
				<div class="form-actions">
					<Button flush onclick={another}>{t('onboard.invite.another')}</Button>
				</div>
			{:else if made}
				{#if refused && refused.reason === 'key_changed'}
					<Notice tone="warning" title={t('onboard.guide.key_changed')}>
						{#if keyApproved === refused.device_id || !refused.new_key}
							<p>{t('onboard.guide.key_approved')}</p>
						{:else}
							{@const key = refused.new_key}
							<KeyRequestLines id={refused.device_id} request={key} />
							<p>{t('onboard.guide.key_changed_hint')}</p>
							<Button size="sm" busy={approving} onclick={() => void approveKey(refused.device_id, key)}
								>{t('onboard.guide.approve_key')}</Button
							>
						{/if}
					</Notice>
				{:else if refused}
					<Notice tone="warning" message={t('onboard.guide.refused', { id: refused.device_id })} />
				{/if}
				<CodeResult
					link={made.link}
					code={made.code}
					commandBase={status?.console.base || ''}
					displayCode={made.display_code}
					https={status?.console.https ?? made.link.startsWith('https:')}
					mail={status?.mail ?? false}
					email={made.invite.email}
					mailed={made.mailed}
					mailError={made.mail_error}
					onmail={mail}
				/>
				<div class="form-actions">
					<Button flush onclick={another}>{t('onboard.invite.another')}</Button>
				</div>
			{:else}
				<form class="invite-form" onsubmit={create} novalidate>
					<div class="compact-row">
						<Field label={t('onboard.invite.name')}>
							{#snippet children(f)}
								<Input {...f} width="medium" maxlength={64} autocomplete="off" bind:value={name} />
							{/snippet}
						</Field>
						{#if folders.length}
							<Field label={t('onboard.invite.folder')}>
								{#snippet children(f)}<Select {...f} options={folderOptions} bind:value={folder} />{/snippet}
							</Field>
						{/if}
						<Button type="submit" variant="primary" icon={ICONS.add} busy={creating}>
							{t('onboard.invite.create')}
						</Button>
					</div>
					<Disclosure title={t('onboard.invite.section')} level={3}>
						<div class="more-fields">
							{#if status?.mail}
								<Field label={t('onboard.invite.email')} hint={t('onboard.invite.email_hint')}>
									{#snippet children(f)}
										<Input {...f} type="email" width="host" autocomplete="off" bind:value={email} />
									{/snippet}
								</Field>
							{/if}
							<Field label={t('onboard.invite.lifetime')}>
								{#snippet children(f)}<Select {...f} options={lifetimeOptions} bind:value={hours} />{/snippet}
							</Field>
							<Field label={t('onboard.invite.uses')}>
								{#snippet children(f)}<Select {...f} options={usesOptions} bind:value={uses} />{/snippet}
							</Field>
						</div>
					</Disclosure>
					{#if inviteError}<Notice tone="danger" message={inviteError} />{/if}
				</form>
			{/if}

			{#if invites.length}
				<Disclosure title={t('onboard.invite.open_title')} meta={String(invites.length)} level={3}>
					<RowList label={t('onboard.invite.open_title')}>
						{#each invites as inv (inv.id)}
							<ListRow
								title={inv.name || inv.email || t('onboard.invite.unnamed')}
								sub={[
									inv.folder_name,
									t('onboard.invite.until', { date: formatDateTime(inv.expires_at) }),
									usesLine(inv)
								]
									.filter(Boolean)
									.join(', ')}
							>
								{#snippet end()}
									<Button
										size="sm"
										variant="danger-quiet"
										busy={revoking === inv.id}
										onclick={() => void revoke(inv)}>{t('onboard.invite.revoke')}</Button
									>
								{/snippet}
							</ListRow>
						{/each}
					</RowList>
				</Disclosure>
			{/if}
		</section>
	{/if}

	{#if canManage}
		<section class="section" id="silent-install" aria-labelledby="{uid}-silent-title">
			<div class="section-head">
				<h2 id="{uid}-silent-title">{t('devices_add.tab_silent_install')}</h2>
			</div>
			<p class="section-note">{t('silent_install.token_note')}</p>

			{#if silentError}
				<States kind="error" message={silentError} onretry={() => void loadSilent()} />
			{:else if !setup}
				<States kind="loading" />
			{:else if !setup.release}
				<Notice tone="warning">
					{t('silent_install.no_release')}
				</Notice>
				<div class="form-actions">
					{#if isAdmin}
						<Button
							variant="primary"
							icon={ICONS.download}
							busy={importingRelease}
							onclick={() => void importCompanion()}
						>
							{t('silent_install.import_latest')}
						</Button>
					{/if}
					<Button href={link('/devices/add?tab=companion')}>{t('nav.companion')}</Button>
					<FormStatus message={silentStatus.message} tone={silentStatus.tone} />
				</div>
			{:else}
				<div class="compact-row">
					{#if places.folders.length}
						<Field label={t('onboard.invite.folder')}>
							{#snippet children(f)}
								<Select {...f} width="medium" options={silentFolderChoices} bind:value={silentFolder} />
							{/snippet}
						</Field>
					{/if}
					{#if archChoices.length > 1}
						<Field label={t('silent_install.arch')}>
							{#snippet children(f)}
								<Select {...f} width="medium" options={archChoices} bind:value={silentArch} />
							{/snippet}
						</Field>
					{/if}
					<Button
						variant="primary"
						icon={ICONS.terminal}
						busy={generatingRollout}
						onclick={() => void generateRollout()}
					>
						{t('silent_install.generate_rollout')}
					</Button>
					{#if tokenOk}
						<Button icon="download" busy={downloadingZip} onclick={() => void downloadZip()}>
							{t('silent_install.download')}
						</Button>
					{/if}
				</div>
				<FormStatus message={silentStatus.message} tone={silentStatus.tone} />

				{#if tokenOk && psRolloutCommand}
					<CodeBlock code={psRolloutCommand} title={t('silent_install.powershell_command')} />
				{:else if tokenOk}
					<CodeBlock code={rawMsiCommand} title={t('silent_install.command')} />
				{/if}

				<Disclosure title={t('silent_install.properties_title')} level={3}>
					<div class="more-fields">
						<Field
							label={t('silent_install.token')}
							hint={t('silent_install.token_hint')}
							error={silentToken.trim() && !tokenOk ? t('silent_install.token_invalid') : undefined}
						>
							{#snippet children(f)}
								<Input {...f} width="host" autocomplete="off" spellcheck={false} bind:value={silentToken} />
							{/snippet}
						</Field>
						<div class="form-actions">
							<Button flush icon="add" onclick={() => (creatingTokenDialog = true)}>
								{t('silent_install.create_rollout')}
							</Button>
						</div>
						<CodeBlock code={rawMsiCommand} title={t('silent_install.command')} />
						<dl class="facts silent-install-props">
							{#each msiProps as p (p.name)}
								<dt><code>{p.name}</code></dt>
								<dd><ValueField value={p.value} label={p.name} hidden={p.name === 'TOKEN'} /></dd>
							{/each}
						</dl>
					</div>
				</Disclosure>
			{/if}
		</section>
	{/if}

	<section class="section bottom-bar" aria-label={t('portal.self_service_title')}>
		<div class="bar-links">
			{#if canApprove}
				<Button flush icon="pin" href={link('/devices/add?tab=tokens&pair=1')}>
					{t('devices_add.pair_existing_companion')}
				</Button>
			{/if}
			<div class="portal-field">
				<span class="portal-label">{t('portal.self_service_title')}</span>
				<ValueField value={portalUrl} label={t('portal.self_service_title')} />
			</div>
		</div>
	</section>
</div>

{#if creatingTokenDialog}
	<TokenDialog
		token={null}
		kind="rollout"
		onclose={() => (creatingTokenDialog = false)}
		onsaved={tokenFromDialog}
	/>
{/if}

<style>
	#silent-install {
		scroll-margin-top: calc(var(--topbar-h, 56px) + var(--space-4));
	}
	.invite-form,
	.more-fields {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
	.compact-row {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: var(--space-2) var(--space-3);
	}
	.compact-row :global(.form-group) {
		margin-bottom: 0;
	}
	.form-actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2) var(--space-3);
	}
	.finished {
		margin: 0;
		font-weight: 600;
	}
	.hint {
		margin: 0;
		color: var(--text-muted);
	}
	.quick-setup-page :global(.code-block) {
		white-space: pre-wrap;
		word-break: break-all;
	}
	.facts.silent-install-props {
		grid-template-columns: minmax(0, 1fr);
	}
	.silent-install-props dt {
		min-height: 0;
		padding-bottom: 0;
		border-bottom: 0;
	}
	.silent-install-props dd {
		padding-top: var(--space-1);
	}
	.bottom-bar {
		padding-top: var(--space-4);
		border-top: 1px solid var(--rule);
	}
	.bar-links {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-3) var(--space-6);
	}
	.portal-field {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
		min-width: 0;
	}
	.portal-label {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
</style>
