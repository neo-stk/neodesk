<!--
  "Add a computer" (Devices, enrollment.approve), a side sheet. It opens
  with the download ready: NeoDesk Companion for this computer (NeoDesk
  Desktop where the Companion has no package), which already knows this
  server, and the link to send to someone else. Nobody
  fills in a form first. The invite behind it works 7 days on any number
  of computers, which join approved. A folder is the only choice shown;
  how long and how often it works and sending it by mail are under
  Options, and changing a choice makes a new invite. The sheet keeps its
  invite for the browser tab (invite.ts), so opening it again shows the
  same download. The open invites are listed below with Revoke.

  The sheet then follows the join (guide.ts): it says it is still waiting,
  offers Approve new key for a computer that came back with another key,
  and once a computer joined walks through its first steps (JoinGuide).
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import type { Folder } from '#lib/api/devices.ts';
	import { ApiError } from '#lib/api/client.ts';
	import {
		createInvite,
		getInvite,
		getOnboardStatus,
		getPublicCode,
		listInvites,
		mailInvite,
		revokeInvite,
		type Invite,
		type InviteDetail,
		type NewInvite,
		type OnboardStatus,
		type PublicCode
	} from '#lib/api/onboard.ts';
	import type { KeyRequest } from '#lib/api/key-request.ts';
	import KeyRequestLines from '#lib/devices/KeyRequestLines.svelte';
	import { approveNewKey } from '#lib/devices/actions.svelte.ts';
	import OsIcon from '#lib/devices/OsIcon.svelte';
	import { formatBytes, formatDateTime, formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { detectComputer } from '#lib/public/detect.ts';
	import {
		APP_NAMES,
		downloadLabel,
		downloadTitle,
		mainAction,
		otherDownloads,
		pageApp
	} from '#lib/public/onboard.ts';
	import Button from '#lib/ui/Button.svelte';
	import CodeBlock from '#lib/ui/CodeBlock.svelte';
	import Disclosure from '#lib/ui/Disclosure.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Input from '#lib/ui/Input.svelte';
	import ListRow from '#lib/ui/ListRow.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import RowList from '#lib/ui/RowList.svelte';
	import SegmentedFilter from '#lib/ui/SegmentedFilter.svelte';
	import Select, { type SelectOption } from '#lib/ui/Select.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import States from '#lib/ui/States.svelte';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import ValueField from '#lib/ui/ValueField.svelte';
	import { poll } from '#lib/state/live.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import { deviceLabel, FOLLOW_MS, nextDevice } from './guide.ts';
	import { inviteBody, keepInvite, keptInvite, LIFETIMES, UNLIMITED_USES, USES } from './invite.ts';
	import JoinGuide from './JoinGuide.svelte';

	interface Props {
		folders: readonly Folder[];
		onclose: () => void;
	}

	let { folders, onclose }: Props = $props();

	const mine = detectComputer(navigator.userAgent);

	let open = $state(true);
	let folder = $state<number>(0);
	let hours = $state<number>(168);
	let uses = $state<number>(UNLIMITED_USES);
	/** Until the first invite is there or failed */
	let starting = $state(true);
	let creating = $state(false);
	let error = $state('');
	let made = $state<NewInvite | null>(null);
	/** What the invite's page offers: the downloads and the commands */
	let offer = $state<PublicCode | null>(null);
	let offerFailed = $state(false);
	let cmdOs = $state<'windows' | 'unix'>('windows');
	let to = $state('');
	let sending = $state(false);
	let mailStatus = $state<{ message: string; tone: 'neutral' | 'ok' | 'error' }>({
		message: '',
		tone: 'neutral'
	});
	let status = $state<OnboardStatus | null>(null);
	let invites = $state.raw<Invite[]>([]);
	let revoking = $state('');
	/** What happened with the made invite, followed while the sheet is open */
	let detail = $state<InviteDetail | null>(null);
	/** The computers walked through in this sheet, and the last one's result */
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
			// The dialog waits for the computer: this keeps going while live updates are paused
			{ every: FOLLOW_MS, immediate: true, essential: true }
		);
	});

	const guiding = $derived(nextDevice(detail, walked));
	const refused = $derived(detail?.refused ?? null);
	/** Uses the invite has left; before the first answer, those it was made with */
	const usesLeft = $derived(detail ? detail.invite.uses_left : (made?.invite.uses_left ?? 0));

	function walkedThrough(device: string, result: { name: string; folder: string }) {
		walked = new Set([...walked, device]);
		finished = result;
	}

	/** The device panel's Approve new key, with its confirmation: the key change ends the computer's tokens */
	async function approveKey(device: string, key: KeyRequest) {
		approving = true;
		try {
			if (await approveNewKey({ id: device }, key)) keyApproved = device;
		} finally {
			approving = false;
		}
	}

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

	async function refreshInvites() {
		try {
			invites = await listInvites();
		} catch {
			// The list is extra; the sheet works without it
		}
	}

	/** Show an invite: its choices, its downloads, and keep it for the tab */
	function show(next: NewInvite) {
		made = next;
		detail = null;
		walked = new Set();
		finished = null;
		keyApproved = '';
		folder = next.invite.folder_id ?? 0;
		uses = next.invite.max_uses || UNLIMITED_USES;
		mailStatus = { message: '', tone: 'neutral' };
		keepInvite(next);
		offer = null;
		offerFailed = false;
		const code = next.code;
		void getPublicCode(code)
			.then((out) => {
				if (made?.code === code) offer = out;
			})
			.catch(() => {
				if (made?.code === code) offerFailed = true;
			});
	}

	/** The tab's invite if the server still takes it */
	async function stillOpen(kept: NewInvite | null): Promise<NewInvite | null> {
		if (!kept) return null;
		try {
			const now = await getInvite(kept.invite.id);
			return now.invite.uses_left > 0 ? { ...kept, invite: now.invite } : null;
		} catch {
			return null;
		}
	}

	onMount(() => {
		void getOnboardStatus()
			.then((s) => (status = s))
			.catch(() => {});
		void refreshInvites();
		void stillOpen(keptInvite()).then(async (kept) => {
			if (kept) show(kept);
			else await create();
			starting = false;
		});
	});

	function why(err: unknown): string {
		if (err instanceof ApiError && err.code) return t(`onboard.errors.${err.code}`);
		return t('onboard.invite.create_failed');
	}

	/** Make the invite for the choices; the one it replaces is revoked unless a computer joined with it */
	async function create() {
		if (creating) return;
		creating = true;
		error = '';
		const old = made && !detail?.devices.length ? made.invite.id : '';
		try {
			show(await createInvite(inviteBody({ name: '', folder, email: '', hours, uses })));
			if (old) await revokeInvite(old).catch(() => {});
			void refreshInvites();
		} catch (err) {
			error = why(err);
			// The choices show the invite that is still there
			if (made) {
				folder = made.invite.folder_id ?? 0;
				uses = made.invite.max_uses;
			}
		} finally {
			creating = false;
		}
	}

	async function mail(e: SubmitEvent) {
		e.preventDefault();
		const address = to.trim();
		if (!made || !address || sending) return;
		sending = true;
		mailStatus = { message: t('onboard.result.sending'), tone: 'neutral' };
		try {
			await mailInvite(made.invite.id, made.code, address);
			mailStatus = { message: t('onboard.result.mailed', { to: address }), tone: 'ok' };
		} catch (err) {
			const code = err instanceof ApiError ? err.code : null;
			mailStatus = {
				message: code ? t(`onboard.errors.${code}`) : t('onboard.result.mail_failed'),
				tone: 'error'
			};
		} finally {
			sending = false;
		}
	}

	async function revoke(inv: Invite) {
		revoking = inv.id;
		try {
			await revokeInvite(inv.id);
			invites = invites.filter((i) => i.id !== inv.id);
			if (made?.invite.id === inv.id) {
				made = null;
				keepInvite(null);
			}
			toast.success(t('onboard.invite.revoked'));
		} catch (err) {
			toast.error(why(err));
		} finally {
			revoking = '';
		}
	}

	function close() {
		open = false;
		onclose();
	}

	const joinedTitle = $derived.by(() => {
		if (guiding) return t('onboard.guide.joined_title', { name: deviceLabel(guiding) });
		if (finished) return t('onboard.guide.joined_title', { name: finished.name });
		return '';
	});
	const waitingLine = $derived(
		made && !detail?.devices.length
			? t('onboard.guide.waiting', { date: formatDateTime(made.invite.expires_at) })
			: ''
	);

	/** This computer's download, or on Linux its command; the other systems' downloads below */
	const main = $derived(offer ? mainAction(offer, mine) : { kind: 'none' as const });
	/** The app the main download or command installs; a download of the other app says so */
	const named = $derived(offer ? pageApp(offer, main, mine) : 'companion');
	const others = $derived(offer ? otherDownloads(offer, main) : []);
	const archWords = $derived({ apple: t('onboard.public.mac_apple'), intel: t('onboard.public.mac_intel') });
	const fileLine = $derived(
		main.kind !== 'download'
			? ''
			: main.download.size_bytes
				? t('onboard.public.file_line', {
						file: main.download.file,
						size: formatBytes(main.download.size_bytes)
					})
				: main.download.file
	);
	const command = $derived(
		cmdOs === 'windows' ? (offer?.windows_install_command ?? '') : (offer?.install_command ?? '')
	);
	const cmdOptions = $derived([
		{ value: 'windows' as const, label: t('onboard.result.cmd_windows') },
		{ value: 'unix' as const, label: t('onboard.result.cmd_unix') }
	]);
	const insecure = $derived(!!made && !(status?.console.https ?? made.link.startsWith('https:')));
	const usesLine = (inv: Invite) =>
		inv.max_uses > 1 && inv.max_uses < UNLIMITED_USES
			? t('onboard.invite.uses_left', {
					left: formatNumber(inv.uses_left),
					count: formatNumber(inv.max_uses)
				})
			: '';
