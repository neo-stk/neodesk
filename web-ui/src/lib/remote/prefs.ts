/**
 * Remote viewer preferences per console account, in this browser
 * (localStorage "neodesk_remote_prefs_<user id>", the key the old
 * viewer used, so choices carry over). Port of public/js/remoteViewerPrefs.js.
 */

export type Quality = 'Best' | 'Balanced' | 'Low';
export type ScaleMode = 'fit' | 'fill' | '1:1' | 'stretch';
export type FpsMode = '30' | '60' | 'adaptive';
export type KeyboardMode = 'Auto' | 'Legacy' | 'Map';
export type QualityPreset = 'best' | 'balanced' | 'speed';

export interface ViewerPrefs {
	quality: Quality;
	scale: ScaleMode;
	codec: string;
	fpsMode: FpsMode;
	keyboardMode: KeyboardMode;
	/** On a Mac: Cmd with C, V, X, A, Z, S or F goes to a remote that isn't a Mac as Ctrl */
	cmdAsCtrl: boolean;
}

export const DEFAULT_PREFS: Readonly<ViewerPrefs> = Object.freeze({
	quality: 'Best',
	scale: 'fit',
	codec: 'Auto',
	fpsMode: 'adaptive',
	keyboardMode: 'Auto',
	cmdAsCtrl: true
});

export const QUALITIES: readonly Quality[] = ['Best', 'Balanced', 'Low'];
export const SCALES: readonly ScaleMode[] = ['fit', 'fill', '1:1', 'stretch'];
export const FPS_MODES: readonly FpsMode[] = ['30', '60', 'adaptive'];
export const KEYBOARD_MODES: readonly KeyboardMode[] = ['Auto', 'Legacy', 'Map'];
export const CODECS: readonly string[] = ['Auto', 'VP9', 'AV1', 'H264', 'VP8', 'H265'];

const QUALITY_TO_PRESET: Record<Quality, QualityPreset> = {
	Best: 'best',
	Balanced: 'balanced',
	Low: 'speed'
};

export function oneOf<T extends string>(list: readonly T[], v: unknown): v is T {
	return typeof v === 'string' && (list as readonly string[]).includes(v);
}

export function sanitizePrefs(raw: unknown): ViewerPrefs {
	const s = raw && typeof raw === 'object' ? (raw as Record<string, unknown>) : {};
	const clean: ViewerPrefs = { ...DEFAULT_PREFS };
	if (oneOf(QUALITIES, s.quality)) clean.quality = s.quality;
	if (oneOf(SCALES, s.scale)) clean.scale = s.scale;
	if (typeof s.codec === 'string' && s.codec.length <= 16) clean.codec = s.codec;
	if (oneOf(FPS_MODES, s.fpsMode)) clean.fpsMode = s.fpsMode;
	if (oneOf(KEYBOARD_MODES, s.keyboardMode)) clean.keyboardMode = s.keyboardMode;
	if (typeof s.cmdAsCtrl === 'boolean') clean.cmdAsCtrl = s.cmdAsCtrl;
	return clean;
}

export function prefsKey(userId: string | number | null | undefined): string {
	return 'neodesk_remote_prefs_' + (userId != null ? String(userId) : 'anonymous');
}

export function loadPrefs(userId: string | number | null | undefined): ViewerPrefs {
	try {
		const raw = localStorage.getItem(prefsKey(userId));
		return raw ? sanitizePrefs(JSON.parse(raw)) : { ...DEFAULT_PREFS };
	} catch {
		return { ...DEFAULT_PREFS };
	}
}

let saveTimer: ReturnType<typeof setTimeout> | null = null;

/** Saved after 400 ms, so a run of menu clicks writes once */
export function savePrefs(userId: string | number | null | undefined, prefs: ViewerPrefs): ViewerPrefs {
	const clean = sanitizePrefs(prefs);
	if (saveTimer) clearTimeout(saveTimer);
	saveTimer = setTimeout(() => {
		try {
			localStorage.setItem(prefsKey(userId), JSON.stringify(clean));
		} catch {
			/* storage blocked */
		}
	}, 400);
	return clean;
}

export function presetForQuality(quality: string): QualityPreset {
	return QUALITY_TO_PRESET[quality as Quality] ?? 'balanced';
}

export function fpsForMode(mode: FpsMode): number {
	return mode === '30' ? 30 : 60;
}
