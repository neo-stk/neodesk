/**
 * NeoDesk Console — CDAP Audio Stream Widget
 * Provides bidirectional audio streaming from CDAP devices via WebSocket.
 * Decodes Opus/PCM audio and renders using Web Audio API.
 */
import { page } from './page.ts';

export interface CDAPAudioOptions {
	codec?: string;
	sampleRate?: number;
	channels?: number;
	/** receive | send | bidirectional */
	direction?: string;
}

interface CDAPAudioSession {
	ws: WebSocket;
	widgetEl: HTMLElement;
	widgetId: string;
	deviceId: string;
	sessionId: unknown;
	connected: boolean;
	codec: string;
	sampleRate: number;
	channels: number;
	direction: string;
	statusEl: Element | null;
	levelBar: HTMLElement | null;
	audioCtx: AudioContext | null;
	gainNode: GainNode | null;
	_muted: boolean;
	_volume: number;
	_frameCount: number;
	_level: number;
	_levelTimer: ReturnType<typeof setInterval> | null;
	_micStream: MediaStream | null;
	_micProcessor: ScriptProcessorNode | null;
}

/** A message of the audio socket as JSON.parse read it */
interface CDAPAudioMessage {
	type?: unknown;
	session_id?: unknown;
	error?: unknown;
	data?: unknown;
	codec?: unknown;
}

/** The parsed message's fields; a value that is not an object has none */
function asMessage(value: unknown): CDAPAudioMessage {
	return typeof value === 'object' && value !== null ? (value as CDAPAudioMessage) : {};
}

/** err.message as the JS read it: undefined when the caught value has none */
function errorMessage(err: unknown): unknown {
	return typeof err === 'object' && err !== null ? Reflect.get(err, 'message') : undefined;
}

const activeSessions = new Map<string, CDAPAudioSession>();

const DEFAULT_SAMPLE_RATE = 48000;
const DEFAULT_CHANNELS = 1;
const DEFAULT_CODEC = 'opus';
const BUFFER_SIZE = 4096;

// ── Audio Session Manager ────────────────────────────────────────────

function openAudio(deviceId: string, widgetId: string, opts?: CDAPAudioOptions): void {
	const key = `${deviceId}:${widgetId}`;
	if (activeSessions.get(key)) return;

	opts = opts || {};
	const codec = opts.codec || DEFAULT_CODEC;
	const sampleRate = opts.sampleRate || DEFAULT_SAMPLE_RATE;
	const channels = opts.channels || DEFAULT_CHANNELS;
	const direction = opts.direction || 'receive'; // receive | send | bidirectional

	const widgetEl = document.getElementById(`wval-${CSS.escape(widgetId)}`);
	if (!widgetEl) return;

	const statusEl = widgetEl.querySelector('.cdap-audio-status');
	const levelBar = widgetEl.querySelector<HTMLElement>('.cdap-audio-level-fill');

	if (statusEl) {
		statusEl.textContent = page().NeoDesk?.t?.('cdap.audio_connecting') || 'Connecting...';
		statusEl.className = 'cdap-audio-status connecting';
	}

	// Open WebSocket
	const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
	const wsUrl = `${proto}//${window.location.host}/api/cdap/devices/${encodeURIComponent(deviceId)}/audio`;
	let ws: WebSocket;
	try {
		ws = new WebSocket(wsUrl, ['cdap-audio']);
	} catch (err) {
		console.error('[CDAPAudio] WS creation failed:', err);
		return;
	}

	const session: CDAPAudioSession = {
		ws,
		widgetEl,
		widgetId,
		deviceId,
		sessionId: null,
		connected: false,
		codec,
		sampleRate,
		channels,
		direction,
		statusEl,
		levelBar,
		audioCtx: null,
		gainNode: null,
		_muted: false,
		_volume: 1.0,
		_frameCount: 0,
		_level: 0,
		_levelTimer: null,
		_micStream: null,
		_micProcessor: null
	};
	activeSessions.set(key, session);

	// The events of a session that was closed no longer count: its socket may
	// open or end later, when another session has its place
	const isCurrent = () => activeSessions.get(key) === session;

	ws.onopen = () => {
		if (!isCurrent()) return;
		ws.send(
			JSON.stringify({
				codec: codec,
				sample_rate: sampleRate,
				channels: channels,
				direction: direction
			})
		);
	};

	ws.onmessage = (event) => {
		if (!isCurrent()) return;
		try {
			const msg: unknown = JSON.parse(event.data);
			handleMessage(session, asMessage(msg));
		} catch {
			/* ignore */
		}
	};

	ws.onerror = () => {
		console.error('[CDAPAudio] WS error for', deviceId);
	};

	ws.onclose = () => {
		if (isCurrent()) {
			setDisconnected(session);
			activeSessions.delete(key);
		}
	};
}

