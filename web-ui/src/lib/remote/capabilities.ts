/**
 * What kind of screen and input the browser has: phone, tablet, touch.
 * Port of public/js/device-capabilities.js. The wrapped remote client
 * reads it as window.DeviceCapabilities (client.js isMobileRuntime), so
 * installCapabilities() puts the same object there.
 */

export const BP_PHONE = 767;

interface PostureNavigator {
	devicePosture?: { type?: string; addEventListener(type: 'change', fn: () => void): void };
}

const state = { devicePosture: 'unknown', isTouch: false, width: 0, height: 0 };

function matches(query: string): boolean {
	try {
		return typeof window.matchMedia === 'function' && window.matchMedia(query).matches;
	} catch {
		return false;
	}
}

export function hasTouch(): boolean {
	return 'ontouchstart' in window || (typeof navigator !== 'undefined' && navigator.maxTouchPoints > 0);
}

export function viewportWidth(): number {
	const iw = window.innerWidth || 0;
	const cw = document.documentElement ? document.documentElement.clientWidth : 0;
	const vv = window.visualViewport ? window.visualViewport.width : 0;
	const w = Math.max(iw, cw);
	if (w <= 0 && vv > 0) return vv;
	if (iw > 0 && iw < 100 && vv > iw) return vv;
	return w || vv || 0;
}

function refresh(): void {
	state.width = viewportWidth();
	state.height = window.innerHeight || 0;
	state.isTouch = hasTouch();
}

/** A narrow screen without a fine pointer: the web viewer cannot run there */
/** Phones get a session in landscape from this width (owner's decision of 25 Nov) */
export const PHONE_LANDSCAPE_MIN = 640;

export interface PhoneGate {
	/** The viewer shows the "needs a larger screen" notice instead of the session */
	blocked: boolean;
	/** In landscape the session would open: the notice says so */
	turnHelps: boolean;
}

/**
 * A phone (no fine pointer, its short side a phone's) gets the session in
 * landscape from PHONE_LANDSCAPE_MIN px wide; otherwise the notice.
 * Desktops and tablets are never stopped.
 */
export function phoneSessionGate(width: number, height: number, finePointer: boolean): PhoneGate {
	const phone = !finePointer && width > 0 && height > 0 && Math.min(width, height) <= BP_PHONE;
	if (!phone || (width > height && width >= PHONE_LANDSCAPE_MIN)) return { blocked: false, turnHelps: false };
	return { blocked: true, turnHelps: width <= height && height >= PHONE_LANDSCAPE_MIN };
}

/** phoneSessionGate for this browser window */
export function phoneGate(): PhoneGate {
	refresh();
	return phoneSessionGate(state.width, state.height, matches('(hover: hover) and (pointer: fine)'));
}

export function isPhone(): boolean {
	refresh();
	if (state.width <= 0 || state.width > BP_PHONE) return false;
	return !matches('(hover: hover) and (pointer: fine)');
}

export const DeviceCapabilities = { isTouch: () => state.isTouch || hasTouch(), isPhone };

let installed = false;

/** Put DeviceCapabilities on window and keep posture changes coming (once per page) */
export function installCapabilities(): void {
	(window as unknown as { DeviceCapabilities: typeof DeviceCapabilities }).DeviceCapabilities =
		DeviceCapabilities;
	if (installed) return;
	installed = true;
	refresh();
	const nav = navigator as unknown as PostureNavigator;
	if (nav.devicePosture) {
		state.devicePosture = nav.devicePosture.type || 'unknown';
		nav.devicePosture.addEventListener('change', () => {
			state.devicePosture = nav.devicePosture?.type || 'unknown';
			window.dispatchEvent(
				new CustomEvent('neodesk:posture-change', { detail: { posture: state.devicePosture } })
			);
		});
	}
}

/** The tablet layout of the viewer: touch input on a screen larger than a phone */
export function isMobileViewer(): boolean {
	return DeviceCapabilities.isTouch() && !isPhone();
}
