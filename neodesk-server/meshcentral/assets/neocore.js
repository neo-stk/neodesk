// This file runs inside MeshAgent's own JavaScript engine on the managed
// device, not in Node or a browser: the server sends it to the agent as its
// core module (meshcore.go). It is the one JavaScript program the
// repository keeps on purpose; the other .js files are test fixtures that
// stand for a web app's build output.

/*
 * NeoCore, the NeoDesk MeshAgent module (AGPL-3.0).
 * SPDX-License-Identifier: AGPL-3.0-only
 * Copyright (c) BetterDesk contributors
 *
 * Tunnel KVM / terminal / files, consent prompts, WebRTC relay handoff,
 * PowerShell terminals (p=6/9), and runcommands.
 */
'use strict';

process.on('uncaughtException', function (ex) {
    try {
        require('MeshAgent').SendCommand({ action: 'msg', type: 'console', value: 'NeoCore: ' + ex });
    } catch (e) { /* ignore */ }
});

var mesh = require('MeshAgent');
var http = require('http');
var childProcess = require('child_process');
var fs = require('fs');
// MeshAgent's JS engine has no 'path' module, so join paths ourselves
// (require('path') would throw and stop the whole core from loading).
function joinPath(a, b) {
    var sep = (process.platform === 'win32') ? '\\' : '/';
    if (a.length > 0 && a.charAt(a.length - 1) === sep) { return a + b; }
    return a + sep + b;
}

var MESHRIGHT_REMOTECONTROL = 8;
var MESHRIGHT_REMOTEVIEW = 256;
var MESHRIGHT_NOTERMINAL = 512;
var MESHRIGHT_NOFILES = 1024;
var MESHRIGHT_NODESKTOP = 65536;
var MESHRIGHT_ADMIN = 0xFFFFFFFF;

// MeshCentral's numbers
var CONSENT_DESKTOP_NOTIFY = 1;
var CONSENT_DESKTOP = 8;
var CONSENT_TERMINAL = 16;
var CONSENT_FILES = 32;
var CONSENT_CONNECTION_BAR = 64;

var CTRL = '102938';

var tunnels = {};
var nextTunnelIndex = 1;
var commands = {}; // the running commands: a process nobody holds may be collected
var nextCommandIndex = 1;
var reconnectTimer = null; // held here: a timer nobody holds may be collected
var rtcModule = null;

try { rtcModule = require('ILibWebRTC'); } catch (ex1) {
    try { if (mesh.rtc) rtcModule = mesh.rtc; } catch (ex2) { /* ignore */ }
}

var meshCoreObj = {
    action: 'coreinfo',
    value: 'NeoCore',
    caps: 14,
    root: false,
    // This core asks the person before a session, port tunnels too, and opens
    // nothing without a yes. The server asks only through a core that says so.
    asks: 1
};

try {
    meshCoreObj.root = require('user-sessions').isRoot();
} catch (ex) { /* ignore */ }

if (mesh.hasKVM === 1) {
    try {
        if (process.platform === 'win32' || process.platform === 'darwin' ||
            (require('monitor-info').kvm_x11_support)) {
            meshCoreObj.caps |= 1;
        } else if (process.platform === 'linux' || process.platform === 'freebsd') {
            require('monitor-info').on('kvmSupportDetected', function () {
                meshCoreObj.caps |= 1;
                meshCoreObjChanged();
            });
        }
    } catch (ex) { /* ignore */ }
}

function meshCoreObjChanged() {
    try { mesh.SendCommand(meshCoreObj); } catch (ex) { /* ignore */ }
}

function ctrlMsg(type, fields) {
    var o = { ctrlChannel: CTRL, type: type };
    if (fields) {
        for (var k in fields) o[k] = fields[k];
    }
    return JSON.stringify(o);
}

function getServerTargetUrl(path) {
    var x = mesh.ServerUrl;
    if (x == null) return null;
    x = http.parseUri(x);
    if (x == null) return null;
    return x.protocol + '//' + x.host + ':' + x.port + '/' + (path || '');
}

function getServerTargetUrlEx(url) {
    if (url.substring(0, 2) === '*/') return getServerTargetUrl(url.substring(2));
    return url;
}

function certDigest(cert) {
    return cert.digest.split(':').join('').toLowerCase();
}

// A tunnel goes to the server the control channel goes to, so it shows the
// same certificate, or the one the server names: that is a renewed one.
function tunnel_checkServerIdentity(certs) {
    if (certs == null || certs.length === 0 || certs[0].digest == null) {
        throw new Error('BadCert');
    }
    var tunnelDigest = certDigest(certs[0]);
    var named = tunnel_checkServerIdentity.servertlshash;
    if (named != null && named.toLowerCase() === tunnelDigest) return;
    var info = require('MeshAgent').ServerInfo;
    if (info != null && info.ControlChannelCertificate != null &&
        certDigest(info.ControlChannelCertificate) === tunnelDigest) return;
    // Without a named one the certificate may have been renewed since the
    // control channel was opened: opened again, it shows the present one.
    if (named == null) reconnectTimer = setTimeout(function () { mesh.disconnect(); }, 1000);
    throw new Error('BadCert');
}

