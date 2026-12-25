/**
 * Whether a field or control of the viewer page has the focus and so keeps
 * the keys: what is typed there does not go to the device. The device gets
 * the keys while its picture (canvas) or nothing in particular has the
 * focus.
 */
export function pageControlFocused(doc: Document, canvas: HTMLElement): boolean {
	const el = doc.activeElement;
	if (!el || el === canvas) return false;
	if ('isContentEditable' in el && el.isContentEditable) return true;
	const tag = el.tagName?.toLowerCase();
	if (tag === 'input' || tag === 'textarea' || tag === 'select') {
		// A hidden one, such as the password field after the sign-in, does not count
		if (('type' in el && el.type === 'hidden') || ('offsetParent' in el && el.offsetParent === null)) {
			return false;
		}
		return true;
	}
	// A focused viewer control (tab, button, link, menu item, disclosure) keeps
	// its keys, so Enter, Space and the arrow keys work on it
	if (tag === 'button' || tag === 'a' || tag === 'summary') return true;
	return typeof el.getAttribute === 'function' && !!el.getAttribute('role');
}
