import { tf } from '#lib/i18n/i18n.svelte.ts';
import { confirm } from '#lib/ui/dialogs.svelte.ts';

/** Asks whether the unsaved changes of a settings page may go */
export const confirmDiscard = (): Promise<boolean> =>
	confirm({
		title: tf('settings.page.discard_title', 'Discard unsaved changes?'),
		message: tf('settings.page.discard_message', 'The changes on this page are not saved yet.'),
		confirmLabel: tf('settings.page.discard_confirm', 'Discard changes'),
		danger: true
	});