function tunnel_onError(e) {
    try { mesh.SendCommand({ action: 'log', msg: 'Tunnel error: ' + this.url + ' ' + e }); } catch (ex) { /* ignore */ }
}

function tunnel_finalized() { delete tunnels[this.index]; }

function needsConsent(httprequest, flag) {
    return (httprequest.consent & flag) !== 0;
}

// Why the question brought no yes. A timeout has other words on each system,
// so the time that went by decides it.
function consentRefusal(e, ms, timeout, child) {
    var text = String(e).toLowerCase();
    // zenity ends the same way after a No and when it finds no screen
    if (child && child.stderr && String(child.stderr.str).indexOf('cannot open display') >= 0) return notShown();
    if (text.indexOf('not logged in') >= 0 || text.indexOf('no users logged in') >= 0) return 'nobody';
    if (text.indexOf('timeout') >= 0 || ms >= (timeout - 1) * 1000) return 'timeout';
    // Windows gives the number of the button: 7 is No, 2 the closed window
    if (text === 'denied' || text === '7' || text === '2') return 'refused';
    return notShown();
}

function notShown() {
    try { require('user-sessions').consoleUid(); } catch (ex) { return 'nobody'; }
    return 'failed';
}

// Asks the person at the computer and calls onOk after a yes. Everything else,
// a question that can't be shown too, ends the tunnel. The server is told what
// came of it; before a yes it passes nothing else on.
function consentAsk(ws, onOk) {
    var opts = ws.httprequest.soptions || {};
    var timeout = opts.consentTimeout || 30;
    var text = opts.consentMsg || (ws.httprequest.realname + ' wants to connect to this computer. Allow it?');
    var started = Date.now();
    var answered = false;
    var finish = function (state) {
        if (answered) return;
        answered = true;
        if (ws._consentTimer) { clearTimeout(ws._consentTimer); ws._consentTimer = null; }
        ws._consentpromise = null;
        ws.write(ctrlMsg('ask', { state: state }));
        if (state !== 'allowed') {
            // An end right after it can overtake the answer
            ws._consentTimer = setTimeout(function () { ws._consentTimer = null; ws.end(); }, 500);
            return;
        }
        // A port tunnel goes on by itself once its target is connected
        if (onOk(ws) !== false) ws.resume();
    };
    ws.write(ctrlMsg('ask', { state: 'waiting' }));
    ws.pause();
    try {
        var pr = require('message-box').create(opts.consentTitle || 'NeoDesk', text, timeout);
        ws._consentpromise = pr;
        // Held by the socket: a timer nobody holds may be collected
        ws._consentTimer = setTimeout(function () {
            finish('timeout');
            try { pr.close(); } catch (ex) { /* ignore */ }
        }, (timeout + 5) * 1000);
        pr.then(function () { finish('allowed'); },
            function (e) { finish(consentRefusal(e, Date.now() - started, timeout, pr.child)); });
    } catch (ex) {
        finish(consentRefusal(ex, 0, timeout));
    }
}

function consentClose(ws) {
    if (ws._consentTimer) { clearTimeout(ws._consentTimer); ws._consentTimer = null; }
    if (ws._consentpromise && ws._consentpromise.close) try { ws._consentpromise.close(); } catch (ex) { /* ignore */ }
    ws._consentpromise = null;
}

function hasRemoteControl(httprequest) {
    return httprequest.rights === MESHRIGHT_ADMIN ||
        ((httprequest.rights & MESHRIGHT_REMOTECONTROL) !== 0 &&
            (httprequest.rights & MESHRIGHT_REMOTEVIEW) === 0);
}

function onTunnelUpgrade(response, s) {
    this.s = s;
    s.httprequest = this;
    s.tunnel = this;
    s.end = onTunnelClosed;
    s.descriptorMetadata = 'NeoCore_relayTunnel';

    if (mesh.idleTimeout != null) {
        s.setTimeout(mesh.idleTimeout * 1000);
        s.on('timeout', function () { this.ping(); this.setTimeout(mesh.idleTimeout * 1000); });
    }

    if (this.tcpport != null || this.udpport != null) {
        var start = this.tcpport != null ? startTcpRelay : startUdpRelay;
        if (this.consent) {
            // The browser is there with the relay's first message, which the
            // relay's own handler would have skipped
            s.data = function () {
                this.removeAllListeners('data');
                consentAsk(this, function (ws) { return start(ws, false); });
            };
        } else {
            start(s, true);
        }
    } else {
        s.data = onTunnelData;
    }
}

// skip says that the relay's first message, its connect signal, is still to come
function startTcpRelay(s, skip) {
    var req = s.httprequest;
    s.pause();
    if (skip) s.data = onTcpRelayServerTunnelData;
    var opts = { port: parseInt(req.tcpport, 10), host: req.tcpaddr || '127.0.0.1' };
    s.tcprelay = require('net').createConnection(opts, onTcpRelayTargetTunnelConnect);
    s.tcprelay.peerindex = req.index;
    s.tcprelay.skip = skip;
    return false;
}