</script>

<Sheet
	bind:open
	title={joinedTitle || t('onboard.invite.title')}
	subtitle={guiding ? t('onboard.guide.joined_lead') : ''}
	status={error}
	statusTone={error ? 'error' : 'neutral'}
	{onclose}
>
	<div class="add-computer">
		{#snippet finishedLines(f: { name: string; folder: string })}
			<p class="finished">{t('onboard.guide.finished', { name: f.name })}</p>
			<p class="hint">
				{f.folder
					? t('onboard.guide.finished_folder', { folder: f.folder })
					: t('onboard.guide.finished_plain')}
			</p>
		{/snippet}
		{#snippet row(d: PublicCode['downloads'][number])}
			<ListRow title={downloadTitle(d, archWords)} sub={d.app === named ? '' : APP_NAMES[d.app]}>
				{#snippet start()}<OsIcon platform={d.os} />{/snippet}
				{#snippet end()}
					<Button size="sm" href={d.url} download={d.file}>{t('download.download')}</Button>
				{/snippet}
			</ListRow>
		{/snippet}
		{#if starting}
			<States kind="loading" />
		{:else if made && guiding}
			{#key guiding.id}
				<JoinGuide device={guiding} {folders} onfinish={(r) => walkedThrough(guiding.id, r)} />
			{/key}
		{:else if made && finished && !usesLeft}
			{@render finishedLines(finished)}
		{:else if made}
			<!-- An invite for more computers keeps its download after the first one joined -->
			{#if finished}{@render finishedLines(finished)}{/if}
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
			{#if insecure}<Notice tone="warning" message={t('onboard.result.insecure')} />{/if}

			{#if offer?.release_error || (offer && !offer.downloads.length)}
				<Notice tone="warning">
					{t('silent_install.no_release')}
					<a href={link('/devices/add?tab=companion')}>{t('nav.companion')}</a>
				</Notice>
			{:else if offerFailed}
				<Notice tone="warning" message={t('onboard.public.load_failed')} />
			{:else if !offer}
				<States kind="loading" lines={1} />
			{:else if main.kind === 'download'}
				<div class="main-action">
					<Button
						variant="primary"
						icon={ICONS.download}
						href={main.download.url}
						download={main.download.file}>{t(downloadLabel(named))}</Button
					>
					<p class="hint" dir="ltr">{fileLine}</p>
				</div>
			{:else if main.kind === 'command'}
				<CodeBlock code={main.command} title={t('onboard.public.command_title')} />
			{:else}
				<RowList label={t(downloadLabel(named))}>
					{#each others as d (d.url)}{@render row(d)}{/each}
				</RowList>
			{/if}

			<div class="block">
				<p class="label">{t('onboard.result.link')}</p>
				<ValueField value={made.link} label={t('onboard.result.link')} />
			</div>
			{#if folders.length}
				<Field label={t('onboard.invite.folder')}>
					{#snippet children(f)}
						<Select
							{...f}
							options={folderOptions}
							disabled={creating}
							bind:value={folder}
							onchange={() => void create()}
						/>
					{/snippet}
				</Field>
			{/if}
			{#if waitingLine}<p class="hint" role="status">{waitingLine}</p>{/if}

			{#if offer && main.kind !== 'none' && others.length}
				<Disclosure title={t('onboard.public.other_systems')} level={3}>
					<RowList label={t('onboard.public.other_systems')}>
						{#each others as d (d.url)}{@render row(d)}{/each}
					</RowList>
				</Disclosure>
			{/if}
			{#if offer?.downloads.length && (offer.windows_install_command || offer.install_command)}
				<Disclosure title={t('onboard.result.commands_title')} level={3}>
					<div class="commands">
						<SegmentedFilter
							label={t('onboard.result.commands_title')}
							options={cmdOptions}
							bind:value={cmdOs}
						/>
						<CodeBlock
							code={command}
							title={t(cmdOs === 'windows' ? 'onboard.result.cmd_windows' : 'onboard.result.cmd_unix')}
						/>
					</div>
				</Disclosure>
			{/if}
			<Disclosure title={t('toolkit.options')} level={3}>
				<Field label={t('onboard.invite.lifetime')}>
					{#snippet children(f)}
						<Select
							{...f}
							options={lifetimeOptions}
							disabled={creating}
							bind:value={hours}
							onchange={() => void create()}
						/>
					{/snippet}
				</Field>
				<Field label={t('onboard.invite.uses')}>
					{#snippet children(f)}
						<Select
							{...f}
							options={usesOptions}
							disabled={creating}
							bind:value={uses}
							onchange={() => void create()}
						/>
					{/snippet}
				</Field>
				{#if status?.mail}
					<form class="mail-form" onsubmit={mail} novalidate>
						<Field label={t('onboard.result.mail_to')}>
							{#snippet children(f)}
								<Input {...f} type="email" width="host" autocomplete="off" bind:value={to} />
							{/snippet}
						</Field>
						<Button type="submit" icon={ICONS.send} busy={sending} disabled={!to.trim()}
							>{t('onboard.result.send')}</Button
						>
					</form>
					<FormStatus message={mailStatus.message} tone={mailStatus.tone} />
				{/if}
			</Disclosure>
		{:else}
			<!-- The invite was revoked here, or could not be made -->
			<div>
				<Button variant="primary" busy={creating} onclick={() => void create()}
					>{t('onboard.invite.create')}</Button
				>
			</div>
		{/if}

		{#if invites.length}
			<Disclosure title={t('onboard.invite.open_title')} meta={String(invites.length)} level={3}>
				<RowList label={t('onboard.invite.open_title')}>
					{#each invites as inv (inv.id)}
						<ListRow
							title={inv.name || inv.email || inv.created_by || t('onboard.invite.unnamed')}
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
	</div>
	{#snippet footer()}
		{#if made && guiding}
			<!-- The guide has its own Back, Skip and Next -->
		{:else}
			{#if made && finished && !usesLeft}
				<Button busy={creating} onclick={() => void create()}>{t('onboard.invite.another')}</Button>
			{/if}
			<Button variant="primary" onclick={close}>{t('onboard.invite.done')}</Button>
		{/if}
	{/snippet}
</Sheet>

<style>
	.add-computer {
		display: flex;
		flex-direction: column;
		gap: var(--space-4);
	}
	.main-action,
	.block,
	.commands {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		min-width: 0;
	}
	.main-action {
		align-items: flex-start;
	}
	.hint,
	.label,
	.finished {
		margin: 0;
		color: var(--text-muted);
	}
	.label {
		font-size: var(--text-sm);
	}
	.finished {
		color: var(--text);
		font-weight: 600;
	}
	.add-computer :global(.os-icon) {
		width: 20px;
		height: 20px;
	}
	.commands :global(.code-block) {
		white-space: pre-wrap;
		word-break: break-all;
	}
	/* The address field takes the row; Send sits at its end */
	.mail-form {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: var(--space-2) var(--space-3);
	}
	.mail-form :global(.form-group) {
		flex: 1 1 14rem;
		min-width: 0;
		margin-bottom: 0;
	}
</style>
