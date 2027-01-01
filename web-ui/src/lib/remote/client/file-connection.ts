/**
 * NeoDesk Web Remote — dedicated FILE_TRANSFER relay connection.
 * RustDesk peers only handle FileAction on ConnType::FILE_TRANSFER sessions.
 */
import { tf } from '#lib/i18n/i18n.svelte.ts';
import { describeFailure, ReasonError, serverRefusalReason, type Reason } from '../failures.ts';
import { RDConnection } from './connection.ts';
import { RDConnectionParams } from './connection-params.ts';
import { RDCrypto, type LoginAnswer } from './crypto.ts';
import { fieldOf } from './fields.ts';
import { KX_FAILED, kxBelowMinimum } from './kx.ts';
import { RDProtocol } from './protocol.ts';
import { RDPunchHoleResponse } from './punchhole-response.ts';
import type { LoginResponse, Message, MessageInit, SignedId } from './generated/protos.ts';

/** An event listener; each event has its own arguments (see the _emit calls) */
export type RDFileConnectionListener = (...args: never[]) => void;

export type RDFileConnectionState =
	'idle' | 'connecting' | 'authenticating' | 'ready' | 'error' | 'disconnected';

export interface RDFileConnectionOptions {
	deviceId: string;
	serverPubKey?: string;
	myName?: string;
	/** The shared, loaded protocol instance */
	proto?: RDProtocol;
	/** The server's connection policy (/api/health), sizes the rendezvous waits */
	connection?: unknown;
	rendezvousTimeoutMs?: number;
	signalRelayTimeoutMs?: number;
}

/** What the rendezvous server answered: the relay to use, or why there is none */
interface RendezvousAnswer {
	error?: string;
	reason?: Reason;
	relayServer?: string;
	uuid?: string;
	pk?: Uint8Array | null;
	/** The caller secret signal handed this initiator (RelayResponse.nd_caller_secret) */
	callerSecret?: string;
}

export class RDFileConnection {
	deviceId: string;
	opts: RDFileConnectionOptions;
	conn: RDConnection;
	proto: RDProtocol;
	crypto: RDCrypto;
	_state: RDFileConnectionState;
	_listeners: Record<string, RDFileConnectionListener[]>;
	_rendezvousDecoder: ReturnType<RDProtocol['createStreamDecoder']> | null;
	_relayConfirmReceived: boolean;
	_keyExchangeDone: boolean;
	_peerEncryptionConfirmed: boolean;
	_loginChallenge: string;
	_loginSalt: string;
	_connectPromise: Promise<void> | null;
	_loginResolve: (() => void) | null;
	_loginReject: ((err: unknown) => void) | null;
	/** The device's time to answer the login or the second factor */
	_loginTimer: ReturnType<typeof setTimeout> | null;
	_peerSignedPk: Uint8Array | null;
	_rendezvousTimeoutMs: number;
	_signalRelayTimeoutMs: number;
	/** The oldest key exchange version the server accepts (connection-params.ts) */
	_minKxVersion: number;
	_pendingPassword?: string | LoginAnswer;
	/** The caller secret of this relay session, which the login carries */
	_callerSecret = '';
	/**
	 * The caller's ID in this connection's logins: one per connection, because
	 * the device latches the first login's ID and kind and refuses a second
	 * login that differs (a login without a password goes out after the
	 * signed ID and again when the device sends its Hash)
	 */
	readonly _myId = Date.now().toString(36);