function startUdpRelay(s) {
    var req = s.httprequest;
    s.data = onUdpRelayServerTunnelData;
    s.udprelay = require('dgram').createSocket({ type: 'udp4' });
    s.udprelay.bind({ port: 0 });
    s.udprelay.peerindex = req.index;
    s.udprelay.on('message', onUdpRelayTargetTunnelConnect);
    s.udprelay.udpport = req.udpport;
    s.udprelay.udpaddr = req.udpaddr;
}

function onTcpRelayTargetTunnelConnect() {
    var peerTunnel = tunnels[this.peerindex];
    this.pipe(peerTunnel.s);
    if (this.skip) peerTunnel.s.first = true;
    else peerTunnel.s.pipe(this, { dataTypeSkip: 1 });
    peerTunnel.s.resume();
}

function onTcpRelayServerTunnelData(data) {
    if (this.first === true) {
        this.first = false;
        this.pipe(this.tcprelay, { dataTypeSkip: 1 });
    }
}

function onUdpRelayTargetTunnelConnect(data) { tunnels[this.peerindex].s.write(data); }

function onUdpRelayServerTunnelData(data) {
    // Text is the relay's connect signal and the browser's protocol number
    if (typeof data === 'string') return;
    this.udprelay.send(data, parseInt(this.udprelay.udpport, 10), this.udprelay.udpaddr || '127.0.0.1');
}

function onTunnelClosed() {
    consentClose(this);
    if (tunnels[this.httprequest.index] == null) return;
    if (this.webrtc) {
        try { this.webrtc.close(); } catch (ex) { /* ignore */ }
        delete this.webrtc;
    }
    delete tunnels[this.httprequest.index];
    if (this.tunnel) { this.tunnel.s = null; this.tunnel = null; }
    this.removeAllListeners('data');
}

// The browser names the protocol, the server opened the tunnel for one: a
// desktop tunnel starts no terminal and opens no files. Every kind of
// terminal comes over p=1.
function isTunnelProtocol(httprequest) {
    var p = httprequest.protocol;
    if (p === 6 || p === 8 || p === 9) p = 1;
    return p === httprequest.opened;
}

function onTunnelData(data) {
    if (this.httprequest.upload && typeof data === 'object' && data[0] === 0) {
        receiveUpload(this, data);
        return;
    }

    if (this.httprequest.state === 0) {
        if (data === 'c' || data === 'cr') this.httprequest.state = 1;
        return;
    }

    if (this.httprequest.protocol === 0) {
        if (data.length > 3 && data[0] === '{') {
            onTunnelControlData(data, this);
            return;
        }
        this.httprequest.protocol = parseInt(data, 10);
        if (isNaN(this.httprequest.protocol)) this.httprequest.protocol = 0;
        if (this.httprequest.protocol !== 0 && !isTunnelProtocol(this.httprequest)) {
            this.end();
            return;
        }

        if (this.httprequest.protocol === 1 || this.httprequest.protocol === 6 ||
            this.httprequest.protocol === 8 || this.httprequest.protocol === 9) {
            startTerminalTunnel(this, this.httprequest.protocol);
        } else if (this.httprequest.protocol === 2) {
            startKvmTunnel(this);
        } else if (this.httprequest.protocol === 5) {
            startFilesTunnel(this);
        }
        return;
    }

    if (this.httprequest.protocol === 1 || this.httprequest.protocol === 6 ||
        this.httprequest.protocol === 8 || this.httprequest.protocol === 9) {
        // The window's size and other control messages are no input
        if (typeof data === 'string' && data.indexOf('{"ctrlChannel"') === 0) {
            onTunnelControlData(data, this);
            return;
        }
        if (this.httprequest.process && this.httprequest.process.stdin) {
            this.httprequest.process.stdin.write(data);
        } else if (this.httprequest._term) {
            this.httprequest._term.write(data);
        }
    } else if (this.httprequest.protocol === 5) {
        handleFilesCommand(this, data);
    }
}

