import type { Page } from '@playwright/test';

/**
 * This computer's clipboard as a paste into a text field shows it. It needs
 * no clipboard API, which a page on plain HTTP doesn't have and which
 * Firefox now and then refuses to a test without a gesture
 */
export async function pasteIntoField(page: Page): Promise<string> {
	await page.evaluate(() => {
		const field = document.createElement('textarea');
		field.id = 'paste-probe';
		field.setAttribute('aria-label', 'paste probe');
		document.body.append(field);
		field.focus();
	});
	await page.keyboard.press('Control+KeyV');
	return page.evaluate(() => {
		const field = document.getElementById('paste-probe') as HTMLTextAreaElement;
		field.remove();
		return field.value;
	});
}