	constructor(opts: RDFileConnectionOptions = { deviceId: '' }) {
		if (!opts.deviceId) throw new Error('deviceId required');
		this.deviceId = opts.deviceId;
		this.opts = opts;
		this.conn = new RDConnection({ deviceId: this.deviceId });
		this.proto = opts.proto || new RDProtocol();
		this.crypto = new RDCrypto();
		this._state = 'idle'; // idle | connecting | authenticating | ready | error | disconnected
		this._listeners = {};
		this._rendezvousDecoder = null;
		this._relayConfirmReceived = false;
		this._keyExchangeDone = false;
		this._peerEncryptionConfirmed = false;
		this._loginChallenge = '';
		this._loginSalt = '';
		this._connectPromise = null;
		this._loginResolve = null;
		this._loginReject = null;
		this._loginTimer = null;
		this._peerSignedPk = null;

		const resolvedTimeouts = RDConnectionParams.resolveConnectTimeouts(opts.connection);
		this._minKxVersion = resolvedTimeouts.connection.min_kx_version;
		this._rendezvousTimeoutMs =
			Number(opts.rendezvousTimeoutMs) > 0 ? Number(opts.rendezvousTimeoutMs) : resolvedTimeouts.rendezvousMs;
		this._signalRelayTimeoutMs =
			Number(opts.signalRelayTimeoutMs) > 0
				? Number(opts.signalRelayTimeoutMs)
				: resolvedTimeouts.signalRelayMs;
	}

	get state(): RDFileConnectionState {
		return this._state;
	}

	on(event: string, fn: RDFileConnectionListener): this {
		if (!this._listeners[event]) this._listeners[event] = [];
		this._listeners[event].push(fn);
		return this;
	}

	_emit(event: string, ...args: unknown[]): void {
		const arr = this._listeners[event];
		if (arr)
			arr.forEach((fn) => {
				try {
					Reflect.apply(fn, undefined, args);
				} catch (e) {
					console.error(e);
				}
			});
	}

	_setState(s: RDFileConnectionState): void {
		if (this._state !== s) {
			this._state = s;
			this._emit('state', s);
		}
	}

	/** The connection type of the punch and relay requests; a terminal connection gives its own */
	_connType(): number {
		return this.proto.enums.ConnType.values.FILE_TRANSFER;
	}