function onTunnelControlData(data, ws) {
    var obj;
    if (typeof data === 'string') {
        try { obj = JSON.parse(data); } catch (ex) { return; }
    } else obj = data;

    if (obj.ctrlChannel !== CTRL) return;

    switch (obj.type) {
        case 'termsize':
            if (ws.httprequest.process && ws.httprequest.process.tcsetsize) {
                ws.httprequest.process.tcsetsize(obj.rows, obj.cols);
            } else if (ws.httprequest._term && ws.httprequest._term.tcsetsize) {
                ws.httprequest._term.tcsetsize(obj.rows, obj.cols);
            } else if (ws.httprequest._dispatcher) {
                resizeWinTerminal(ws.httprequest, obj.cols, obj.rows);
            }
            break;
        case 'webrtc0':
            if (ws.httprequest.protocol === 2 && ws.httprequest.desktop && ws.httprequest.desktop.kvm) {
                ws.httprequest.desktop.kvm.unpipe(ws);
            } else if (ws.httprequest._term) {
                ws.httprequest._term.unpipe(ws);
            } else if (ws.httprequest.process && ws.httprequest.process.stdout) {
                ws.httprequest.process.stdout.unpipe(ws);
                ws.httprequest.process.stderr.unpipe(ws);
            }
            ws.write(ctrlMsg('webrtc1'));
            break;
        case 'webrtc1':
            if (ws.httprequest.protocol === 2 && ws.webrtc && ws.webrtc.rtcchannel &&
                ws.httprequest.desktop && ws.httprequest.desktop.kvm && hasRemoteControl(ws.httprequest)) {
                ws.unpipe(ws.httprequest.desktop.kvm);
                ws.webrtc.rtcchannel.pipe(ws.httprequest.desktop.kvm, { dataTypeSkip: 1, end: false });
            } else if (ws.webrtc && ws.webrtc.rtcchannel && ws.httprequest._term) {
                ws.unpipe(ws.httprequest._term);
                ws.webrtc.rtcchannel.pipe(ws.httprequest._term, { dataTypeSkip: 1, end: false });
            } else if (ws.webrtc && ws.webrtc.rtcchannel && ws.httprequest.process) {
                ws.unpipe(ws.httprequest.process.stdin);
                ws.webrtc.rtcchannel.pipe(ws.httprequest.process.stdin, { dataTypeSkip: 1, end: false });
            }
            ws.resume();
            ws.write(ctrlMsg('webrtc2'));
            break;
        case 'webrtc2':
            if (ws.httprequest.protocol === 2 && ws.webrtc && ws.webrtc.rtcchannel &&
                ws.httprequest.desktop && ws.httprequest.desktop.kvm) {
                ws.httprequest.desktop.kvm.pipe(ws.webrtc.rtcchannel, { dataTypeSkip: 1 });
            } else if (ws.webrtc && ws.webrtc.rtcchannel && ws.httprequest._term) {
                ws.httprequest._term.pipe(ws.webrtc.rtcchannel, { dataTypeSkip: 1, end: false });
            } else if (ws.webrtc && ws.webrtc.rtcchannel && ws.httprequest.process) {
                ws.httprequest.process.stdout.pipe(ws.webrtc.rtcchannel, { dataTypeSkip: 1, end: false });
                ws.httprequest.process.stderr.pipe(ws.webrtc.rtcchannel, { dataTypeSkip: 1, end: false });
            }
            break;
        case 'offer':
            if (!rtcModule || !obj.sdp) return;
            ws.webrtc = rtcModule.createConnection();
            ws.webrtc.websocket = ws;
            ws.webrtc.once('~', function () { delete ws.webrtc; });
            ws.webrtc.on('dataChannel', function (channel) {
                ws.rtcchannel = channel;
                channel.httprequest = ws.httprequest;
            });
            if (ws.httprequest.webrtcconfig && ws.httprequest.webrtcconfig.iceServers && rtcModule.setTurn) {
                try {
                    var servers = ws.httprequest.webrtcconfig.iceServers;
                    for (var i = 0; i < servers.length; i++) {
                        var urls = servers[i].urls || [];
                        for (var j = 0; j < urls.length; j++) {
                            if (urls[j].indexOf('turn:') === 0) {
                                var parts = urls[j].replace('turn:', '').split(':');
                                rtcModule.setTurn({
                                    Host: parts[0],
                                    Port: parseInt(parts[1] || '3478', 10),
                                    Username: servers[i].username,
                                    Password: servers[i].credential
                                });
                            }
                        }
                    }
                } catch (ex) { /* ignore */ }
            }
            try {
                ws.webrtc.setLocalDescription(obj.sdp, function (answer) {
                    ws.write(ctrlMsg('answer', { sdp: answer }));
                });
            } catch (ex) { /* ignore */ }
            break;
        case 'answer':
            if (ws.webrtc && obj.sdp) {
                try { ws.webrtc.setRemoteDescription(obj.sdp); } catch (ex) { /* ignore */ }
            }
            break;
        case 'candidate':
            if (ws.webrtc && obj.candidate) {
                try { ws.webrtc.addIceCandidate(obj.candidate); } catch (ex) { /* ignore */ }
            }
            break;
        default:
            break;
    }
}

// The pseudo console of Windows, in a process of its own: closing one can
// hang the process. The agent brings no terminal module on Windows, so the
// server sends win-virtual-terminal.js with this core (meshcore.go).
function spawnWinTerminal(ws, protocol, cols, rows) {
    var vt = require('win-virtual-terminal');
    if (!vt.supported) throw 'The terminal needs Windows 10 version 1809, Windows Server 2019 or later.';
    var powerShell = protocol === 6 || protocol === 9;
    if (powerShell && !vt.PowerShellCapable()) throw 'PowerShell is not installed on this computer.';
    var dispatcher = require('win-dispatcher').dispatch({
        modules: [{ name: 'win-virtual-terminal', script: getJSModule('win-virtual-terminal') }],
        launch: { module: 'win-virtual-terminal', method: powerShell ? 'StartPowerShell' : 'Start', args: [cols, rows] }
    });
    ws.httprequest._dispatcher = dispatcher;
    dispatcher.tunnel = ws;
    dispatcher.on('connection', onPseudoConsole);
}