function handleMessage(session: CDAPAudioSession, msg: CDAPAudioMessage): void {
	switch (msg.type) {
		case 'ready':
			session.sessionId = msg.session_id;
			session.connected = true;
			initAudioContext(session);
			if (session.statusEl) {
				session.statusEl.textContent = page().NeoDesk?.t?.('cdap.audio_streaming') || 'Streaming';
				session.statusEl.className = 'cdap-audio-status streaming';
			}
			// Start level meter
			session._levelTimer = setInterval(() => updateLevelMeter(session), 100);
			break;

		case 'audio_frame':
			decodeAndPlay(session, msg);
			break;

		case 'error':
			console.error('[CDAPAudio] Error:', msg.error);
			break;

		case 'end':
			setDisconnected(session);
			closeAudio(session.deviceId, session.widgetId);
			break;
	}
}

// ── Web Audio Context ────────────────────────────────────────────────

function initAudioContext(session: CDAPAudioSession): void {
	try {
		const AudioContext = window.AudioContext || page().webkitAudioContext;
		const audioCtx = new AudioContext({ sampleRate: session.sampleRate });
		session.audioCtx = audioCtx;
		const gainNode = audioCtx.createGain();
		session.gainNode = gainNode;
		gainNode.gain.value = session._volume;
		gainNode.connect(audioCtx.destination);

		// Resume AudioContext on user gesture (Chrome autoplay policy)
		if (audioCtx.state === 'suspended') {
			audioCtx.resume();
		}

		// Start microphone if bidirectional
		if (session.direction === 'bidirectional' || session.direction === 'send') {
			initMicrophone(session);
		}
	} catch (err) {
		console.error('[CDAPAudio] AudioContext init failed:', err);
	}
}

function decodeAndPlay(session: CDAPAudioSession, msg: CDAPAudioMessage): void {
	if (!session.audioCtx || !msg.data) return;

	session._frameCount++;

	try {
		const raw = atob(String(msg.data));
		const bytes = new Uint8Array(raw.length);
		for (let i = 0; i < raw.length; i++) {
			bytes[i] = raw.charCodeAt(i);
		}

		if (msg.codec === 'pcm' || session.codec === 'pcm') {
			playPCMFrame(session, bytes);
		} else {
			// Opus or other encoded format — use decodeAudioData
			const buffer = bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength);
			session.audioCtx
				.decodeAudioData(buffer)
				.then((audioBuffer) => {
					playAudioBuffer(session, audioBuffer);
				})
				.catch(() => {
					// Fallback: treat as raw PCM if decode fails
					playPCMFrame(session, bytes);
				});
		}
	} catch {
		// Ignore corrupt frames
	}
}

function playPCMFrame(session: CDAPAudioSession, bytes: Uint8Array): void {
	const { audioCtx, channels, sampleRate } = session;
	if (!audioCtx) return;

	// Assume 16-bit signed PCM
	const samples = bytes.length / 2;
	const numFrames = Math.floor(samples / channels);
	if (numFrames <= 0) return;

	const audioBuffer = audioCtx.createBuffer(channels, numFrames, sampleRate);

	for (let ch = 0; ch < channels; ch++) {
		const channelData = audioBuffer.getChannelData(ch);
		for (let i = 0; i < numFrames; i++) {
			const idx = (i * channels + ch) * 2;
			if (idx + 1 >= bytes.length) break;
			const sample = (bytes[idx] ?? 0) | ((bytes[idx + 1] ?? 0) << 8);
			// Convert signed 16-bit to float32 [-1, 1]
			channelData[i] = (sample > 32767 ? sample - 65536 : sample) / 32768;
		}
	}

	// Track audio level for meter
	const data = audioBuffer.getChannelData(0);
	let sum = 0;
	for (let i = 0; i < data.length; i++) {
		const v = data[i] ?? NaN;
		sum += v * v;
	}
	session._level = Math.sqrt(sum / data.length);

	playAudioBuffer(session, audioBuffer);
}

function playAudioBuffer(session: CDAPAudioSession, audioBuffer: AudioBuffer): void {
	if (!session.audioCtx || session._muted) return;

	const source = session.audioCtx.createBufferSource();
	source.buffer = audioBuffer;
	if (!session.gainNode) return;
	source.connect(session.gainNode);
	source.start();
}

// ── Microphone Input ─────────────────────────────────────────────────

