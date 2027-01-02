/**
 * For a popup that is open: Escape closes it and gives the focus back, a
 * click outside `anchor` and focus leaving it close it. Returns the clean-up.
 */
export function closeOnLeave(
	anchor: () => HTMLElement | null,
	close: (focusButton?: boolean) => void
): () => void {
	const onKey = (e: KeyboardEvent) => {
		if (e.key !== 'Escape') return;
		e.preventDefault();
		close(true);
	};
	const onDown = (e: PointerEvent) => {
		const el = anchor();
		if (el && e.target instanceof Node && !el.contains(e.target)) close();
	};
	// A click on a checkbox's text focuses the nearest focusable ancestor (the
	// page's main, tabindex -1), not the checkbox: that is not focus leaving
	const onFocus = (e: FocusEvent) => {
		const el = anchor();
		const to = e.target;
		if (el && to instanceof Node && !el.contains(to) && !to.contains(el)) close();
	};
	document.addEventListener('keydown', onKey);
	document.addEventListener('pointerdown', onDown, true);
	document.addEventListener('focusin', onFocus);
	return () => {
		document.removeEventListener('keydown', onKey);
		document.removeEventListener('pointerdown', onDown, true);
		document.removeEventListener('focusin', onFocus);
	};
}