function onPseudoConsole(term) {
    var ws = this.tunnel;
    this.tunnel = null;
    // The browser may have left while the process started
    if (!ws || !ws.httprequest || tunnels[ws.httprequest.index] == null) {
        term.end();
        return;
    }
    ws.httprequest._term = term;
    term.tunnel = ws;
    term.pipe(ws, { dataTypeSkip: 1, end: false });
    term.on('end', onPseudoConsoleEnd);
    // The process takes a size once its console is there, and says nothing
    // when it is. The engine drops a timer nobody holds.
    ws.httprequest._termTimer = setTimeout(onPseudoConsoleReady, 1000, ws.httprequest);
}

function onPseudoConsoleReady(httprequest) {
    httprequest._termTimer = null;
    httprequest._termReady = true;
    if (httprequest._termSize) resizeWinTerminal(httprequest, httprequest._termSize[0], httprequest._termSize[1]);
}

function onPseudoConsoleEnd() {
    var ws = this.tunnel;
    this.tunnel = null;
    if (ws) ws.end();
}

function resizeWinTerminal(httprequest, cols, rows) {
    httprequest._termSize = [cols, rows];
    if (!httprequest._termReady || !httprequest._dispatcher || !httprequest._dispatcher.invoke) return;
    try { httprequest._dispatcher.invoke('resizeTerminal', [cols, rows]); } catch (ex) { /* ignore */ }
}

function terminalReady(ws) {
    ws.removeAllListeners('data');
    ws.on('data', onTunnelData);
}

function startTerminalTunnel(ws, protocol) {
    if ((ws.httprequest.rights & MESHRIGHT_REMOTECONTROL) === 0 ||
        (ws.httprequest.rights !== MESHRIGHT_ADMIN && (ws.httprequest.rights & MESHRIGHT_NOTERMINAL) !== 0)) {
        ws.end();
        return;
    }
    ws.descriptorMetadata = 'Remote Terminal';
    ws.end = terminal_tunnel_end;
    ws.httprequest.terminalProtocol = protocol;

    var begin = function () {
        var cols = 120, rows = 40;
        if (process.platform === 'win32') {
            try {
                spawnWinTerminal(ws, protocol, cols, rows);
            } catch (ex) {
                ws.write(ctrlMsg('console', { msg: ex.toString(), msgid: 2 }));
                ws.end();
                return;
            }
        } else {
            try {
                var term = childProcess.execFile('/bin/sh', ['sh'], { type: childProcess.SpawnTypes.TERM });
                ws.httprequest.process = term;
                term.stdout.pipe(ws, { dataTypeSkip: 1 });
                term.stderr.pipe(ws, { dataTypeSkip: 1 });
                ws.pipe(term.stdin, { dataTypeSkip: 1, end: false });
                term.on('exit', function () { ws.end(); });
            } catch (ex) {
                ws.write(ctrlMsg('console', { msg: ex.toString(), msgid: 2 }));
                ws.end();
                return;
            }
        }
        terminalReady(ws);
    };

    if (needsConsent(ws.httprequest, CONSENT_TERMINAL)) {
        consentAsk(ws, begin);
    } else {
        begin();
    }
}

function terminal_tunnel_end() {
    if (this.httprequest.process) try { this.httprequest.process.kill(); } catch (ex) { /* ignore */ }
    if (this.httprequest._term) try { this.httprequest._term.end(); } catch (ex) { /* ignore */ }
    this.httprequest._dispatcher = null;
    onTunnelClosed.call(this);
}

function kvm_consent_ok(ws) {
    // The desktop is taken here, not while the person is still asked. All
    // sessions of a computer share its stream, so it counts them.
    var kvm = mesh.getRemoteDesktopStream(ws.tsid);
    kvm.sessions = (kvm.sessions || 0) + 1;
    ws.httprequest.desktop = { state: 0, kvm: kvm, tunnel: ws };
    ws.desktop = ws.httprequest.desktop;
    kvm.pipe(ws, { dataTypeSkip: 1 });
    if (needsConsent(ws.httprequest, CONSENT_DESKTOP_NOTIFY)) {
        try {
            var who = ws.httprequest.realname || ws.httprequest.username || 'operator';
            require('toaster').Toast('NeoDesk', 'Remote desktop session started by ' + who, ws.tsid);
        } catch (ex) { /* ignore */ }
    }
    if ((ws.httprequest.desktopviewonly !== true) && hasRemoteControl(ws.httprequest)) {
        ws.pipe(ws.httprequest.desktop.kvm, { dataTypeSkip: 1, end: false });
    } else {
        ws.on('data', onKvmViewData);
    }
}

// The desktop's control messages; the input is piped (kvm_consent_ok)
function onKvmControlData(data) {
    if (typeof data === 'string' && data[0] === '{') onTunnelControlData(data, this);
}

// What a session that only watches may send: compression, refresh, pause,
// the list and choice of displays, the frame rate. Keys and mouse are left out.
var KVM_VIEW_COMMANDS = { 5: 1, 6: 1, 8: 1, 11: 1, 12: 1, 13: 1 };