function initMicrophone(session: CDAPAudioSession): void {
	if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
		console.warn('[CDAPAudio] getUserMedia not available');
		return;
	}

	navigator.mediaDevices
		.getUserMedia({
			audio: {
				sampleRate: session.sampleRate,
				channelCount: session.channels,
				echoCancellation: true,
				noiseSuppression: true
			}
		})
		.then((stream) => {
			const audioCtx = session.audioCtx;
			// The session ended while the browser asked for the microphone: let it go at once
			if (!session.connected || !audioCtx) {
				stream.getTracks().forEach((t) => t.stop());
				return;
			}
			session._micStream = stream;
			const source = audioCtx.createMediaStreamSource(stream);

			// Use ScriptProcessorNode (wide compatibility)
			const processor = audioCtx.createScriptProcessor(BUFFER_SIZE, session.channels, session.channels);
			session._micProcessor = processor;

			processor.onaudioprocess = (e) => {
				if (!session.connected || session._muted) return;
				const inputData = e.inputBuffer.getChannelData(0);

				// Convert float32 to 16-bit PCM
				const pcm = new Int16Array(inputData.length);
				for (let i = 0; i < inputData.length; i++) {
					pcm[i] = Math.max(-32768, Math.min(32767, Math.round((inputData[i] ?? NaN) * 32768)));
				}

				// Encode to base64
				const bytes = new Uint8Array(pcm.buffer);
				let binary = '';
				for (let i = 0; i < bytes.length; i++) {
					binary += String.fromCharCode(bytes[i] ?? 0);
				}
				const b64 = btoa(binary);

				// Send as audio_input
				if (session.ws && session.ws.readyState === WebSocket.OPEN) {
					session.ws.send(
						JSON.stringify({
							type: 'audio_input',
							codec: 'pcm',
							data: b64,
							timestamp: Date.now()
						})
					);
				}
			};

			source.connect(processor);
			processor.connect(audioCtx.destination);
		})
		.catch((err: unknown) => {
			console.warn('[CDAPAudio] Microphone access denied:', errorMessage(err));
		});
}

// ── Controls ─────────────────────────────────────────────────────────

function setVolume(deviceId: string, widgetId: string, volume: number): void {
	const session = activeSessions.get(`${deviceId}:${widgetId}`);
	if (!session) return;
	session._volume = Math.max(0, Math.min(1, volume));
	if (session.gainNode) {
		session.gainNode.gain.value = session._volume;
	}
}

function toggleMute(deviceId: string, widgetId: string): boolean | undefined {
	const session = activeSessions.get(`${deviceId}:${widgetId}`);
	if (!session) return;
	session._muted = !session._muted;
	if (session.gainNode) {
		session.gainNode.gain.value = session._muted ? 0 : session._volume;
	}
	return session._muted;
}

function updateLevelMeter(session: CDAPAudioSession): void {
	if (!session.levelBar) return;
	const pct = Math.min(100, Math.round(session._level * 300));
	session.levelBar.style.width = pct + '%';
	if (pct > 80) {
		session.levelBar.className = 'cdap-audio-level-fill high';
	} else if (pct > 40) {
		session.levelBar.className = 'cdap-audio-level-fill medium';
	} else {
		session.levelBar.className = 'cdap-audio-level-fill low';
	}
}

// ── Disconnect / Cleanup ─────────────────────────────────────────────

function setDisconnected(session: CDAPAudioSession): void {
	session.connected = false;
	if (session._levelTimer) {
		clearInterval(session._levelTimer);
		session._levelTimer = null;
	}
	if (session._micProcessor) {
		session._micProcessor.disconnect();
		session._micProcessor = null;
	}
	if (session._micStream) {
		session._micStream.getTracks().forEach((t) => t.stop());
		session._micStream = null;
	}
	if (session.audioCtx && session.audioCtx.state !== 'closed') {
		session.audioCtx.close().catch(() => {});
		session.audioCtx = null;
	}
	if (session.statusEl) {
		session.statusEl.textContent = page().NeoDesk?.t?.('cdap.disconnected') || 'Disconnected';
		session.statusEl.className = 'cdap-audio-status disconnected';
	}
	if (session.levelBar) {
		session.levelBar.style.width = '0%';
	}
	// Show connect button again
	const connectDiv = session.widgetEl?.querySelector('.cdap-audio-connect');
	if (connectDiv) connectDiv.classList.remove('hidden');
}

function closeAudio(deviceId: string, widgetId: string): void {
	const key = `${deviceId}:${widgetId}`;
	const session = activeSessions.get(key);
	if (!session) return;

	if (session.ws && session.ws.readyState === WebSocket.OPEN) {
		session.ws.send(JSON.stringify({ type: 'close' }));
	}
	// Also while it is still connecting
	session.ws?.close();
	setDisconnected(session);
	activeSessions.delete(key);
}

// ── Public API ───────────────────────────────────────────────────────

export const CDAPAudio = {
	open: openAudio,
	close: closeAudio,
	isActive: (deviceId: string, widgetId: string): boolean => !!activeSessions.get(`${deviceId}:${widgetId}`),
	setVolume: setVolume,
	toggleMute: toggleMute,
	isMuted: (deviceId: string, widgetId: string): boolean => {
		const s = activeSessions.get(`${deviceId}:${widgetId}`);
		return s ? s._muted : false;
	}
};
