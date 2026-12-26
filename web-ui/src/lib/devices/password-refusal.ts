/**
 * A refused device password or password policy as a sentence: the server
 * answers these requests with a code.
 */

import { ApiError } from '#lib/api/client.ts';
import { t } from '#lib/i18n/i18n.svelte.ts';

/** `other` is the sentence for a code that has none of its own */
export function passwordRefusal(err: unknown, other: string): string {
	const text = err instanceof ApiError ? err.code || err.message : err instanceof Error ? err.message : '';
	const known: Record<string, string> = {
		password_too_short: t('devices.device_password_error_short'),
		password_too_long: t('devices.device_password_error_long'),
		password_spaces_around: t('devices.device_password_error_spaces'),
		control_character: t('devices.device_password_error_control'),
		invalid_text: t('devices.device_password_error_control'),
		vault_unavailable: t('devices.device_password_unavailable'),
		target_not_allowed: t('errors.no_permission'),
		invalid_rotate_days: t('devices.device_password_policy_days_error')
	};
	return known[text] ?? (!text || /^[a-z0-9_]+$/.test(text) ? other : text);
}