function onKvmViewData(data) {
    if (typeof data === 'string') return;
    var kvm = this.httprequest.desktop && this.httprequest.desktop.kvm;
    for (var off = 0; kvm && off + 4 <= data.length;) {
        var size = (data[off + 2] << 8) | data[off + 3];
        if (size < 4 || off + size > data.length) return;
        if (data[off] === 0 && KVM_VIEW_COMMANDS[data[off + 1]]) kvm.write(data.slice(off, off + size));
        off += size;
    }
}

function startKvmTunnel(ws) {
    if (((ws.httprequest.rights & MESHRIGHT_REMOTECONTROL) === 0 &&
        (ws.httprequest.rights & MESHRIGHT_REMOTEVIEW) === 0) ||
        (ws.httprequest.rights !== MESHRIGHT_ADMIN && (ws.httprequest.rights & MESHRIGHT_NODESKTOP) !== 0)) {
        ws.end();
        return;
    }
    ws.descriptorMetadata = 'Remote KVM';

    var tsid = null;
    if (ws.httprequest.xoptions && typeof ws.httprequest.xoptions.tsid === 'number') {
        tsid = ws.httprequest.xoptions.tsid;
    }
    mesh._tsid = tsid;
    ws.tsid = tsid;

    ws.end = kvm_tunnel_end;

    ws.removeAllListeners('data');
    ws.on('data', onKvmControlData);

    if (needsConsent(ws.httprequest, CONSENT_DESKTOP)) {
        consentAsk(ws, kvm_consent_ok);
    } else {
        kvm_consent_ok(ws);
    }
}

function kvm_tunnel_end() {
    var desk = this.httprequest.desktop;
    if (desk && desk.kvm) {
        try {
            this.unpipe(desk.kvm);
            desk.kvm.unpipe(this);
        } catch (ex) { /* ignore */ }
        // The last one ends it
        try { if (--desk.kvm.sessions <= 0) desk.kvm.end(); } catch (ex) { /* ignore */ }
        desk.kvm = null;
    }
    onTunnelClosed.call(this);
}

function files_consent_ok(ws) {
    ws.write(ctrlMsg('console', { msg: null }));
}

function startFilesTunnel(ws) {
    if ((ws.httprequest.rights & MESHRIGHT_REMOTECONTROL) === 0 ||
        (ws.httprequest.rights !== MESHRIGHT_ADMIN && (ws.httprequest.rights & MESHRIGHT_NOFILES) !== 0)) {
        ws.end();
        return;
    }
    ws.descriptorMetadata = 'Remote Files';
    ws.end = files_tunnel_end;
    ws.removeAllListeners('data');
    ws.on('data', onTunnelData);

    if (needsConsent(ws.httprequest, CONSENT_FILES)) {
        consentAsk(ws, files_consent_ok);
    } else {
        files_consent_ok(ws);
    }
}

function files_tunnel_end() {
    closeDownload(this.httprequest);
    closeUpload(this.httprequest);
    onTunnelClosed.call(this);
}

function fileMessage(ws, action, reqid) {
    fileAnswer(ws, { action: action, reqid: reqid });
}

function fileAnswer(ws, message) {
    ws.write(Buffer.from(JSON.stringify(message)));
}

// A download goes out as downloadstart, pieces with a zero byte in front,
// which no message starts with, and downloaddone. The browser acknowledges
// each piece; at most FILE_WINDOW are on their way, so a large file does not
// pile up in the agent's memory.
var FILE_PIECE = 16384;
var FILE_WINDOW = 32;

function startDownload(ws, cmd) {
    var hr = ws.httprequest;
    closeDownload(hr);
    try {
        hr.download = { fd: fs.openSync(cmd.path, 'rb'), reqid: cmd.reqid };
    } catch (ex) {
        fileMessage(ws, 'downloaderror', cmd.reqid);
        return;
    }
    fileMessage(ws, 'downloadstart', cmd.reqid);
    for (var i = 0; i < FILE_WINDOW && hr.download; i++) sendPiece(ws);
}

function sendPiece(ws) {
    var hr = ws.httprequest;
    var piece = Buffer.alloc(FILE_PIECE + 1);
    var size;
    try {
        size = fs.readSync(hr.download.fd, piece, { offset: 1, length: FILE_PIECE });
    } catch (ex) {
        fileMessage(ws, 'downloaderror', hr.download.reqid);
        closeDownload(hr);
        return;
    }
    if (size > 0) {
        piece[0] = 0;
        ws.write(piece.slice(0, size + 1));
        return;
    }
    fileMessage(ws, 'downloaddone', hr.download.reqid);
    closeDownload(hr);
}

function closeDownload(hr) {
    if (!hr.download) return;
    try { fs.closeSync(hr.download.fd); } catch (ex) { /* ignore */ }
    hr.download = null;
}

// An upload's pieces come with a zero byte in front too, one after the
// other; each is acknowledged once it is written.
function receiveUpload(ws, data) {
    var hr = ws.httprequest;
    try {
        if (data.length > 1 && fs.writeSync(hr.upload.fd, data, 1, data.length - 1) !== data.length - 1) throw 'disk full';
        fileMessage(ws, 'uploadack', hr.upload.reqid);
    } catch (ex) {
        fileMessage(ws, 'uploaderror', hr.upload.reqid);
        closeUpload(hr);
    }
}

