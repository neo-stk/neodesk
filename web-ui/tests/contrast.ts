/** Contrast of two colours as WCAG 2 counts it, for the unit and the browser tests */
export type Rgba = [number, number, number, number];

export function parseColor(value: string): Rgba | null {
	const v = value.trim().toLowerCase();
	if (v === 'transparent') return [0, 0, 0, 0];
	let m = /^#([0-9a-f]{3})$/.exec(v);
	if (m) return [...[...m[1]!].map((c) => parseInt(c + c, 16)), 1] as Rgba;
	m = /^#([0-9a-f]{6})([0-9a-f]{2})?$/.exec(v);
	if (m) {
		const n = m[1]!;
		return [
			parseInt(n.slice(0, 2), 16),
			parseInt(n.slice(2, 4), 16),
			parseInt(n.slice(4, 6), 16),
			m[2] ? parseInt(m[2], 16) / 255 : 1
		];
	}
	m = /^rgba?\(([^)]+)\)$/.exec(v);
	if (m) {
		const p = m[1]!
			.split(/[\s,/]+/)
			.filter(Boolean)
			.map(Number);
		return [p[0]!, p[1]!, p[2]!, p[3] ?? 1];
	}
	return null;
}

export function over(top: Rgba, under: Rgba): Rgba {
	const a = top[3];
	return [0, 1, 2].map((i) => top[i]! * a + under[i]! * (1 - a)).concat(1) as Rgba;
}

function luminance([r, g, b]: Rgba): number {
	const f = (c: number) => {
		const s = c / 255;
		return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
	};
	return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b);
}

export function ratio(fg: Rgba, bg: Rgba): number {
	const base = bg[3] < 1 ? over(bg, [255, 255, 255, 1]) : bg;
	const front = fg[3] < 1 ? over(fg, base) : fg;
	const [a, b] = [luminance(front), luminance(base)].sort((x, y) => y - x);
	return (a! + 0.05) / (b! + 0.05);
}
