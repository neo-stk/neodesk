/**
 * Whether NeoPBX can be asked to call a number as people write it: digits
 * with spaces, - / . and brackets, a + in front, at most 32 characters
 * (callNumber in console/routes/neopbx/routes.go).
 */
export function callable(number: string): boolean {
	const n = number.trim();
	return n.length <= 32 && /^\+?[\d\s\-/().]+$/.test(n) && n.replace(/\D/g, '').length >= 2;
}