function closeUpload(hr) {
    if (!hr.upload) return;
    try { fs.closeSync(hr.upload.fd); } catch (ex) { /* ignore */ }
    hr.upload = null;
}

function getDirectoryInfo(dirPath) {
    var ret = { action: 'ls', path: dirPath, dir: [] };
    try {
        var base = dirPath || (process.platform === 'win32' ? 'C:\\' : '/');
        var names = fs.readdirSync(base);
        // The agent lists nothing for a folder that isn't there. Not asked
        // for a drive of Windows, which is no folder
        if (names.length === 0 && !/^[A-Za-z]:[\\/]?$/.test(base) && !fs.existsSync(base)) ret.error = 'gone';
        for (var i = 0; i < names.length; i++) {
            var full = joinPath(base, names[i]);
            try {
                var st = fs.statSync(full);
                // t as in MeshCentral: 2 a folder, 3 a file
                ret.dir.push({ n: names[i], s: st.size, t: st.isDirectory() ? 2 : 3, dt: Math.floor(Date.parse(st.mtime) / 1000) || 0 });
            } catch (ex) { /* skip */ }
        }
    } catch (ex) { ret.error = ex.toString(); }
    return ret;
}

function handleFilesCommand(ws, data) {
    var cmd;
    try { cmd = JSON.parse(data); } catch (ex) { return; }
    if (cmd.ctrlChannel === CTRL) {
        onTunnelControlData(cmd, ws);
        return;
    }
    if (!cmd.action) return;
    if (cmd.path && process.platform !== 'win32' && cmd.path[0] !== '/') cmd.path = '/' + cmd.path;

    switch (cmd.action) {
        case 'ls': {
            var response = getDirectoryInfo(cmd.path);
            response.reqid = cmd.reqid;
            ws.write(Buffer.from(JSON.stringify(response)));
            break;
        }
        case 'mkdir': {
            var taken = fs.existsSync(cmd.path);
            try { if (!taken) fs.mkdirSync(cmd.path); } catch (ex) { /* said below */ }
            fileAnswer(ws, { action: 'mkdir', reqid: cmd.reqid, path: cmd.path, error: taken ? 'exists' : fs.existsSync(cmd.path) ? undefined : 'access' });
            break;
        }
        case 'rm': {
            var names = cmd.delfiles || [];
            for (var j = 0; j < names.length; j++) deleteEntry(ws, cmd, String(names[j]));
            break;
        }
        case 'download':
            startDownload(ws, cmd);
            break;
        case 'downloadack':
            if (ws.httprequest.download && ws.httprequest.download.reqid === cmd.reqid) sendPiece(ws);
            break;
        case 'downloadcancel':
            if (ws.httprequest.download && ws.httprequest.download.reqid === cmd.reqid) closeDownload(ws.httprequest);
            break;
        case 'upload':
            closeUpload(ws.httprequest);
            try {
                ws.httprequest.upload = { fd: fs.openSync(cmd.path, 'wb'), reqid: cmd.reqid };
            } catch (ex) {
                fileMessage(ws, 'uploaderror', cmd.reqid);
            }
            break;
        case 'uploaddone':
        case 'uploadcancel':
            if (!ws.httprequest.upload || ws.httprequest.upload.reqid !== cmd.reqid) break;
            // Closed before it is said to be there: the last bytes are written then
            closeUpload(ws.httprequest);
            if (cmd.action === 'uploaddone') fileMessage(ws, 'uploaddone', cmd.reqid);
            break;
        default: break;
    }
}

// deleteEntry deletes a file or a folder of cmd.path and answers once it is
// gone or can't be deleted. A name that isn't one of the folder's is refused.
function deleteEntry(ws, cmd, name) {
    var windows = process.platform === 'win32';
    var answer = function (gone) {
        fileAnswer(ws, { action: 'rm', reqid: cmd.reqid, path: cmd.path, name: name, error: gone ? undefined : 'access' });
    };
    if (!name || name === '.' || name === '..' || name.indexOf('/') >= 0 || (windows && name.indexOf('\\') >= 0)) {
        answer(false);
        return;
    }
    var target = joinPath(cmd.path || '/', name);
    if (windows) target = target.split('/').join('\\');
    try {
        // Takes a file, an empty folder and a link, never what a link points to
        if (cmd.rec && windows) fs.rmdirSync(target);
        else fs.unlinkSync(target);
    } catch (ex) {
        if (cmd.rec) deleteFolder(target, answer);
        else answer(!fs.existsSync(target));
        return;
    }
    answer(true);
}