	_randomUUID(): string {
		if (window.crypto && typeof window.crypto.randomUUID === 'function') {
			return window.crypto.randomUUID();
		}
		const bytes = new Uint8Array(16);
		if (window.crypto && window.crypto.getRandomValues) {
			window.crypto.getRandomValues(bytes);
		} else {
			for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256);
		}
		bytes[6] = ((bytes[6] ?? 0) & 0x0f) | 0x40;
		bytes[8] = ((bytes[8] ?? 0) & 0x3f) | 0x80;
		const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
		return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
	}

	/**
	 * Open FILE_TRANSFER relay and authenticate (reuse desktop session password).
	 */
	connect(password?: string | LoginAnswer): Promise<void> {
		if (this._state === 'ready') return Promise.resolve();
		if (this._connectPromise) return this._connectPromise;

		this._connectPromise = this._doConnect(password || '').finally(() => {
			this._connectPromise = null;
		});
		return this._connectPromise;
	}

	async _doConnect(password: string | LoginAnswer): Promise<void> {
		try {
			if (this.conn) {
				try {
					this.conn.close();
				} catch {
					/* ignore */
				}
			}
			this.conn = new RDConnection({ deviceId: this.deviceId });
			this.crypto = new RDCrypto();
			this._setState('connecting');
			this._emit('log', 'Opening file transfer session…');

			if (!this.proto.loaded) await this.proto.load();

			this._rendezvousDecoder = this.proto.createStreamDecoder();
			this._relayConfirmReceived = false;
			this._keyExchangeDone = false;
			this._peerEncryptionConfirmed = false;
			this._loginChallenge = '';
			this._loginSalt = '';

			const ct = this._connType();
			await this.conn.connectRendezvous();

			const punchData = this.proto.encodeRendezvous(
				this.proto.buildPunchHoleRequest(this.deviceId, this.opts.serverPubKey, ct)
			);
			this.conn.sendRendezvous(punchData);

			const rendezvousResponse = await this._waitForRendezvousResponse();
			if (rendezvousResponse.error) {
				throw this._failure(rendezvousResponse.reason);
			}
			this._peerSignedPk = rendezvousResponse.pk || null;
			this._callerSecret = rendezvousResponse.callerSecret || '';

			let relayUUID = rendezvousResponse.uuid || '';
			let relayServer = rendezvousResponse.relayServer || '';

			if (!relayUUID) {
				relayUUID = this._randomUUID();
				const signalData = this.proto.encodeRendezvous(
					this.proto.buildRequestRelay(this.deviceId, relayUUID, relayServer, this.opts.serverPubKey, ct)
				);
				this.conn.sendRendezvous(signalData);
				const relayConfirm = await this._waitForSignalRelayResponse();
				if (relayConfirm.error) throw this._failure(relayConfirm.reason);
				relayUUID = relayConfirm.uuid || relayUUID;
				relayServer = relayConfirm.relayServer || relayServer;
				this._callerSecret = relayConfirm.callerSecret || this._callerSecret;
				if (relayConfirm.pk) {
					this._peerSignedPk = relayConfirm.pk;
				}
			}

			this.conn.closeRendezvous();
			await this.conn.connectRelay();

			this.conn.on('relay:message', (data) => {
				// Binary messages are ArrayBuffers (the socket's binaryType)
				if (data instanceof ArrayBuffer) this._handleRelayData(data);
			});
			this.conn.on('relay:close', () => {
				// Also while the operator types the second factor, when no timer runs
				if (this._loginReject) {
					this._loginReject(
						new Error(
							tf('remote_viewer.fail_dropped', 'The connection to {name} dropped.', { name: this.deviceId })
						)
					);
					return;
				}
				if (this._state !== 'disconnected' && this._state !== 'error') {
					this._setState('disconnected');
					this._emit('disconnected', 'File transfer relay closed');
				}
			});

			const relayData = this.proto.serializeRendezvous(
				this.proto.buildRequestRelay(this.deviceId, relayUUID, relayServer, this.opts.serverPubKey, ct)
			);
			this.conn.sendRelay(relayData);

			await this._waitForLogin(password);
			this._setState('ready');
			this._emit('ready');
			this._emit('log', 'File transfer session ready');
		} catch (err) {
			this._setState('error');
			this._emit('error', fieldOf(err, 'message') || String(err));
			this.disconnect();
			throw err;
		}
	}

	_waitForLogin(password: string | LoginAnswer): Promise<void> {
		return new Promise((resolve, reject) => {
			const done = () => {
				this._stopLoginTimeout();
				this._loginResolve = null;
				this._loginReject = null;
			};
			this._loginResolve = () => {
				done();
				resolve();
			};
			this._loginReject = (e) => {
				done();
				reject(e);
			};
			this._armLoginTimeout();

			// If password provided upfront, authenticate when hash arrives or immediately after signedId
			this._pendingPassword = password;
		});
	}

	/** The device has 30 seconds to answer; the time the operator takes to type a code does not count */
	_armLoginTimeout(): void {
		this._stopLoginTimeout();
		this._loginTimer = setTimeout(() => {
			// A terminal shows this too: the words name the device, not the kind of session
			if (this._loginReject)
				this._loginReject(
					new Error(
						tf('remote_viewer.fail_timeout', '{name} did not answer in time.', { name: this.deviceId })
					)
				);
		}, 30000);
	}

	_stopLoginTimeout(): void {
		if (this._loginTimer) clearTimeout(this._loginTimer);
		this._loginTimer = null;
	}

	async _authenticate(password: string | LoginAnswer): Promise<void> {
		// The password hash never goes out unencrypted
		if (!this._keyExchangeDone) throw new Error('Handshake failed: the connection is not encrypted');
		this._setState('authenticating');
		const salt = this._loginSalt || '';
		const challenge = this._loginChallenge || '';
		// A session that signed in with an answer asks it again for this question.
		// No password goes as no bytes, as the screen session sends it: the
		// device then asks the server to vouch or asks for its password, where
		// the hash of an empty password is a wrong password
		const hash =
			typeof password === 'function'
				? await password(salt, challenge)
				: password === ''
					? new Uint8Array(0)
					: await this.crypto.hashPassword(password, salt, challenge);
		if (!hash) throw new Error('The device password could not be answered');
		this._sendPeerMessageRaw(this._loginRequest(hash));
	}

	/** The login of this connection's kind; a terminal connection gives its own */
	_loginRequest(hash: Uint8Array): MessageInit {
		return this.proto.buildFileTransferLoginRequest(hash, {
			username: this.deviceId,
			myId: 'neodesk-web-ft-' + this._myId,
			myName: this.opts.myName || 'NeoDesk Web',
			showHidden: false,
			callerSecret: this._callerSecret
		});
	}

	/** Messages of another kind of session: true when handled */
	_handleOther(_msg: Message): boolean {
		return false;
	}

	submit2FA(code: string): void {
		this._sendPeerMessageRaw(this.proto.buildAuth2FA(String(code || '').trim()));
		if (this._loginReject) this._armLoginTimeout();
	}

	/**
	 * One relay socket message per peer message: the console frames it for
	 * the device itself (/ws/relay?transport=message), as for the desktop session
	 */
	sendMessage(msgObj: MessageInit): void {
		if (!this.proto.loaded || this._state !== 'ready') return;
		this._sendPeerMessageRaw(msgObj);
	}

	disconnect(): void {
		if (this._loginReject) {
			this._loginReject(new Error('Disconnected'));
		}
		this._connectPromise = null;
		try {
			this.conn.close();
		} catch {
			/* ignore */
		}
		this._setState('disconnected');
	}

	/** Why there is no connection, in the console's words: a terminal and the file sheet show the message as it is */
	_failure(reason: Reason = 'unknown'): ReasonError {
		const f = describeFailure(reason, { name: this.deviceId });
		return new ReasonError(reason, `${f.what} ${f.why}`);
	}

	_waitForRendezvousResponse(): Promise<RendezvousAnswer> {
		return new Promise((resolve, reject) => {
			const conn = this.conn;
			const stop = () => {
				clearTimeout(timeout);
				conn.off('rendezvous:message', handler);
				conn.off('rendezvous:close', closed);
			};
			const fail = (reason: Reason) => {
				stop();
				reject(this._failure(reason));
			};
			const timeout = setTimeout(() => fail('no_answer'), this._rendezvousTimeoutMs || 30000);
			const closed = () => fail('relay_refused');

			const handler = (rawData: unknown) => {
				// Binary messages are ArrayBuffers (the socket's binaryType)
				if (!(rawData instanceof ArrayBuffer)) return;
				const frames = this._rendezvousDecoder?.feed(rawData) ?? [];
				for (const frame of frames) {
					try {
						const msg = this.proto.decodeRendezvous(frame);
						if (msg.keyExchange || msg.hc) continue;

						if (msg.punchHoleResponse) {
							stop();
							const resp = msg.punchHoleResponse;
							resolve(RDPunchHoleResponse.interpretPunchHoleResponse(resp));
							return;
						}

						if (msg.relayResponse) {
							stop();
							const rr = msg.relayResponse;
							if (rr.refuseReason && rr.refuseReason.length > 0) {
								resolve({ error: rr.refuseReason, reason: serverRefusalReason(rr.refuseReason) });
							} else {
								resolve({
									relayServer: rr.relayServer || '',
									uuid: rr.uuid || '',
									pk: rr.pk || null,
									callerSecret: rr.ndCallerSecret || ''
								});
							}
							return;
						}
					} catch (err) {
						console.warn('[RDFileConnection] rendezvous decode:', fieldOf(err, 'message'));
					}
				}
			};
			conn.on('rendezvous:message', handler);
			conn.on('rendezvous:close', closed);
		});
	}

	_waitForSignalRelayResponse(): Promise<RendezvousAnswer> {
		return new Promise((resolve, reject) => {
			const conn = this.conn;
			const stop = () => {
				clearTimeout(timeout);
				conn.off('rendezvous:message', handler);
				conn.off('rendezvous:close', closed);
			};
			const fail = (reason: Reason) => {
				stop();
				reject(this._failure(reason));
			};
			const timeout = setTimeout(() => fail('no_answer'), this._signalRelayTimeoutMs || 15000);
			const closed = () => fail('relay_refused');

			const handler = (rawData: unknown) => {
				if (!(rawData instanceof ArrayBuffer)) return;
				const frames = this._rendezvousDecoder?.feed(rawData) ?? [];
				for (const frame of frames) {
					try {
						const msg = this.proto.decodeRendezvous(frame);
						if (msg.keyExchange || msg.hc) continue;
						if (msg.relayResponse) {
							stop();
							const rr = msg.relayResponse;
							if (rr.refuseReason && rr.refuseReason.length > 0) {
								resolve({ error: rr.refuseReason, reason: serverRefusalReason(rr.refuseReason) });
							} else {
								resolve({
									relayServer: rr.relayServer || '',
									uuid: rr.uuid || '',
									pk: rr.pk || null,
									callerSecret: rr.ndCallerSecret || ''
								});
							}
							return;
						}
					} catch (err) {
						console.warn('[RDFileConnection] signal relay decode:', fieldOf(err, 'message'));
					}
				}
			};
			conn.on('rendezvous:message', handler);
			conn.on('rendezvous:close', closed);
		});
	}

	_handleRelayData(rawData: ArrayBuffer | ArrayLike<number>): void {
		try {
			const payload = rawData instanceof ArrayBuffer ? new Uint8Array(rawData) : new Uint8Array(rawData);
			if (payload.length > 0) this._handleRelayMessage(payload);
		} catch (err) {
			console.warn('[RDFileConnection] relay decode:', fieldOf(err, 'message'));
		}
	}

	/**
	 * Same handshake as the desktop session (RDSession._handleRelayMessage):
	 * the device's SignedId first, checked, then only encrypted frames. Any
	 * gap ends the session before the login.
	 */
	_handleRelayMessage(frameData: Uint8Array): void {
		if (this._state === 'error' || this._state === 'disconnected') return;
		if (!this._relayConfirmReceived) {
			this._relayConfirmReceived = true;
			try {
				const rdvMsg = this.proto.decodeRendezvous(frameData);
				if (rdvMsg.relayResponse) return;
			} catch {
				// First frame is a peer Message, not relay confirmation
			}
		}

		if (!this._keyExchangeDone) {
			let first: Message | null;
			try {
				first = this.proto.decodeMessage(frameData);
			} catch {
				first = null;
			}
			if (!first || !first.signedId) {
				this._fail('Handshake failed: the device did not identify itself');
				return;
			}
			this._handleSignedId(first.signedId);
			return;
		}

		let data = frameData;
		const spec = this.crypto.tryDecrypt(new Uint8Array(data));
		if (spec) {
			this.crypto.commitDecrypt(spec.seq);
			data = spec.plaintext;
			this._peerEncryptionConfirmed = true;
		} else if (this._peerEncryptionConfirmed) {
			return;
		} else {
			this._fail('Handshake failed: the device did not encrypt the connection');
			return;
		}

		const msg = this.proto.decodeMessage(data);
		this._dispatchMessage(msg);
	}

	/** End the session: the pending login fails with the reason */
	_fail(reason: string): void {
		const err = new Error(reason);
		if (this._loginReject) {
			this._loginReject(err);
			return;
		}
		this._setState('error');
		this._emit('error', reason);
		this.disconnect();
	}

	_dispatchMessage(msg: Message): void {
		// The device's TestDelay goes back as it came, as the screen session
		// answers it: the device closes a connection it heard nothing from for
		// 30 seconds, and the relay one that sent nothing that long, so an
		// idle terminal or file session would end there
		if (msg.testDelay) {
			if (!msg.testDelay.fromClient) {
				this._sendPeerMessageRaw({
					testDelay: {
						time: msg.testDelay.time,
						fromClient: false,
						lastDelay: msg.testDelay.lastDelay || 0,
						targetBitrate: msg.testDelay.targetBitrate || 0
					}
				});
			}
			return;
		}
		if (this._handleOther(msg)) return;
		if (msg.hash) {
			this._loginChallenge = msg.hash.challenge || '';
			this._loginSalt = msg.hash.salt || '';
			if (this._pendingPassword != null && this._pendingPassword !== undefined) {
				this._authenticate(this._pendingPassword).catch((e: unknown) => {
					if (this._loginReject) this._loginReject(e);
				});
			}
			return;
		}
		if (msg.loginResponse) {
			this._handleLoginResponse(msg.loginResponse);
			return;
		}
		if (msg.fileResponse) {
			this._emit('file_response', msg.fileResponse);
			return;
		}
		if (msg.fileAction) {
			this._emit('file_action', msg.fileAction);
			return;
		}
	}

	_handleSignedId(signedId: SignedId): void {
		const checked = RDCrypto.checkPeer(
			signedId.id,
			this._peerSignedPk,
			this.opts.serverPubKey || '',
			this.deviceId,
			this.proto.types.IdPk
		);
		if ('error' in checked) {
			this._fail(checked.error);
			return;
		}
		const tooOld = kxBelowMinimum(checked.offered, this._minKxVersion);
		if (tooOld) {
			this._fail(tooOld);
			return;
		}

		try {
			this.crypto.generateKeyPair();
			this.crypto.generateSymmetricKey();
			this.crypto.setPeerPublicKey(checked.peerPk, checked.kxVersion, checked.hybrid);
			this._completeKeyExchange();
		} catch (err) {
			this._fail(KX_FAILED + (err instanceof Error ? err.message : String(err)));
			return;
		}

		// Unattended / no-password peers may send loginResponse without Hash
		if (this._pendingPassword === '' && this._loginResolve) {
			this._authenticate('').catch((e: unknown) => {
				if (this._loginReject) this._loginReject(e);
			});
		}
	}

	_completeKeyExchange(): void {
		if (this._keyExchangeDone) return;
		// Set by _handleSignedId just before
		const peerPk = this.crypto.peerPk;
		if (!peerPk) return;
		const keyMsg = this.crypto.createSymmetricKeyMsg(peerPk);
		const pkMsg = this.proto.buildPublicKey(
			keyMsg.asymmetricValue,
			keyMsg.symmetricValue,
			keyMsg.kxVersion,
			keyMsg.ndKemCt
		);
		this._sendPeerMessageRaw(pkMsg);
		this.crypto.enabled = true;
		this.crypto._sendSeq = 0;
		this.crypto._recvSeq = 0;
		this._keyExchangeDone = true;
	}

	_sendPeerMessageRaw(msgObj: MessageInit): void {
		let data = this.proto.serializeMessage(msgObj);
		if (this.crypto.enabled) data = this.crypto.processOutgoing(data);
		this.conn.sendRelay(data);
	}

	_handleLoginResponse(resp: LoginResponse): void {
		if (resp.error && resp.error.length > 0) {
			const errLower = (resp.error || '').toLowerCase();
			if (errLower.includes('wrong 2fa') || errLower.includes('invalid 2fa')) {
				this._stopLoginTimeout();
				this._emit('2fa_error', resp.error);
				return;
			}
			// The same answers the desktop session takes as a request for the code (RDSession._is2faRequiredError)
			if (
				errLower.includes('2fa required') ||
				errLower.includes('totp') ||
				errLower.includes('verification code')
			) {
				// A terminal and its files have no form for the code: the sign-in ends instead of waiting
				if (!this._listeners['2fa_required']?.length) {
					this._loginReject?.(new Error(tf('remote.2fa_required', 'Two-factor code required')));
					return;
				}
				this._stopLoginTimeout();
				this._emit('2fa_required');
				return;
			}
			if (this._loginReject) this._loginReject(new Error(resp.error));
			this._emit('login_error', resp.error);
			return;
		}
		if (this._loginResolve) this._loginResolve();
	}
}