// deleteFolder deletes a folder with what is in it. The agent's own file
// functions follow links and can't tell one, so the system's command does
// it, which removes the links it finds and leaves what they point to. On
// Windows the path is read from the environment after the line is parsed:
// nothing in a name is taken for a command.
function deleteFolder(target, answer) {
    var child;
    var index = nextCommandIndex++;
    var ignore = function () { };
    try {
        if (process.platform === 'win32') {
            child = childProcess.execFile(process.env.windir + '\\system32\\cmd.exe',
                ['cmd', '/d', '/v:on', '/c', 'rd /s /q "!NEODESK_FOLDER!"'], { env: { NEODESK_FOLDER: target } });
        } else {
            child = childProcess.execFile('/bin/rm', ['rm', '-rf', '--', target]);
        }
    } catch (ex) {
        answer(false);
        return;
    }
    commands[index] = child;
    child.stdout.on('data', ignore);
    child.stderr.on('data', ignore);
    child.on('exit', function () {
        delete commands[index];
        answer(!fs.existsSync(target));
    });
}

function openTunnel(data) {
    if (data.value == null) return;
    var xurl = getServerTargetUrlEx(data.value);
    if (xurl == null) return;

    xurl = xurl.split('$').join('%24').split('@').join('%40');
    var woptions = http.parseUri(xurl);
    woptions.perMessageDeflate = false;
    // codeql[js/disabling-certificate-validation]: Pin-based TLS via tunnel_checkServerIdentity for MeshAgent self-signed relay certs.
    woptions.rejectUnauthorized = 0;
    woptions.checkServerIdentity = tunnel_checkServerIdentity;
    woptions.checkServerIdentity.servertlshash = data.servertlshash;

    var tunnel = http.request(woptions);
    tunnel.upgrade = onTunnelUpgrade;
    tunnel.on('error', tunnel_onError);
    tunnel.sessionid = data.sessionid;
    tunnel.rights = (typeof data.rights === 'number') ? data.rights : MESHRIGHT_ADMIN;
    tunnel.consent = (typeof data.consent === 'number') ? data.consent : 0;
    tunnel.username = data.username || 'operator';
    tunnel.realname = data.realname || data.username || 'operator';
    tunnel.userid = data.userid;
    tunnel.desktopviewonly = data.desktopviewonly === true;
    tunnel.remoteaddr = data.remoteaddr;
    tunnel.state = 0;
    tunnel.url = xurl;
    tunnel.protocol = 0;
    tunnel.opened = parseInt((/[?&]p=(\d+)/.exec(xurl) || [])[1], 10);
    tunnel.soptions = data.soptions;
    tunnel.tcpaddr = data.tcpaddr;
    tunnel.tcpport = data.tcpport;
    tunnel.udpaddr = data.udpaddr;
    tunnel.udpport = data.udpport;
    tunnel.xoptions = data.xoptions;
    tunnel.webrtcconfig = data.webrtcconfig;

    var index = nextTunnelIndex++;
    tunnel.index = index;
    tunnels[index] = tunnel;
    tunnel.once('~', tunnel_finalized);
    tunnel.end();
}

function runCommands(data) {
    var options = {};
    if (data.runAsUser > 0) {
        try { options.uid = require('user-sessions').consoleUid(); } catch (ex) { /* ignore */ }
        options.type = childProcess.SpawnTypes.TERM;
    }
    if (data.runAsUser === 2 && options.uid == null) return;

    var child;
    var index = nextCommandIndex++;
    var replydata = '';
    var onOutput = function (c) { if (data.reply) replydata += c.toString(); };
    var onExit = function () {
        if (data.reply) {
            mesh.SendCommand({
                action: 'msg', type: 'runcommands',
                result: replydata, sessionid: data.sessionid, responseid: data.responseid
            });
        }
        delete commands[index];
    };

    if (process.platform === 'win32') {
        if (data.type === 2) {
            var ps = process.env.windir + '\\System32\\WindowsPowerShell\\v1.0\\powershell.exe';
            child = childProcess.execFile(ps, ['powershell', '-noprofile', '-nologo', '-command', '-'], options);
            child.stdin.write(data.cmds + '\r\nexit\r\n');
        } else {
            child = childProcess.execFile(process.env.windir + '\\system32\\cmd.exe', ['cmd'], options);
            child.stdin.write(data.cmds + '\r\nexit\r\n');
        }
    } else {
        child = childProcess.execFile('/bin/sh', ['sh'], options);
        child.stdin.write(data.cmds.split('\r').join('') + '\nexit\n');
    }
    commands[index] = child;
    child.stdout.on('data', onOutput);
    child.stderr.on('data', onOutput);
    child.on('exit', onExit);
}

function handleServerCommand(data) {
    if (typeof data !== 'object') return;
    switch (data.action) {
        case 'msg':
            if (data.type === 'tunnel') openTunnel(data);
            break;
        case 'runcommands':
            runCommands(data);
            break;
        case 'poweraction':
            if (mesh.ExecPowerState && data.actiontype) {
                mesh.ExecPowerState(parseInt(data.actiontype, 10), data.forced === 1 ? 1 : 0);
            }
            break;
        default: break;
    }
}

function handleServerConnection(state) {
    if (state !== 0) {
        meshCoreObj.value = 'NeoCore';
        meshCoreObjChanged();
        // The hardware addresses, to wake the device by when it is off
        try {
            mesh.SendCommand({ action: 'netinfo', netif2: require('os').networkInterfaces() });
        } catch (ex) { /* ignore */ }
    }
}

mesh.AddCommandHandler(handleServerCommand);
mesh.AddConnectHandler(handleServerConnection);
