/**
 * Desktops of their own for the demo devices (demo.neode.sk). The demo sets
 * window.__ndDemoDevices before the viewer loads: host name, system and user
 * per device ID. mock-session.ts looks the device up and, when it is there,
 * hands the drawing, the clicks and the terminal to a DesktopSkin: a Windows
 * laptop gets a taskbar, a start menu and PowerShell, a Mac a menu bar, a
 * dock and zsh, a Linux desktop a GNOME-like top bar and bash, a server a
 * plainer desktop with a management window, a phone a home screen. All of it
 * is canvas shapes: no images, no logos. Without the map (the dev mock on its
 * own) mock-session.ts draws its review desktop and none of this runs.
 *
 * Clicks work through zones: while a display is drawn, every clickable part
 * (a window, its buttons, a taskbar item, a menu entry) records its rectangle
 * and what a click does there. A click runs the zone drawn last under the
 * pointer, so what is on top wins, as on a real screen.
 */

export const FONT = '"IBM Plex Sans", system-ui, sans-serif';
export const MONO = '"IBM Plex Mono", ui-monospace, Consolas, monospace';

export function pad2(n: number): string {
	return String(n).padStart(2, '0');
}

/** A demo device as the demo describes it (window.__ndDemoDevices) */
export interface DemoDevice {
	hostname: string;
	platform: string;
	username: string;
}

export interface MockMonitor {
	name: string;
	/** Place on the desktop */
	x: number;
	y: number;
	width: number;
	height: number;
	primary?: boolean;
	/** Two tones of the wallpaper */
	wall: [string, string];
	/** Virtual displays: the index RustDesk gives them */
	vIndex?: number;
}

export interface MockWindow {
	id: string;
	title: string;
	kind: 'files' | 'terminal' | 'browser' | 'settings' | 'manager';
	monitor: number;
	x: number;
	y: number;
	w: number;
	h: number;
	/** Closed or minimized: its taskbar or dock item brings it back */
	hidden?: boolean;
	/** Where it was before it was maximized */
	restore?: { x: number; y: number; w: number; h: number };
	/** Its button on the taskbar, set while the taskbar is drawn */
	_task?: { x: number; y: number; w: number; h: number };
}

/** What the tray shows: what the viewer asked for */
export interface TrayInfo {
	codec: string;
	quality: string;
	fps: string;
}

/** A file or folder on the device, for the file sheet and the terminal */
export interface FileItem {
	name: string;
	isDir: boolean;
	size?: number;
	hidden?: boolean;
}

/** What a skin reads and changes on the desktop (MockDesktop) */
export interface DeskState {
	windows: MockWindow[];
	focusId: string;
	term: string[];
	input: string;
	overlay: 'cad' | 'lock' | null;
	windowsOn(m: number): MockWindow[];
	raise(w: MockWindow): void;
	note(text: string): void;
	monitor(idx?: number): MockMonitor;
}

/** A window drag that starts with a click on its title bar */
export interface DragStart {
	win: MockWindow;
	dx: number;
	dy: number;
}

/** Room for windows on a display: the bars and docks stay clear */
export interface WorkArea {
	left: number;
	top: number;
	bottom: number;
}

export type DesktopKind = 'windows' | 'winserver' | 'macos' | 'linux' | 'linuxserver' | 'phone';

/** The kind of desktop a device gets, from its system and host name */
export function desktopKind(d: DemoDevice): DesktopKind {
	const p = d.platform.toLowerCase();
	const h = d.hostname.toLowerCase();
	if (/android|\bios\b|iphone|ipad/.test(p)) return 'phone';
	if (p.includes('windows')) return p.includes('server') ? 'winserver' : 'windows';
	if (/mac|darwin|os x/.test(p)) return 'macos';
	if (/server|debian|raspberry|centos|rocky|rhel|alma|proxmox/.test(p)) return 'linuxserver';
	if (/server|srv|db-|-db|nas|replica|rpi/.test(h)) return 'linuxserver';
	if (/linux|ubuntu|fedora|mint|arch|suse/.test(p)) return 'linux';
	// A system name the demo does not know (or a translated column title): the host name decides
	if (/mac/.test(h)) return 'macos';
	return 'windows';
}

/** The demo devices the page names, or null outside the demo */
export function demoDevice(id: string): DemoDevice | null {
	const map = Reflect.get(window, '__ndDemoDevices') as Record<string, Partial<DemoDevice>> | undefined;
	const d = map?.[id];
	if (!d) return null;
	return {
		hostname: String(d.hostname ?? id),
		platform: String(d.platform ?? ''),
		username: String(d.username ?? '')
	};
}

function hash(s: string): number {
	let h = 2166136261;
	for (let i = 0; i < s.length; i++) h = Math.imul(h ^ s.charCodeAt(i), 16777619);
	return h >>> 0;
}

/** A rounded rectangle as the current path */
function rr(ctx: CanvasRenderingContext2D, x: number, y: number, w: number, h: number, r: number): void {
	const q = Math.max(0, Math.min(r, w / 2, h / 2));
	ctx.beginPath();
	ctx.moveTo(x + q, y);
	ctx.arcTo(x + w, y, x + w, y + h, q);
	ctx.arcTo(x + w, y + h, x, y + h, q);
	ctx.arcTo(x, y + h, x, y, q);
	ctx.arcTo(x, y, x + w, y, q);
	ctx.closePath();
}

function fillRR(
	ctx: CanvasRenderingContext2D,
	x: number,
	y: number,
	w: number,
	h: number,
	r: number,
	c: string
): void {
	ctx.fillStyle = c;
	rr(ctx, x, y, w, h, r);
	ctx.fill();
}

function line(ctx: CanvasRenderingContext2D, x1: number, y1: number, x2: number, y2: number): void {
	ctx.beginPath();
	ctx.moveTo(x1, y1);
	ctx.lineTo(x2, y2);
	ctx.stroke();
}

function text(ctx: CanvasRenderingContext2D, s: string, x: number, y: number, font: string, c: string): void {
	ctx.font = font;
	ctx.fillStyle = c;
	ctx.fillText(s, x, y);
}

/** A string cut to a width, with an ellipsis */
function fit(ctx: CanvasRenderingContext2D, s: string, w: number): string {
	if (ctx.measureText(s).width <= w) return s;
	let t = s;
	while (t.length > 1 && ctx.measureText(t + '…').width > w) t = t.slice(0, -1);
	return t + '…';
}

type Glyph = 'folder' | 'prompt' | 'globe' | 'gear' | 'chart' | 'grid';

/** An app: the window it opens, its name and its icon */
interface App {
	win: string;
	name: string;
	color: string;
	glyph: Glyph;
}

/** A clickable rectangle recorded while a display was drawn */
interface Zone {
	x: number;
	y: number;
	w: number;
	h: number;
	/** The open menu stays open (a click inside it that does nothing) */
	keep?: boolean;
	/** What a click does; a window's title bar returns the drag it starts */
	act: (x: number, y: number, open: OpenMenu | null) => unknown;
}

function isDrag(r: unknown): r is DragStart {
	return !!r && typeof r === 'object' && 'win' in r;
}

interface OpenMenu {
	idx: number;
	which: 'start' | 'drop';
}

interface MenuItem {
	label: string;
	act?: () => void;
}

/** How windows look on a desktop */
interface Look {
	titleH: number;
	radius: number;
	bar: string;
	barBlur: string;
	barText: string;
	buttons: 'right' | 'traffic' | 'gnome' | 'none';
	centerTitle: boolean;
	term: [bg: string, fg: string, prompt: string];
}

const LOOKS: Record<DesktopKind, Look> = {
	windows: {
		titleH: 34,
		radius: 8,
		bar: '#f3f3f3',
		barBlur: '#fbfbfb',
		barText: '#1b1b1b',
		buttons: 'right',
		centerTitle: false,
		term: ['#012456', '#eeedf0', '#eeedf0']
	},
	winserver: {
		titleH: 32,
		radius: 0,
		bar: '#ffffff',
		barBlur: '#f4f4f4',
		barText: '#1b1b1b',
		buttons: 'right',
		centerTitle: false,
		term: ['#012456', '#eeedf0', '#eeedf0']
	},
	macos: {
		titleH: 30,
		radius: 10,
		bar: '#e8e6e8',
		barBlur: '#f6f6f6',
		barText: '#3d3d3d',
		buttons: 'traffic',
		centerTitle: true,
		term: ['#1e1e1e', '#e6e6e6', '#9ad48a']
	},
	linux: {
		titleH: 40,
		radius: 12,
		bar: '#ebebeb',
		barBlur: '#f6f6f6',
		barText: '#2e2e2e',
		buttons: 'gnome',
		centerTitle: true,
		term: ['#2d0922', '#ececec', '#8ae234']
	},
	linuxserver: {
		titleH: 30,
		radius: 4,
		bar: '#3a4046',
		barBlur: '#4b5258',
		barText: '#e6e9eb',
		buttons: 'right',
		centerTitle: false,
		term: ['#111518', '#d0d6d9', '#7fd4a8']
	},
	phone: {
		titleH: 72,
		radius: 0,
		bar: '#1f6f8b',
		barBlur: '#1f6f8b',
		barText: '#ffffff',
		buttons: 'none',
		centerTitle: false,
		term: ['#000000', '#e0e0e0', '#7fd4a8']
	}
};

/** The home folder of each kind: its entries and those of its folders */
function homeFiles(kind: DesktopKind): [FileItem[], Record<string, FileItem[]>] {
	const KB = 1024;
	const MB = 1024 * 1024;
	const d = (name: string, hidden = false): FileItem => ({ name, isDir: true, hidden });
	const f = (name: string, size: number, hidden = false): FileItem => ({ name, isDir: false, size, hidden });
	switch (kind) {
		case 'windows':
			return [
				[
					d('Desktop'),
					d('Documents'),
					d('Downloads'),
					d('Pictures'),
					d('AppData', true),
					f('NTUSER.DAT', 3 * MB, true)
				],
				{
					Desktop: [f('Support notes.txt', 2 * KB)],
					Documents: [
						f('Quarterly report.xlsx', 420 * KB),
						f('Meeting notes.docx', 88 * KB),
						f('Travel expenses.pdf', 1.4 * MB)
					],
					Downloads: [f('printer-driver.exe', 34 * MB), f('Offer 2026-11.pdf', 610 * KB)],
					Pictures: [f('Team event.jpg', 3.2 * MB), f('Screenshot 2026-11-28.png', 840 * KB)]
				}
			];
		case 'winserver':
			return [
				[d('Desktop'), d('Documents'), d('Downloads'), d('Scripts')],
				{
					Desktop: [],
					Documents: [f('Backup plan.docx', 64 * KB)],
					Downloads: [f('update-kb5044281.msu', 210 * MB)],
					Scripts: [f('backup-shares.ps1', 6 * KB), f('rotate-logs.ps1', 3 * KB)]
				}
			];
		case 'macos':
			return [
				[d('Desktop'), d('Documents'), d('Downloads'), d('Pictures'), f('.zshrc', 1 * KB, true)],
				{
					Desktop: [f('Moodboard.png', 4.1 * MB)],
					Documents: [
						f('Brand guide.pdf', 12 * MB),
						f('Client brief.pages', 380 * KB),
						f('Invoices 2026.numbers', 220 * KB)
					],
					Downloads: [f('font-pack.zip', 18 * MB)],
					Pictures: [f('Shoot 0412.jpg', 6.8 * MB), f('Shoot 0413.jpg', 7.2 * MB)]
				}
			];
		case 'linux':
			return [
				[
					d('Desktop'),
					d('Documents'),
					d('Downloads'),
					d('Pictures'),
					f('.bashrc', 3 * KB, true),
					f('notes.txt', 2 * KB)
				],
				{
					Desktop: [],
					Documents: [f('inventory.csv', 40 * KB), f('handover.odt', 380 * KB)],
					Downloads: [f('firmware-2.4.1.bin', 16 * MB)],
					Pictures: [f('rack-photo.jpg', 2.4 * MB)]
				}
			];
		case 'linuxserver':
			return [
				[d('backups'), d('logs'), f('.bashrc', 3 * KB, true), f('deploy.sh', 4 * KB), f('README.md', 2 * KB)],
				{
					backups: [f('db-2026-11-28.sql.gz', 412 * MB), f('db-2026-11-29.sql.gz', 415 * MB)],
					logs: [f('app.log', 18 * MB), f('cron.log', 240 * KB)]
				}
			];
		case 'phone':
			return [
				[d('DCIM'), d('Documents'), d('Download'), d('Music'), d('Pictures')],
				{
					DCIM: [f('IMG_20261128_101422.jpg', 3.6 * MB), f('IMG_20261129_083015.jpg', 3.1 * MB)],
					Documents: [f('Delivery note.pdf', 220 * KB)],
					Download: [f('timesheet.xlsx', 48 * KB)],
					Music: [],
					Pictures: [f('Screenshot_20261129.png', 910 * KB)]
				}
			];
	}
}

/** One device's desktop: its displays, windows, chrome, menus and terminal */
export class DesktopSkin {
	kind: DesktopKind;
	look: Look;
	host: string;
	user: string;
	platform: string;
	shell: 'ps' | 'zsh' | 'bash' | 'sh';
	ip: string;
	gateway: string;
	ether: string;
	home: string;
	sep: string;
	tree: Record<string, FileItem[]> = {};
	/** The terminal's folder: '' for the home folder, else one of its folders */
	cwd = '';
	apps: App[];
	menu: OpenMenu | null = null;
	_zones = new Map<number, Zone[]>();
	_list: Zone[] = [];
	_seed: number;

	constructor(device: DemoDevice) {
		this.kind = desktopKind(device);
		this.look = LOOKS[this.kind];
		this.host = device.hostname.trim() || 'workstation';
		this.platform = device.platform.trim();
		const user = device.username.trim().split('\\').pop() ?? '';
		const fallback: Record<DesktopKind, string> = {
			windows: 'user',
			winserver: 'Administrator',
			macos: 'user',
			linux: 'user',
			linuxserver: 'admin',
			phone: 'user'
		};
		this.user = user || fallback[this.kind];
		const h = (this._seed = hash(this.host));
		const server = this.kind === 'winserver' || this.kind === 'linuxserver';
		const net = server ? '10.0.' + ((h >>> 5) % 8) : '192.168.' + ([1, 10, 178][h % 3] ?? 1);
		this.ip = net + '.' + (server ? 10 + ((h >>> 8) % 90) : 20 + ((h >>> 8) % 200));
		this.gateway = net + '.1';
		this.ether = [0x3c, h & 0xff, (h >>> 8) & 0xff, (h >>> 16) & 0xff, (h >>> 24) & 0xff, (h >>> 4) & 0xff]
			.map((b) => b.toString(16).padStart(2, '0'))
			.join(':');
		const win = this.kind === 'windows' || this.kind === 'winserver';
		this.shell = win ? 'ps' : this.kind === 'macos' ? 'zsh' : this.kind === 'phone' ? 'sh' : 'bash';
		this.sep = win ? '\\' : '/';
		this.home = win
			? 'C:\\Users\\' + this.user
			: this.kind === 'macos'
				? '/Users/' + this.user
				: this.kind === 'phone'
					? '/storage/emulated/0'
					: '/home/' + this.user;
		const [root, folders] = homeFiles(this.kind);
		this.tree[this.home] = root;
		for (const [name, list] of Object.entries(folders)) this.tree[this.home + this.sep + name] = list;
		this.apps = this._apps();
	}

	_apps(): App[] {
		const files: App = { win: 'files', name: 'Files', color: '#e8a93a', glyph: 'folder' };
		const term: App = { win: 'term', name: 'Terminal', color: '#2b2f33', glyph: 'prompt' };
		const web: App = { win: 'web', name: 'Web browser', color: '#2f7fd8', glyph: 'globe' };
		const settings: App = { win: 'settings', name: 'Settings', color: '#6b7680', glyph: 'gear' };
		switch (this.kind) {
			case 'windows':
				return [
					{ ...files, name: 'File Explorer' },
					{ ...term, name: 'PowerShell', color: '#1f4a8a' },
					{ ...web, name: 'Microsoft Edge', color: '#1a8a8a' },
					settings
				];
			case 'winserver':
				return [
					{ win: 'manager', name: 'Server Manager', color: '#3b6fb6', glyph: 'chart' },
					{ ...files, name: 'File Explorer' },
					{ ...term, name: 'PowerShell', color: '#1f4a8a' },
					settings
				];
			case 'macos':
				return [
					{ ...files, name: 'Finder', color: '#3d9bf0' },
					{ ...web, name: 'Safari', color: '#2a86e0' },
					term,
					{ ...settings, name: 'System Settings' }
				];
			case 'linux':
				return [files, { ...web, name: 'Firefox', color: '#e66a2c' }, term, settings];
			case 'linuxserver':
				return [term, { win: 'manager', name: 'System Monitor', color: '#3b8a5a', glyph: 'chart' }, files];
			case 'phone':
				return [files, { ...web, name: 'Browser' }, term, settings];
		}
	}

	app(id: string): App | undefined {
		return this.apps.find((a) => a.win === id);
	}

	/* ── Displays and windows to start with ── */

	monitors(): MockMonitor[] {
		const one = (name: string, width: number, height: number, wall: [string, string]): MockMonitor => ({
			name,
			x: 0,
			y: 0,
			width,
			height,
			primary: true,
			wall
		});
		switch (this.kind) {
			case 'windows':
				return [
					one('Display 1', 1920, 1080, ['#0f3d7a', '#071a3a']),
					{ name: 'Display 2', x: 1920, y: 0, width: 1920, height: 1080, wall: ['#0f3d7a', '#071a3a'] }
				];
			case 'winserver':
				return [one('Display 1', 1600, 900, ['#0b2f57', '#041a33'])];
			case 'macos':
				return [
					/book/i.test(this.host)
						? one('Built-in Retina Display', 1728, 1117, ['#2d1b5a', '#e0785a'])
						: one('Built-in Display', 2048, 1152, ['#2d1b5a', '#e0785a'])
				];
			case 'linux':
				return [one('Display 1', 1920, 1080, ['#3a0d32', '#e05a2a'])];
			case 'linuxserver':
				return [one('Display 1', 1600, 900, ['#1d2328', '#2b343b'])];
			case 'phone':
				return [one('Built-in screen', 720, 1560, ['#0f5257', '#3b2d6e'])];
		}
	}

	windows(): MockWindow[] {
		const u = this.user;
		const w = (
			id: string,
			title: string,
			kind: MockWindow['kind'],
			x: number,
			y: number,
			ww: number,
			hh: number,
			hidden = false,
			monitor = 0
		): MockWindow => ({ id, title, kind, monitor, x, y, w: ww, h: hh, hidden });
		switch (this.kind) {
			case 'windows':
				return [
					w('files', 'File Explorer', 'files', 110, 80, 860, 540),
					w('web', 'Intranet - Microsoft Edge', 'browser', 140, 90, 1180, 800, false, 1),
					w('term', 'PowerShell', 'terminal', 760, 330, 900, 540),
					w('settings', 'Settings', 'settings', 420, 140, 860, 600, true)
				];
			case 'winserver':
				return [
					w('manager', 'Server Manager', 'manager', 60, 40, 1180, 680),
					w('files', 'File Explorer', 'files', 200, 120, 820, 520, true),
					w('term', 'Administrator: Windows PowerShell', 'terminal', 560, 300, 900, 500),
					w('settings', 'Settings', 'settings', 360, 120, 820, 560, true)
				];
			case 'macos':
				return [
					w('files', u, 'files', 120, 90, 820, 500),
					w('web', 'Intranet', 'browser', 760, 70, 1080, 760),
					w('term', u + ' - zsh - 80x24', 'terminal', 300, 520, 860, 460),
					w('settings', 'System Settings', 'settings', 520, 160, 780, 560, true)
				];
			case 'linux':
				return [
					w('files', 'Home', 'files', 150, 90, 820, 520),
					w('web', 'Wiki - Firefox', 'browser', 760, 70, 1080, 760, true),
					w('term', u + '@' + this.host + ': ~', 'terminal', 820, 380, 900, 540),
					w('settings', 'Settings', 'settings', 480, 150, 820, 580, true)
				];
			case 'linuxserver':
				return [
					w('manager', 'System Monitor - ' + this.host, 'manager', 60, 60, 860, 560),
					w('term', u + '@' + this.host + ': ~', 'terminal', 560, 260, 980, 580),
					w('files', 'Files - ' + this.home, 'files', 200, 140, 760, 500, true)
				];
			case 'phone':
				return [
					w('files', 'Files', 'files', 0, 40, 720, 1464, true),
					w('web', 'Browser', 'browser', 0, 40, 720, 1464, true),
					w('term', 'Terminal', 'terminal', 0, 40, 720, 1464, true),
					w('settings', 'Settings', 'settings', 0, 40, 720, 1464, true)
				];
		}
	}

	/** The window that has the focus at the start */
	focus(): string {
		return this.kind === 'phone' ? '' : 'term';
	}

	/** The terminal's first lines */
	intro(): string[] {
		const hint = 'Type "help" for the commands this terminal knows.';
		const last =
			'Last login: ' + this.unixDate(new Date(Date.now() - 3 * 3600_000)).replace(/ \S+ (\d{4})$/, '');
		switch (this.shell) {
			case 'ps':
				return ['Windows PowerShell', '', hint, ''];
			case 'zsh':
				return [last + ' on ttys000', hint, ''];
			case 'sh':
				return [hint, ''];
			case 'bash':
				if (this.kind === 'linuxserver')
					return [
						'Welcome to ' + (this.platform || 'Linux') + ' (' + this.kernel() + ')',
						'',
						'  System load:  0.08              Processes:     182',
						'  Memory usage: 23%               IPv4 address:  ' + this.ip,
						'',
						last + ' from ' + this.gateway.replace(/\.1$/, '.12'),
						hint,
						''
					];
				return [hint, ''];
		}
	}

	/* ── Terminal ── */

	prompt(): string {
		const sub = this.cwd;
		switch (this.shell) {
			case 'ps':
				return 'PS ' + this.home + (sub ? '\\' + sub : '') + '> ';
			case 'zsh':
				return this.user + '@' + this.host + ' ' + (sub || '~') + ' % ';
			case 'bash':
				return this.user + '@' + this.host + ':~' + (sub ? '/' + sub : '') + '$ ';
			case 'sh':
				return this.host + ':/sdcard' + (sub ? '/' + sub : '') + ' $ ';
		}
	}

	entries(sub = this.cwd): FileItem[] {
		return this.tree[sub ? this.home + this.sep + sub : this.home] ?? [];
	}

	kernel(): string {
		if (/debian/i.test(this.platform)) return '6.1.0-28-amd64';
		if (/raspberry/i.test(this.platform)) return '6.6.51+rpt-rpi-v8';
		if (/22\.04/.test(this.platform)) return '5.15.0-126-generic';
		return '6.8.0-49-generic';
	}

	unixDate(now: Date): string {
		const day = now.toLocaleDateString('en-US', { weekday: 'short' });
		const mon = now.toLocaleDateString('en-US', { month: 'short' });
		const tz =
			new Intl.DateTimeFormat('en-US', { timeZoneName: 'short' })
				.formatToParts(now)
				.find((p) => p.type === 'timeZoneName')?.value ?? 'UTC';
		const time = pad2(now.getHours()) + ':' + pad2(now.getMinutes()) + ':' + pad2(now.getSeconds());
		return (
			day +
			' ' +
			mon +
			' ' +
			String(now.getDate()).padStart(2, ' ') +
			' ' +
			time +
			' ' +
			tz +
			' ' +
			now.getFullYear()
		);
	}

	/** Runs a line typed in the terminal: its output, or null for "clear the screen" */
	run(cmd: string): string[] | null {
		const c = cmd.trim();
		if (!c) return [];
		const [first = '', ...rest] = c.split(/\s+/);
		const arg = rest.join(' ');
		return this.shell === 'ps' ? this.runPs(first.toLowerCase(), arg) : this.runSh(first, arg);
	}

	/** cd: the home folder or one of its folders */
	cd(arg: string): string[] {
		const a = arg.replace(/^["']|["']$/g, '').replace(/[\\/]+$/, '');
		if (!a || a === '~' || a === '..' || a === this.home || a === '$HOME') {
			this.cwd = '';
			return [];
		}
		const name = a.replace(/^~[\\/]/, '').replace(/^\.[\\/]/, '');
		const found = this.entries('').find((e) => e.isDir && e.name.toLowerCase() === name.toLowerCase());
		if (found && !this.cwd) {
			this.cwd = found.name;
			return [];
		}
		if (this.shell === 'ps') return ["Set-Location: Cannot find path '" + a + "' because it does not exist."];
		if (this.shell === 'zsh') return ['cd: no such file or directory: ' + a];
		return [this.shell + ': cd: ' + a + ': No such file or directory'];
	}

	processes(): [string, number, number][] {
		const k = this.kind;
		if (k === 'windows')
			return [
				['explorer.exe', 6420, 148212],
				['msedge.exe', 7184, 312480],
				['powershell.exe', 9012, 86104],
				['OneDrive.exe', 5540, 64220],
				['SearchHost.exe', 4880, 92016],
				['svchost.exe', 1288, 24512]
			];
		if (k === 'winserver')
			return [
				['ServerManager.exe', 3920, 182044],
				['powershell.exe', 5112, 84220],
				['dns.exe', 2416, 64804],
				['lsass.exe', 712, 58332],
				['svchost.exe', 1044, 28140],
				['WmiPrvSE.exe', 3388, 21460]
			];
		if (k === 'macos')
			return [
				['/System/Library/CoreServices/Finder.app', 612, 182044],
				['/Applications/Safari.app', 1840, 412300],
				['/System/Applications/Utilities/Terminal.app', 2210, 98120],
				['-zsh', 2214, 4812],
				['/usr/libexec/trustd', 388, 12020]
			];
		if (k === 'linuxserver')
			return [
				['/sbin/init', 1, 12880],
				['/usr/sbin/sshd -D', 812, 9120],
				['nginx: master process', 1022, 11240],
				['postgres: checkpointer', 1310, 148020],
				['/usr/sbin/cron -f', 702, 2820],
				['-bash', 2214, 5240]
			];
		if (k === 'phone')
			return [
				['init', 1, 10920],
				['system_server', 1288, 412044],
				['com.android.systemui', 1702, 212300],
				['sh', 9210, 2412]
			];
		return [
			['/sbin/init splash', 1, 13020],
			['/usr/bin/gnome-shell', 1820, 412300],
			['/usr/lib/firefox/firefox', 2402, 512044],
			['/usr/libexec/gnome-terminal-server', 2190, 64220],
			['bash', 2214, 5240]
		];
	}

	runPs(c: string, arg: string): string[] | null {
		const now = new Date();
		const ver = /server/i.test(this.platform)
			? '10.0.20348.2849'
			: / 7\b/.test(this.platform)
				? '6.1.7601'
				: / 10\b/.test(this.platform)
					? '10.0.19045.5131'
					: '10.0.26100.2314';
		switch (c) {
			case 'help':
			case 'get-help':
				return [
					'Commands: help, dir (ls), cd, whoami, hostname, date, ver, systeminfo, ipconfig,',
					'          tasklist (ps), echo, cls (clear)'
				];
			case 'dir':
			case 'ls':
			case 'gci':
			case 'get-childitem': {
				const dir = this.home + (this.cwd ? '\\' + this.cwd : '');
				const list = this.entries().filter((e) => !e.hidden);
				const stamp = now.toLocaleDateString('en-US') + '   9:14 AM';
				return [
					'',
					'    Directory: ' + dir,
					'',
					'Mode                 LastWriteTime         Length Name',
					'----                 -------------         ------ ----',
					...list.map(
						(e) =>
							(e.isDir ? 'd-r---' : '-a----') +
							stamp.padStart(26) +
							(e.isDir ? '' : String(Math.round(e.size ?? 0))).padStart(15) +
							' ' +
							e.name
					),
					''
				];
			}
			case 'cd':
			case 'set-location':
			case 'chdir':
				return this.cd(arg);
			case 'pwd':
			case 'get-location':
				return ['', 'Path', '----', this.home + (this.cwd ? '\\' + this.cwd : ''), ''];
			case 'whoami':
				return [this.host.toLowerCase() + '\\' + this.user.toLowerCase()];
			case 'hostname':
				return [this.host];
			case 'date':
			case 'get-date':
				return [
					'',
					now.toLocaleDateString('en-US', {
						weekday: 'long',
						year: 'numeric',
						month: 'long',
						day: 'numeric'
					}) +
						' ' +
						now.toLocaleTimeString('en-US'),
					''
				];
			case 'ver':
				return ['', 'Microsoft Windows [Version ' + ver + ']'];
			case 'systeminfo':
				return [
					'',
					'Host Name:                 ' + this.host.toUpperCase(),
					'OS Name:                   Microsoft ' + (this.platform || 'Windows'),
					'OS Version:                ' + ver + ' N/A Build ' + (ver.split('.')[2] ?? ''),
					'System Type:               x64-based PC',
					'Processor(s):              ' + this.cpu(),
					'Total Physical Memory:     ' + this.ram(),
					'Network Card(s):           Ethernet, IP address ' + this.ip
				];
			case 'ipconfig':
				return [
					'',
					'Windows IP Configuration',
					'',
					'',
					'Ethernet adapter Ethernet:',
					'',
					'   Connection-specific DNS Suffix  . : corp.example',
					'   IPv4 Address. . . . . . . . . . . : ' + this.ip,
					'   Subnet Mask . . . . . . . . . . . : 255.255.255.0',
					'   Default Gateway . . . . . . . . . : ' + this.gateway
				];
			case 'tasklist':
			case 'ps':
			case 'get-process':
				return [
					'',
					'Image Name                     PID Session Name        Session#    Mem Usage',
					'========================= ======== ================ =========== ============',
					...this.processes().map(
						([name, pid, kb]) =>
							name.padEnd(25) +
							String(pid).padStart(9) +
							' Console'.padEnd(17) +
							'1'.padStart(12) +
							(kb.toLocaleString('en-US') + ' K').padStart(13)
					)
				];
			case 'echo':
			case 'write-output':
			case 'write-host':
				return [arg.replace(/^["']|["']$/g, '')];
			case 'cls':
			case 'clear':
			case 'clear-host':
				return null;
			default:
				return [
					c + " : The term '" + c + "' is not recognized as the name of a cmdlet, function, script file,",
					'or operable program. Check the spelling of the name, or if a path was included, verify that',
					'the path is correct and try again.'
				];
		}
	}

	runSh(c: string, arg: string): string[] | null {
		const now = new Date();
		const mac = this.kind === 'macos';
		const phone = this.kind === 'phone';
		switch (c) {
			case 'help':
				return [
					'Commands: help, ls, cd, pwd, whoami, hostname, date, uname -a, ' +
						(mac ? 'ifconfig, sw_vers,' : 'ip a, ifconfig,'),
					'          ps, uptime, df -h, ' + (mac || phone ? '' : 'cat /etc/os-release, ') + 'echo, clear'
				];
			case 'ls': {
				const all = /-\w*a/.test(arg);
				const list = this.entries().filter((e) => all || !e.hidden);
				if (!/-\w*l/.test(arg)) return [list.map((e) => e.name).join('  ')];
				const stamp =
					now.toLocaleDateString('en-US', { month: 'short' }) +
					' ' +
					String(now.getDate()).padStart(2) +
					' 09:14';
				return [
					'total ' + list.length * 8,
					...list.map(
						(e) =>
							(e.isDir ? 'drwxr-xr-x' : '-rw-r--r--') +
							'  1 ' +
							this.user +
							' ' +
							(mac ? 'staff' : this.user) +
							' ' +
							String(e.isDir ? 4096 : Math.round(e.size ?? 0)).padStart(10) +
							' ' +
							stamp +
							' ' +
							e.name
					)
				];
			}
			case 'cd':
				return this.cd(arg);
			case 'pwd':
				return [this.home + (this.cwd ? '/' + this.cwd : '')];
			case 'whoami':
				return [phone ? 'u0_a' + (100 + (this._seed % 200)) : this.user];
			case 'hostname':
				return [mac ? this.host + '.local' : this.host];
			case 'date':
				return [this.unixDate(now)];
			case 'uname':
				if (mac) {
					if (!arg) return ['Darwin'];
					return [
						'Darwin ' +
							this.host +
							'.local 24.1.0 Darwin Kernel Version 24.1.0: Thu Oct 10 21:05:14 PDT 2024; root:xnu-11215.41.3~2/RELEASE_ARM64_T8112 arm64'
					];
				}
				if (!arg || arg === '-s') return ['Linux'];
				if (arg === '-r') return [this.kernel()];
				return [
					'Linux ' +
						(phone ? 'localhost' : this.host) +
						' ' +
						this.kernel() +
						' #1 SMP PREEMPT_DYNAMIC ' +
						(phone
							? 'aarch64 Toybox'
							: /raspberry/i.test(this.platform)
								? 'aarch64 GNU/Linux'
								: 'x86_64 GNU/Linux')
				];
			case 'sw_vers':
				if (!mac) break;
				return [
					'ProductName:\t\tmacOS',
					'ProductVersion:\t\t' + (this.platform.match(/[\d.]+/)?.[0] ?? '15.1'),
					'BuildVersion:\t\t24B83'
				].map((l) => l.replace(/\t+/g, '  '));
			case 'ip':
				if (mac) break;
				return [
					'1: lo: <LOOPBACK,UP,LOWER_UP> mtu 65536 qdisc noqueue state UNKNOWN group default qlen 1000',
					'    inet 127.0.0.1/8 scope host lo',
					'2: ' +
						this.nic() +
						': <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 1500 qdisc fq_codel state UP qlen 1000',
					'    link/ether ' + this.ether + ' brd ff:ff:ff:ff:ff:ff',
					'    inet ' +
						this.ip +
						'/24 brd ' +
						this.gateway.replace(/\.1$/, '.255') +
						' scope global ' +
						this.nic()
				];
			case 'ifconfig':
				return [
					this.nic() +
						': flags=' +
						(mac
							? '8863<UP,BROADCAST,SMART,RUNNING,SIMPLEX,MULTICAST>'
							: '4163<UP,BROADCAST,RUNNING,MULTICAST>') +
						' mtu 1500',
					'    ' +
						(mac ? 'ether ' : 'inet ') +
						(mac
							? this.ether
							: this.ip + '  netmask 255.255.255.0  broadcast ' + this.gateway.replace(/\.1$/, '.255')),
					mac
						? '    inet ' + this.ip + ' netmask 0xffffff00 broadcast ' + this.gateway.replace(/\.1$/, '.255')
						: '    ether ' + this.ether + '  txqueuelen 1000  (Ethernet)',
					...(mac ? ['    status: active'] : [])
				];
			case 'ps':
			case 'top':
				return [
					'USER         PID %CPU %MEM COMMAND',
					...this.processes().map(
						([cmd, pid, kb], i) =>
							(pid < 1000 ? 'root' : phone ? 'system' : this.user).padEnd(10) +
							String(pid).padStart(6) +
							((i * 7) % 5 === 0 ? ' 1.2' : ' 0.3').padStart(5) +
							(kb / 80000).toFixed(1).padStart(5) +
							' ' +
							cmd
					)
				];
			case 'uptime': {
				const days = 2 + (this._seed % 40);
				const t = pad2(now.getHours()) + ':' + pad2(now.getMinutes()) + ':' + pad2(now.getSeconds());
				return [' ' + t + ' up ' + days + ' days,  3:41,  1 user,  load average: 0.21, 0.30, 0.28'];
			}
			case 'df':
				return [
					'Filesystem      Size  Used Avail Use% Mounted on',
					mac
						? '/dev/disk3s1s1  460G   11G  281G   4% /'
						: phone
							? '/dev/fuse       110G   38G   72G  35% /storage/emulated'
							: '/dev/' +
								(this.kind === 'linuxserver' ? 'sda1      ' : 'nvme0n1p2 ') +
								' 468G  112G  332G  26% /'
				];
			case 'free':
				if (mac) break;
				return [
					'               total        used        free      shared  buff/cache   available',
					'Mem:            ' +
						(this.kind === 'linuxserver' ? '62Gi        14Gi        31Gi' : '15Gi       4.2Gi       7.1Gi') +
						'       312Mi        4.1Gi        11Gi'
				];
			case 'cat':
				if (arg === '/etc/os-release' && !mac && !phone)
					return [
						'PRETTY_NAME="' +
							(this.platform || 'Linux') +
							(/ubuntu/i.test(this.platform) ? ' LTS' : '') +
							'"',
						'NAME="' + (this.platform.split(' ')[0] || 'Linux') + '"',
						'VERSION_ID="' + (this.platform.match(/[\d.]+/)?.[0] ?? '') + '"',
						'HOME_URL="https://www.example.org/"'
					];
				return arg ? ['cat: ' + arg + ': No such file or directory'] : [];
			case 'echo':
				return [
					arg
						.replace(/^["']|["']$/g, '')
						.replace(/\$USER/g, this.user)
						.replace(/\$HOME/g, this.home)
				];
			case 'clear':
				return null;
		}
		if (this.shell === 'zsh') return ['zsh: command not found: ' + c];
		if (this.shell === 'sh') return ['/system/bin/sh: ' + c + ': inaccessible or not found'];
		return [c + ': command not found'];
	}

	nic(): string {
		return this.kind === 'macos'
			? 'en0'
			: this.kind === 'phone'
				? 'wlan0'
				: this.kind === 'linuxserver'
					? 'eth0'
					: 'enp3s0';
	}

	cpu(): string {
		if (this.kind === 'macos') return 'Apple M2';
		if (this.kind === 'winserver' || this.kind === 'linuxserver') return 'AMD EPYC 7313P, 16 cores';
		if (this.kind === 'phone') return 'Octa-core 2.4 GHz';
		return 'Intel Core i5-1245U, 10 cores';
	}

	ram(): string {
		return this.kind === 'winserver' || this.kind === 'linuxserver' ? '65,536 MB' : '16,384 MB';
	}

	/* ── Room for windows, and what clicks do ── */

	area(h: number): WorkArea {
		switch (this.kind) {
			case 'windows':
			case 'winserver':
				return { left: 0, top: 0, bottom: h - 48 };
			case 'macos':
				return { left: 0, top: 26, bottom: h - 86 };
			case 'linux':
				return { left: 64, top: 32, bottom: h };
			case 'linuxserver':
				return { left: 0, top: 30, bottom: h };
			case 'phone':
				return { left: 0, top: 40, bottom: h - 56 };
		}
	}

	/** A click on display idx at a point of that display; a title bar click starts a drag */
	click(x: number, y: number, idx: number): DragStart | null {
		const open = this.menu;
		this.menu = null;
		const list = this._zones.get(idx) ?? [];
		for (let i = list.length - 1; i >= 0; i--) {
			const z = list[i] as Zone;
			if (x < z.x || x > z.x + z.w || y < z.y || y > z.y + z.h) continue;
			if (z.keep) this.menu = open;
			const r = z.act(x, y, open);
			return isDrag(r) ? r : null;
		}
		return null;
	}

	/** A key the desktop takes before the terminal: Esc closes an open menu */
	key(key: string): boolean {
		if (key === 'Escape' && this.menu) {
			this.menu = null;
			return true;
		}
		return false;
	}

	zone(x: number, y: number, w: number, h: number, act: Zone['act'], keep = false): void {
		this._list.push({ x, y, w, h, act, keep });
	}

	toggle(idx: number, which: OpenMenu['which']): Zone['act'] {
		return (_x, _y, open) => {
			this.menu = open && open.idx === idx && open.which === which ? null : { idx, which };
		};
	}

	/** Brings a window up on display idx: shown, raised, moved over if it was on another display */
	open(d: DeskState, id: string, idx: number): void {
		const win = d.windows.find((w) => w.id === id);
		if (!win) return;
		if (win.monitor !== idx) {
			const m = d.monitor(idx);
			const a = this.area(m.height);
			win.monitor = idx;
			win.w = Math.min(win.w, m.width - a.left);
			win.h = Math.min(win.h, a.bottom - a.top);
			win.x = Math.max(a.left, Math.min(win.x, m.width - win.w));
			win.y = Math.max(a.top, Math.min(win.y, a.bottom - win.h));
		}
		win.hidden = false;
		d.raise(win);
	}

	/** A taskbar or dock item: open it, or minimize it when it already has the focus */
	task(d: DeskState, id: string, idx: number): void {
		const win = d.windows.find((w) => w.id === id);
		if (win && !win.hidden && d.focusId === id && win.monitor === idx && this.kind !== 'macos')
			this.hide(d, win);
		else this.open(d, id, idx);
	}

	hide(d: DeskState, win: MockWindow): void {
		win.hidden = true;
		if (d.focusId !== win.id) return;
		const next = d.windowsOn(win.monitor).filter((w) => w.id !== win.id);
		d.focusId = next[next.length - 1]?.id ?? '';
	}

	maximize(d: DeskState, win: MockWindow): void {
		if (win.restore) {
			Object.assign(win, win.restore);
			delete win.restore;
			return;
		}
		const m = d.monitor(win.monitor);
		const a = this.area(m.height);
		win.restore = { x: win.x, y: win.y, w: win.w, h: win.h };
		win.x = a.left;
		win.y = a.top;
		win.w = m.width - a.left;
		win.h = a.bottom - a.top;
	}

	/* ── Drawing ── */

	draw(d: DeskState, ctx: CanvasRenderingContext2D, w: number, h: number, idx: number, tray: TrayInfo): void {
		const now = new Date();
		this._list = [];
		this._zones.set(idx, this._list);
		this.wallpaper(ctx, w, h, d.monitor(idx));
		if (this.kind === 'phone') this.phoneHome(ctx, d, w, h, idx);
		for (const win of d.windowsOn(idx)) this.drawWindow(ctx, d, win, now);
		switch (this.kind) {
			case 'windows':
			case 'winserver':
				this.taskbar(ctx, d, w, h, idx, now, tray);
				break;
			case 'macos':
				this.macBars(ctx, d, w, h, idx, now, tray);
				break;
			case 'linux':
				this.gnomeBars(ctx, d, w, h, idx, now, tray);
				break;
			case 'linuxserver':
				this.panel(ctx, d, w, idx, now, tray);
				break;
			case 'phone':
				this.phoneBars(ctx, d, w, h, idx, now);
		}
		if (this.menu?.idx === idx) this.drawMenu(ctx, d, w, h, idx);
	}

	wallpaper(ctx: CanvasRenderingContext2D, w: number, h: number, m: MockMonitor): void {
		const g = ctx.createLinearGradient(0, 0, w, h);
		g.addColorStop(0, m.wall[0]);
		g.addColorStop(1, m.wall[1]);
		ctx.fillStyle = g;
		ctx.fillRect(0, 0, w, h);
		ctx.save();
		switch (this.kind) {
			case 'windows':
				// Soft petals around the middle
				ctx.fillStyle = '#7fb8ff';
				for (let i = 0; i < 6; i++) {
					ctx.globalAlpha = 0.07 + (i % 2) * 0.03;
					ctx.beginPath();
					ctx.ellipse(w * 0.5, h * 0.52, h * 0.36, h * 0.11, (i * Math.PI) / 6, 0, Math.PI * 2);
					ctx.fill();
				}
				break;
			case 'winserver':
				ctx.globalAlpha = 0.08;
				ctx.fillStyle = '#ffffff';
				ctx.beginPath();
				ctx.moveTo(w * 0.35, 0);
				ctx.lineTo(w * 0.62, 0);
				ctx.lineTo(w * 0.42, h);
				ctx.lineTo(w * 0.2, h);
				ctx.fill();
				break;
			case 'macos':
			case 'linux':
				// Wide waves across the lower half
				for (let i = 0; i < 4; i++) {
					ctx.globalAlpha = 0.1;
					ctx.fillStyle = i % 2 ? '#ffd2a8' : '#c9a6ff';
					ctx.beginPath();
					ctx.moveTo(0, h * (0.45 + i * 0.12));
					ctx.bezierCurveTo(
						w * 0.3,
						h * (0.3 + i * 0.1),
						w * 0.6,
						h * (0.75 + i * 0.05),
						w,
						h * (0.4 + i * 0.12)
					);
					ctx.lineTo(w, h);
					ctx.lineTo(0, h);
					ctx.fill();
				}
				break;
			case 'linuxserver':
				ctx.strokeStyle = 'rgba(255,255,255,0.035)';
				ctx.lineWidth = 1;
				for (let x = 0; x < w; x += 48) line(ctx, x, 0, x, h);
				for (let y = 0; y < h; y += 48) line(ctx, 0, y, w, y);
				ctx.globalAlpha = 0.25;
				text(ctx, this.host, 40, h - 40, '600 44px ' + MONO, '#9fb3bf');
				break;
			case 'phone':
				ctx.globalAlpha = 0.12;
				ctx.fillStyle = '#ffffff';
				ctx.beginPath();
				ctx.arc(w * 0.8, h * 0.25, w * 0.5, 0, Math.PI * 2);
				ctx.fill();
		}
		ctx.restore();
	}

	icon(ctx: CanvasRenderingContext2D, a: App | null, x: number, y: number, s: number, round = 0.24): void {
		const color = a?.color ?? '#5a6570';
		const glyph: Glyph = a?.glyph ?? 'grid';
		fillRR(ctx, x, y, s, s, s * round, color);
		const cx = x + s / 2;
		const cy = y + s / 2;
		ctx.save();
		ctx.fillStyle = '#ffffff';
		ctx.strokeStyle = '#ffffff';
		ctx.lineWidth = Math.max(1.5, s / 18);
		switch (glyph) {
			case 'folder':
				fillRR(ctx, x + s * 0.2, y + s * 0.3, s * 0.26, s * 0.12, s * 0.03, '#fff3d6');
				fillRR(ctx, x + s * 0.2, y + s * 0.36, s * 0.6, s * 0.36, s * 0.05, '#fff3d6');
				break;
			case 'prompt':
				ctx.font = '700 ' + Math.round(s * 0.36) + 'px ' + MONO;
				ctx.textAlign = 'center';
				ctx.fillText('>_', cx, cy + s * 0.13);
				break;
			case 'globe':
				ctx.beginPath();
				ctx.arc(cx, cy, s * 0.28, 0, Math.PI * 2);
				ctx.stroke();
				ctx.beginPath();
				ctx.ellipse(cx, cy, s * 0.12, s * 0.28, 0, 0, Math.PI * 2);
				ctx.stroke();
				line(ctx, cx - s * 0.28, cy, cx + s * 0.28, cy);
				break;
			case 'gear':
				for (let i = 0; i < 8; i++) {
					const t = (i * Math.PI) / 4;
					ctx.beginPath();
					ctx.arc(cx + Math.cos(t) * s * 0.25, cy + Math.sin(t) * s * 0.25, s * 0.07, 0, Math.PI * 2);
					ctx.fill();
				}
				ctx.beginPath();
				ctx.arc(cx, cy, s * 0.22, 0, Math.PI * 2);
				ctx.fill();
				ctx.fillStyle = color;
				ctx.beginPath();
				ctx.arc(cx, cy, s * 0.09, 0, Math.PI * 2);
				ctx.fill();
				break;
			case 'chart':
				[0.35, 0.6, 0.45].forEach((v, i) => {
					ctx.fillRect(x + s * (0.24 + i * 0.19), y + s * (0.76 - v * 0.75), s * 0.13, s * v * 0.75);
				});
				break;
			case 'grid':
				for (let i = 0; i < 9; i++) {
					ctx.beginPath();
					ctx.arc(
						x + s * (0.3 + (i % 3) * 0.2),
						y + s * (0.3 + Math.floor(i / 3) * 0.2),
						s * 0.055,
						0,
						Math.PI * 2
					);
					ctx.fill();
				}
		}
		ctx.restore();
	}

	drawWindow(ctx: CanvasRenderingContext2D, d: DeskState, win: MockWindow, now: Date): void {
		const L = this.look;
		const focused = d.focusId === win.id;
		const th = L.titleH;
		const r = win.restore ? 0 : L.radius;
		this.zone(win.x, win.y, win.w, win.h, (px, py) => {
			d.raise(win);
			if (this.kind !== 'phone' && py <= win.y + th) return { win, dx: px - win.x, dy: py - win.y };
		});
		ctx.save();
		ctx.shadowColor = 'rgba(0,0,0,0.4)';
		ctx.shadowBlur = focused ? 30 : 16;
		ctx.shadowOffsetY = 8;
		fillRR(ctx, win.x, win.y, win.w, win.h, r, '#ffffff');
		ctx.restore();
		ctx.save();
		rr(ctx, win.x, win.y, win.w, win.h, r);
		ctx.clip();
		const a = this.app(win.id) ?? null;
		ctx.fillStyle = this.kind === 'phone' ? (a?.color ?? L.bar) : focused ? L.bar : L.barBlur;
		ctx.fillRect(win.x, win.y, win.w, th);
		// Title: the app's icon first, as the icon sets its own font and colours
		const iconed = !L.centerTitle && this.kind !== 'phone' && !!a;
		if (a && iconed) this.icon(ctx, a, win.x + 10, win.y + (th - 18) / 2, 18, 0.2);
		ctx.font = (this.kind === 'phone' ? '500 26px ' : L.centerTitle ? '600 14px ' : '400 13px ') + FONT;
		ctx.fillStyle = focused || this.kind === 'phone' ? L.barText : '#8a8a8a';
		const label = fit(ctx, win.title, win.w - 200);
		if (L.centerTitle) {
			ctx.textAlign = 'center';
			ctx.fillText(label, win.x + win.w / 2, win.y + th / 2 + 5);
			ctx.textAlign = 'left';
		} else if (this.kind === 'phone') {
			ctx.fillText(label, win.x + 32, win.y + th / 2 + 9);
		} else {
			ctx.fillText(label, win.x + (iconed ? 38 : 14), win.y + th / 2 + 5);
		}
		const bx = win.x;
		const by = win.y + th;
		const bw = win.w;
		const bh = win.h - th;
		ctx.save();
		ctx.beginPath();
		ctx.rect(bx, by, bw, bh);
		ctx.clip();
		if (win.kind === 'terminal') this.drawTerminal(ctx, d, bx, by, bw, bh, now, focused);
		else if (win.kind === 'files') this.drawFiles(ctx, bx, by, bw, bh);
		else if (win.kind === 'browser') this.drawBrowser(ctx, bx, by, bw, bh, now);
		else if (win.kind === 'settings') this.drawSettings(ctx, bx, by, bw, bh);
		else this.drawManager(ctx, bx, by, bw, bh, now);
		ctx.restore();
		this.titleButtons(ctx, d, win, focused);
		ctx.restore();
	}

	titleButtons(ctx: CanvasRenderingContext2D, d: DeskState, win: MockWindow, focused: boolean): void {
		const L = this.look;
		const th = L.titleH;
		const cy = win.y + th / 2;
		const close = () => this.hide(d, win);
		const min = () => this.hide(d, win);
		const max = () => this.maximize(d, win);
		ctx.strokeStyle = L.barText;
		ctx.lineWidth = 1;
		if (L.buttons === 'right') {
			const bw = 46;
			[close, max, min].forEach((act, i) => {
				const x = win.x + win.w - bw * (i + 1);
				const gx = x + bw / 2;
				ctx.strokeStyle = focused ? L.barText : '#9a9a9a';
				if (i === 0) {
					line(ctx, gx - 5, cy - 5, gx + 5, cy + 5);
					line(ctx, gx + 5, cy - 5, gx - 5, cy + 5);
				} else if (i === 1) ctx.strokeRect(gx - 5, cy - 5, 10, 10);
				else line(ctx, gx - 5, cy, gx + 5, cy);
				this.zone(x, win.y, bw, th, () => act());
			});
		} else if (L.buttons === 'traffic') {
			const colors = focused ? ['#ff5f57', '#febc2e', '#28c840'] : ['#d3d1d3', '#d3d1d3', '#d3d1d3'];
			[close, min, max].forEach((act, i) => {
				const x = win.x + 18 + i * 20;
				ctx.fillStyle = colors[i] ?? '#d3d1d3';
				ctx.beginPath();
				ctx.arc(x, cy, 6, 0, Math.PI * 2);
				ctx.fill();
				this.zone(x - 9, cy - 9, 18, 18, () => act());
			});
		} else if (L.buttons === 'gnome') {
			[close, max, min].forEach((act, i) => {
				const gx = win.x + win.w - 22 - i * 34;
				ctx.fillStyle = focused ? '#d9d9d9' : '#e6e6e6';
				ctx.beginPath();
				ctx.arc(gx, cy, 12, 0, Math.PI * 2);
				ctx.fill();
				ctx.strokeStyle = '#2e2e2e';
				ctx.lineWidth = 1.6;
				if (i === 0) {
					line(ctx, gx - 4, cy - 4, gx + 4, cy + 4);
					line(ctx, gx + 4, cy - 4, gx - 4, cy + 4);
				} else if (i === 1) ctx.strokeRect(gx - 4, cy - 4, 8, 8);
				else line(ctx, gx - 4, cy + 3, gx + 4, cy + 3);
				this.zone(gx - 14, cy - 14, 28, 28, () => act());
			});
		}
	}

	drawTerminal(
		ctx: CanvasRenderingContext2D,
		d: DeskState,
		x: number,
		y: number,
		w: number,
		h: number,
		now: Date,
		focused: boolean
	): void {
		const [bg, fg, pc] = this.look.term;
		const big = this.kind === 'phone';
		ctx.fillStyle = bg;
		ctx.fillRect(x, y, w, h);
		ctx.font = (big ? '22px ' : '14px ') + MONO;
		const lineH = big ? 32 : 21;
		const cw = ctx.measureText('M').width || 8;
		const cols = Math.max(10, Math.floor((w - 28) / cw));
		const maxLines = Math.floor((h - 24) / lineH) - 1;
		const lines = d.term.slice(-maxLines);
		ctx.fillStyle = fg;
		lines.forEach((l, i) => ctx.fillText(l.slice(0, cols), x + 14, y + 26 + i * lineH));
		const py = y + 26 + lines.length * lineH;
		const prompt = this.prompt();
		ctx.fillStyle = pc;
		ctx.fillText(prompt, x + 14, py);
		const pw = ctx.measureText(prompt).width;
		const input = d.input.slice(-Math.max(1, cols - prompt.length - 1));
		ctx.fillStyle = fg;
		ctx.fillText(input, x + 14 + pw, py);
		if (focused && Math.floor(now.getTime() / 530) % 2 === 0) {
			const iw = ctx.measureText(input).width;
			ctx.fillRect(x + 14 + pw + iw + 1, py - (big ? 22 : 14), big ? 13 : 8, big ? 28 : 18);
		}
	}

	drawFiles(ctx: CanvasRenderingContext2D, x: number, y: number, w: number, h: number): void {
		const k = this.kind;
		const big = k === 'phone';
		const win = k === 'windows' || k === 'winserver';
		let top = y;
		if (win) {
			// Address bar
			ctx.fillStyle = '#f9f9f9';
			ctx.fillRect(x, y, w, 44);
			ctx.strokeStyle = '#6b6b6b';
			ctx.lineWidth = 1.5;
			line(ctx, x + 22, y + 22, x + 30, y + 15);
			line(ctx, x + 22, y + 22, x + 30, y + 29);
			line(ctx, x + 56, y + 15, x + 64, y + 22);
			line(ctx, x + 56, y + 29, x + 64, y + 22);
			fillRR(ctx, x + 90, y + 8, w - 110, 28, 4, '#ffffff');
			ctx.strokeStyle = '#d6d6d6';
			ctx.lineWidth = 1;
			rr(ctx, x + 90, y + 8, w - 110, 28, 4);
			ctx.stroke();
			text(
				ctx,
				'This PC  >  ' + this.home.replace(/\\/g, '  >  ').replace(/^C:/, 'Local Disk (C:)'),
				x + 102,
				y + 27,
				'13px ' + FONT,
				'#1b1b1b'
			);
			top = y + 44;
		}
		const side = big ? 0 : k === 'macos' ? 180 : 200;
		if (side) {
			ctx.fillStyle = k === 'macos' ? '#ecebef' : win ? '#f3f3f3' : '#f0f0f0';
			ctx.fillRect(x, top, side, h);
			const items =
				k === 'macos'
					? ['Favorites', 'Recents', 'Applications', 'Desktop', 'Documents', 'Downloads', this.user]
					: win
						? ['Home', 'Desktop', 'Documents', 'Downloads', 'Pictures', 'This PC', 'Network']
						: ['Home', 'Recent', 'Starred', 'Documents', 'Downloads', 'Pictures', 'Trash'];
			const active = k === 'macos' ? 6 : 0;
			items.forEach((s, i) => {
				const iy = top + 14 + i * 34;
				if (k === 'macos' && i === 0) {
					text(ctx, s, x + 14, iy + 18, '600 11px ' + FONT, '#8a8a8e');
					return;
				}
				if (i === active)
					fillRR(ctx, x + 8, iy, side - 16, 28, 6, k === 'macos' ? '#d8d6dc' : win ? '#e0e8f3' : '#dcdcdc');
				ctx.fillStyle = win ? '#e8a93a' : k === 'macos' ? '#3d9bf0' : '#6b6b6b';
				ctx.fillRect(x + 20, iy + 8, 14, 12);
				text(ctx, s, x + 44, iy + 19, '14px ' + FONT, '#1b1b1b');
			});
		}
		const lx = x + side;
		const lw = w - side;
		ctx.fillStyle = '#ffffff';
		ctx.fillRect(lx, top, lw, h);
		const rowH = big ? 72 : 34;
		const fs = big ? '22px ' : '14px ';
		if (!big) {
			text(ctx, 'Name', lx + 20, top + 26, '600 12px ' + FONT, '#6b6b6b');
			if (lw > 520)
				text(ctx, win ? 'Date modified' : 'Modified', lx + lw - 330, top + 26, '600 12px ' + FONT, '#6b6b6b');
			text(ctx, 'Size', lx + lw - 110, top + 26, '600 12px ' + FONT, '#6b6b6b');
		} else text(ctx, '/sdcard', lx + 28, top + 44, '500 20px ' + FONT, '#5a5a5a');
		const rows = this.entries('').filter((e) => !e.hidden);
		const day = new Date(Date.now() - 86400000).toLocaleDateString();
		rows.forEach((e, i) => {
			const ry = top + (big ? 72 : 40) + i * rowH;
			ctx.fillStyle = i % 2 && !big ? '#ffffff' : big ? '#ffffff' : '#f7f8f9';
			ctx.fillRect(lx, ry, lw, rowH);
			const s = big ? 40 : 16;
			ctx.fillStyle = e.isDir ? (win ? '#e8a93a' : k === 'macos' ? '#5aa9f2' : '#4a86c8') : '#9aa4ab';
			ctx.fillRect(lx + (big ? 28 : 20), ry + (rowH - s * 0.85) / 2, s, s * 0.85);
			text(ctx, e.name, lx + (big ? 96 : 46), ry + rowH / 2 + (big ? 8 : 5), fs + FONT, '#1b1b1b');
			const size = e.isDir
				? big
					? this.count(this.tree[this.home + this.sep + e.name]?.length ?? 0)
					: '-'
				: this.size(e.size ?? 0);
			if (lw > 520 && !big) text(ctx, day + ' 09:14', lx + lw - 330, ry + 22, '13px ' + FONT, '#6b6b6b');
			ctx.textAlign = big ? 'right' : 'left';
			text(
				ctx,
				size,
				big ? lx + lw - 28 : lx + lw - 110,
				ry + rowH / 2 + (big ? 8 : 5),
				(big ? '18px ' : '13px ') + FONT,
				'#6b6b6b'
			);
			ctx.textAlign = 'left';
		});
	}

	count(n: number): string {
		return n + (n === 1 ? ' item' : ' items');
	}

	size(n: number): string {
		if (n >= 1024 * 1024 * 1024) return (n / 1024 ** 3).toFixed(1) + ' GB';
		if (n >= 1024 * 1024) return (n / 1024 ** 2).toFixed(1) + ' MB';
		return Math.max(1, Math.round(n / 1024)) + ' KB';
	}

	drawBrowser(ctx: CanvasRenderingContext2D, x: number, y: number, w: number, h: number, now: Date): void {
		const big = this.kind === 'phone';
		const site = this.kind === 'linux' ? 'wiki.example/start' : 'intranet.example/home';
		ctx.fillStyle = '#eef0f3';
		ctx.fillRect(x, y, w, big ? 76 : 48);
		fillRR(
			ctx,
			x + (big ? 20 : 90),
			y + (big ? 14 : 9),
			w - (big ? 40 : 120),
			big ? 48 : 30,
			big ? 24 : 15,
			'#ffffff'
		);
		if (!big) {
			ctx.strokeStyle = '#6b6b6b';
			ctx.lineWidth = 1.5;
			line(ctx, x + 20, y + 24, x + 28, y + 17);
			line(ctx, x + 20, y + 24, x + 28, y + 31);
			ctx.beginPath();
			ctx.arc(x + 58, y + 24, 7, 0.4, Math.PI * 1.9);
			ctx.stroke();
		}
		text(
			ctx,
			(big ? '' : 'https://') + site,
			x + (big ? 44 : 108),
			y + (big ? 45 : 29),
			(big ? '20px ' : '13px ') + FONT,
			'#3a3a3a'
		);
		const top = y + (big ? 76 : 48);
		ctx.fillStyle = '#ffffff';
		ctx.fillRect(x, top, w, h);
		ctx.fillStyle = '#1d4f7a';
		ctx.fillRect(x, top, w, big ? 120 : 84);
		const s = big ? 1.5 : 1;
		text(
			ctx,
			this.kind === 'linux' ? 'Team wiki' : 'Intranet',
			x + 32 * s,
			top + 52 * s,
			'600 ' + Math.round(26 * s) + 'px ' + FONT,
			'#ffffff'
		);
		const greet =
			(now.getHours() < 12 ? 'Good morning, ' : now.getHours() < 18 ? 'Good afternoon, ' : 'Good evening, ') +
			greetName(this.user);
		text(
			ctx,
			greet,
			x + 32 * s,
			top + (big ? 180 : 126),
			'600 ' + Math.round(20 * s) + 'px ' + FONT,
			'#1b1b1b'
		);
		const news = [
			'Canteen menu for this week',
			'IT: printer queue moves to the new server',
			'Holiday schedule 2026/27',
			'New expense form'
		];
		const col = big ? w - 64 : w * 0.58;
		news.forEach((n, i) => {
			const ny = top + (big ? 220 : 160) + i * (big ? 120 : 76);
			fillRR(ctx, x + 32, ny, col, big ? 104 : 64, 8, '#f3f5f7');
			text(ctx, n, x + 52, ny + (big ? 44 : 28), '600 ' + Math.round(15 * s) + 'px ' + FONT, '#1b1b1b');
			ctx.fillStyle = '#c6ccd2';
			ctx.fillRect(x + 52, ny + (big ? 66 : 42), col * (0.4 + ((i * 23) % 40) / 100), 8);
		});
		if (!big) {
			const bx = x + 64 + col;
			fillRR(ctx, bx, top + 160, w - col - 96, 296, 8, '#f3f5f7');
			text(ctx, 'Today', bx + 20, top + 190, '600 15px ' + FONT, '#1b1b1b');
			const clock = pad2(now.getHours()) + ':' + pad2(now.getMinutes()) + ':' + pad2(now.getSeconds());
			text(ctx, clock, bx + 20, top + 240, '300 38px ' + FONT, '#1d4f7a');
			['09:30 Stand-up', '11:00 Supplier call', '14:00 Review'].forEach((t, i) =>
				text(ctx, t, bx + 20, top + 290 + i * 34, '14px ' + FONT, '#4a4a4a')
			);
		}
	}

	drawSettings(ctx: CanvasRenderingContext2D, x: number, y: number, w: number, h: number): void {
		const big = this.kind === 'phone';
		const side = big ? 0 : 220;
		ctx.fillStyle = this.kind === 'macos' ? '#ecebef' : '#f3f3f3';
		ctx.fillRect(x, y, w, h);
		if (side) {
			const cats = ['System', 'Network', 'Display', 'Sound', 'Privacy', 'Updates'];
			cats.forEach((c, i) => {
				if (i === 0) fillRR(ctx, x + 10, y + 16 + i * 38, side - 20, 32, 6, '#dfe3e8');
				text(ctx, c, x + 26, y + 37 + i * 38, '14px ' + FONT, '#1b1b1b');
			});
		}
		const cx = x + side + (big ? 28 : 24);
		const cw = w - side - (big ? 56 : 48);
		const s = big ? 1.4 : 1;
		text(
			ctx,
			big ? 'About phone' : 'About',
			cx,
			y + 46 * s,
			'600 ' + Math.round(24 * s) + 'px ' + FONT,
			'#1b1b1b'
		);
		const rows: [string, string][] = [
			['Device name', this.host],
			[big ? 'Android version' : 'Operating system', this.platform || 'Unknown'],
			['Processor', this.cpu()],
			['Memory', this.kind === 'winserver' || this.kind === 'linuxserver' ? '64 GB' : big ? '8 GB' : '16 GB'],
			['Signed in as', this.user],
			['IP address', this.ip]
		];
		fillRR(ctx, cx, y + 70 * s, cw, rows.length * 52 * s + 12, 8, '#ffffff');
		rows.forEach(([k, v], i) => {
			const ry = y + 70 * s + 6 + i * 52 * s;
			text(ctx, k, cx + 20, ry + 32 * s, Math.round(14 * s) + 'px ' + FONT, '#6b6b6b');
			ctx.font = '500 ' + Math.round(14 * s) + 'px ' + FONT;
			ctx.textAlign = 'right';
			ctx.fillStyle = '#1b1b1b';
			ctx.fillText(fit(ctx, v, cw * 0.55), cx + cw - 20, ry + 32 * s);
			ctx.textAlign = 'left';
			if (i) {
				ctx.fillStyle = '#ececec';
				ctx.fillRect(cx + 20, ry, cw - 40, 1);
			}
		});
	}

	drawManager(ctx: CanvasRenderingContext2D, x: number, y: number, w: number, h: number, now: Date): void {
		const t = now.getTime() / 1000;
		if (this.kind === 'winserver') {
			ctx.fillStyle = '#f0f0f0';
			ctx.fillRect(x, y, w, h);
			ctx.fillStyle = '#ffffff';
			ctx.fillRect(x, y, w, 52);
			text(ctx, 'Server Manager  >  Dashboard', x + 24, y + 33, '300 22px ' + FONT, '#1b1b1b');
			ctx.fillStyle = '#e4e4e4';
			ctx.fillRect(x, y + 52, 210, h);
			['Dashboard', 'Local Server', 'All Servers', 'File and Storage Services', 'DNS'].forEach((s, i) => {
				if (i === 0) {
					ctx.fillStyle = '#c9d9ee';
					ctx.fillRect(x, y + 60 + i * 34, 210, 32);
				}
				text(ctx, s, x + 18, y + 81 + i * 34, '13px ' + FONT, '#1b1b1b');
			});
			const mx = x + 234;
			text(ctx, 'WELCOME TO SERVER MANAGER', mx, y + 90, '600 13px ' + FONT, '#3b6fb6');
			text(ctx, 'Configure this local server: ' + this.host, mx, y + 118, '15px ' + FONT, '#1b1b1b');
			text(ctx, 'ROLES AND SERVER GROUPS', mx, y + 170, '600 13px ' + FONT, '#3b6fb6');
			const tiles = ['File and Storage Services', 'DNS', 'Local Server', 'All Servers'];
			const tw = Math.min(220, (w - 260) / 4 - 12);
			tiles.forEach((name, i) => {
				const tx = mx + i * (tw + 12);
				const ty = y + 186;
				ctx.fillStyle = '#ffffff';
				ctx.fillRect(tx, ty, tw, 240);
				ctx.fillStyle = '#3c8a3c';
				ctx.fillRect(tx, ty, tw, 40);
				text(ctx, fit(ctx, name, tw - 20), tx + 12, ty + 26, '600 13px ' + FONT, '#ffffff');
				['Manageability', 'Events', 'Services', 'Performance', 'BPA results'].forEach((r, j) => {
					ctx.fillStyle = j === 2 && i === 1 && Math.floor(t / 4) % 2 ? '#c85a1e' : '#3c8a3c';
					ctx.fillRect(tx + 12, ty + 58 + j * 36, 4, 22);
					text(ctx, r, tx + 26, ty + 74 + j * 36, '13px ' + FONT, '#1b1b1b');
				});
			});
			return;
		}
		// System Monitor of a Linux server: resource bars and services
		ctx.fillStyle = '#20262b';
		ctx.fillRect(x, y, w, h);
		const bars: [string, number, string][] = [
			['CPU', 0.18 + 0.12 * Math.abs(Math.sin(t / 2)), '#5aa9f2'],
			['Memory', 0.42 + 0.02 * Math.sin(t / 5), '#a97be8'],
			['Disk /', 0.26, '#e8a93a'],
			['Network', 0.08 + 0.2 * Math.abs(Math.sin(t / 1.3)), '#7fd4a8']
		];
		bars.forEach(([name, v, c], i) => {
			const by = y + 30 + i * 52;
			text(ctx, name, x + 24, by + 16, '600 14px ' + FONT, '#d0d6d9');
			text(ctx, Math.round(v * 100) + '%', x + w - 70, by + 16, '14px ' + MONO, '#d0d6d9');
			fillRR(ctx, x + 130, by + 4, w - 220, 14, 7, '#2f373d');
			fillRR(ctx, x + 130, by + 4, (w - 220) * v, 14, 7, c);
		});
		const sy = y + 250;
		text(ctx, 'Services', x + 24, sy, '600 14px ' + FONT, '#d0d6d9');
		const services = /db/i.test(this.host)
			? ['postgresql', 'pgbouncer', 'sshd', 'node-exporter', 'cron']
			: /file|nas/i.test(this.host)
				? ['smbd', 'nfs-server', 'sshd', 'zfs-zed', 'cron']
				: ['nginx', 'docker', 'sshd', 'node-exporter', 'cron'];
		services.forEach((s, i) => {
			const ry = sy + 18 + i * 40;
			ctx.fillStyle = i % 2 ? '#20262b' : '#262d33';
			ctx.fillRect(x + 16, ry, w - 32, 40);
			ctx.fillStyle = '#4cc38a';
			ctx.beginPath();
			ctx.arc(x + 36, ry + 20, 5, 0, Math.PI * 2);
			ctx.fill();
			text(ctx, s + '.service', x + 54, ry + 25, '14px ' + MONO, '#d0d6d9');
			text(ctx, 'active (running)', x + w - 200, ry + 25, '13px ' + FONT, '#4cc38a');
		});
	}

	/* ── Taskbars, bars, docks and menus ── */

	clock(now: Date, seconds = false): string {
		return (
			pad2(now.getHours()) + ':' + pad2(now.getMinutes()) + (seconds ? ':' + pad2(now.getSeconds()) : '')
		);
	}

	trayText(tray: TrayInfo): string {
		return (tray.codec || 'Auto') + ', ' + tray.quality + ', ' + tray.fps;
	}

	/** Apps on the taskbar or dock: the pinned ones and any open window */
	docked(d: DeskState): App[] {
		return this.apps.filter((a) => a.glyph !== 'gear' || d.windows.some((w) => w.id === a.win && !w.hidden));
	}

	taskbar(
		ctx: CanvasRenderingContext2D,
		d: DeskState,
		w: number,
		h: number,
		idx: number,
		now: Date,
		tray: TrayInfo
	): void {
		const TB = 48;
		const y = h - TB;
		const centered = this.kind === 'windows';
		ctx.fillStyle = centered ? 'rgba(32,32,36,0.92)' : 'rgba(16,24,36,0.96)';
		ctx.fillRect(0, y, w, TB);
		ctx.fillStyle = 'rgba(255,255,255,0.08)';
		ctx.fillRect(0, y, w, 1);
		const apps = this.docked(d);
		const slot = 44;
		const search = centered ? 0 : 260;
		let x = centered ? (w - (apps.length + 1) * slot) / 2 : 0;
		// Start button: a diamond in a light tile, no logo
		const sx = x + (slot - 30) / 2;
		const sy = y + 9;
		if (this.menu?.idx === idx && this.menu.which === 'start')
			fillRR(ctx, x + 2, y + 4, slot - 4, TB - 8, 4, 'rgba(255,255,255,0.12)');
		ctx.save();
		ctx.translate(sx + 15, sy + 15);
		ctx.rotate(Math.PI / 4);
		fillRR(ctx, -10, -10, 20, 20, 3, '#5ab0ff');
		fillRR(ctx, -4, -4, 8, 8, 1, '#ffffff');
		ctx.restore();
		this.zone(x, y, slot, TB, this.toggle(idx, 'start'));
		x += slot;
		if (search) {
			fillRR(ctx, x + 6, y + 8, search - 16, TB - 16, 4, 'rgba(255,255,255,0.1)');
			text(ctx, 'Type here to search', x + 36, y + 29, '13px ' + FONT, '#b8c0c8');
			ctx.strokeStyle = '#b8c0c8';
			ctx.lineWidth = 1.5;
			ctx.beginPath();
			ctx.arc(x + 22, y + 22, 5, 0, Math.PI * 2);
			ctx.stroke();
			line(ctx, x + 26, y + 26, x + 29, y + 29);
			this.zone(x, y, search, TB, this.toggle(idx, 'start'));
			x += search;
		}
		for (const a of apps) {
			const win = d.windows.find((ww) => ww.id === a.win);
			const open = !!win && !win.hidden;
			const focused = open && d.focusId === a.win;
			if (focused) fillRR(ctx, x + 2, y + 4, slot - 4, TB - 8, 4, 'rgba(255,255,255,0.1)');
			this.icon(ctx, a, x + 10, y + 11, 24, 0.22);
			if (open)
				fillRR(
					ctx,
					x + slot / 2 - (focused ? 8 : 3),
					y + TB - 5,
					focused ? 16 : 6,
					3,
					1.5,
					focused ? '#5ab0ff' : '#9aa4ab'
				);
			this.zone(x, y, slot, TB, () => this.task(d, a.win, idx));
			x += slot;
		}
		ctx.textAlign = 'right';
		text(ctx, this.clock(now), w - 14, y + 21, '12px ' + FONT, '#ffffff');
		text(ctx, now.toLocaleDateString(), w - 14, y + 38, '12px ' + FONT, '#ffffff');
		text(ctx, this.trayText(tray), w - 110, y + 29, '12px ' + FONT, '#9aa4ab');
		ctx.textAlign = 'left';
	}

	macBars(
		ctx: CanvasRenderingContext2D,
		d: DeskState,
		w: number,
		h: number,
		idx: number,
		now: Date,
		tray: TrayInfo
	): void {
		// Menu bar
		ctx.fillStyle = 'rgba(246,244,248,0.8)';
		ctx.fillRect(0, 0, w, 26);
		ctx.fillStyle = '#1d1d1f';
		ctx.beginPath();
		ctx.arc(22, 13, 6, 0, Math.PI * 2);
		ctx.fill();
		this.zone(8, 0, 30, 26, this.toggle(idx, 'drop'));
		const focus = d.windows.find((ww) => ww.id === d.focusId && !ww.hidden);
		const name = (focus && this.app(focus.id)?.name) || 'Finder';
		text(ctx, name, 46, 18, '700 13px ' + FONT, '#1d1d1f');
		let mx = 58 + ctx.measureText(name).width;
		ctx.font = '13px ' + FONT;
		for (const m of ['File', 'Edit', 'View', 'Go', 'Window', 'Help']) {
			ctx.fillText(m, mx, 18);
			mx += ctx.measureText(m).width + 20;
		}
		ctx.textAlign = 'right';
		const date = now.toLocaleDateString('en-US', { weekday: 'short', day: 'numeric', month: 'short' });
		text(ctx, date + '  ' + this.clock(now), w - 16, 18, '13px ' + FONT, '#1d1d1f');
		text(ctx, this.trayText(tray), w - 200, 18, '12px ' + FONT, '#6b6b70');
		ctx.textAlign = 'left';
		// Dock: the launcher, then the apps; a dot under the open ones
		const apps: (App | null)[] = [null, ...this.apps];
		const s = 54;
		const gap = 10;
		const dw = apps.length * (s + gap) + gap;
		const dx = (w - dw) / 2;
		const dy = h - s - 24;
		ctx.save();
		fillRR(ctx, dx, dy - 8, dw, s + 18, 20, 'rgba(255,255,255,0.3)');
		ctx.strokeStyle = 'rgba(255,255,255,0.4)';
		ctx.lineWidth = 1;
		rr(ctx, dx, dy - 8, dw, s + 18, 20);
		ctx.stroke();
		ctx.restore();
		apps.forEach((a, i) => {
			const ix = dx + gap + i * (s + gap);
			this.icon(ctx, a, ix, dy - 2, s, 0.24);
			if (!a) {
				this.zone(ix, dy - 2, s, s, this.toggle(idx, 'start'));
				return;
			}
			const win = d.windows.find((ww) => ww.id === a.win);
			if (win && !win.hidden) {
				ctx.fillStyle = '#1d1d1f';
				ctx.beginPath();
				ctx.arc(ix + s / 2, dy + s + 5, 2.5, 0, Math.PI * 2);
				ctx.fill();
			}
			this.zone(ix, dy - 2, s, s, () => this.task(d, a.win, idx));
		});
	}

	gnomeBars(
		ctx: CanvasRenderingContext2D,
		d: DeskState,
		w: number,
		h: number,
		idx: number,
		now: Date,
		tray: TrayInfo
	): void {
		// Dock on the left, then the top bar over it
		ctx.fillStyle = 'rgba(18,18,20,0.86)';
		ctx.fillRect(0, 32, 64, h - 32);
		this.apps.forEach((a, i) => {
			const iy = 44 + i * 58;
			this.icon(ctx, a, 10, iy, 44, 0.22);
			const win = d.windows.find((ww) => ww.id === a.win);
			if (win && !win.hidden) {
				ctx.fillStyle = d.focusId === a.win ? '#ffffff' : '#9a9a9a';
				ctx.beginPath();
				ctx.arc(4, iy + 22, 3, 0, Math.PI * 2);
				ctx.fill();
			}
			this.zone(0, iy - 4, 64, 52, () => this.task(d, a.win, idx));
		});
		this.icon(ctx, null, 10, h - 60, 44, 0.22);
		this.zone(0, h - 64, 64, 64, this.toggle(idx, 'start'));
		ctx.fillStyle = '#0c0c0c';
		ctx.fillRect(0, 0, w, 32);
		const open = this.menu?.idx === idx && this.menu.which === 'start';
		fillRR(ctx, 8, 5, 86, 22, 11, open ? 'rgba(255,255,255,0.22)' : 'rgba(255,255,255,0.08)');
		text(ctx, 'Activities', 18, 21, '600 13px ' + FONT, '#ffffff');
		this.zone(8, 0, 90, 32, this.toggle(idx, 'start'));
		ctx.textAlign = 'center';
		const date = now.toLocaleDateString('en-US', { month: 'short', day: 'numeric' });
		text(ctx, date + '  ' + this.clock(now), w / 2, 21, '600 13px ' + FONT, '#ffffff');
		ctx.textAlign = 'right';
		text(ctx, this.trayText(tray), w - 110, 21, '12px ' + FONT, '#a0a0a0');
		ctx.textAlign = 'left';
		// Network, sound and power as plain shapes
		ctx.fillStyle = '#ffffff';
		[4, 8, 12].forEach((bh, i) => ctx.fillRect(w - 86 + i * 5, 22 - bh, 3, bh));
		ctx.beginPath();
		ctx.moveTo(w - 60, 13);
		ctx.lineTo(w - 54, 13);
		ctx.lineTo(w - 48, 8);
		ctx.lineTo(w - 48, 24);
		ctx.lineTo(w - 54, 19);
		ctx.lineTo(w - 60, 19);
		ctx.fill();
		ctx.strokeStyle = '#ffffff';
		ctx.lineWidth = 1.6;
		ctx.beginPath();
		ctx.arc(w - 26, 16, 6, -Math.PI / 2 + 0.6, Math.PI * 1.5 - 0.6);
		ctx.stroke();
		line(ctx, w - 26, 8, w - 26, 15);
		this.zone(w - 96, 0, 96, 32, this.toggle(idx, 'drop'));
	}

	panel(
		ctx: CanvasRenderingContext2D,
		d: DeskState,
		w: number,
		idx: number,
		now: Date,
		tray: TrayInfo
	): void {
		ctx.fillStyle = '#262a2e';
		ctx.fillRect(0, 0, w, 30);
		this.icon(ctx, null, 8, 5, 20, 0.2);
		text(ctx, 'Applications', 34, 20, '600 13px ' + FONT, '#e6e9eb');
		this.zone(0, 0, 124, 30, this.toggle(idx, 'drop'));
		let x = 140;
		for (const a of this.apps) {
			const win = d.windows.find((ww) => ww.id === a.win);
			if (!win || win.hidden) continue;
			const focused = d.focusId === a.win;
			fillRR(ctx, x, 3, 190, 24, 3, focused ? '#4b5258' : '#33393e');
			this.icon(ctx, a, x + 6, 7, 16, 0.2);
			ctx.font = '12px ' + FONT;
			text(ctx, fit(ctx, win.title, 150), x + 28, 19, '12px ' + FONT, '#e6e9eb');
			this.zone(x, 0, 190, 30, () => this.task(d, a.win, idx));
			x += 196;
		}
		ctx.textAlign = 'right';
		text(ctx, this.clock(now, true), w - 12, 20, '600 13px ' + MONO, '#e6e9eb');
		text(ctx, this.trayText(tray), w - 100, 20, '12px ' + FONT, '#9aa4ab');
		ctx.textAlign = 'left';
	}

	phoneHome(ctx: CanvasRenderingContext2D, d: DeskState, w: number, h: number, idx: number): void {
		const s = 112;
		const cols = 4;
		const gx = (w - cols * s) / (cols + 1);
		ctx.textAlign = 'center';
		const now = new Date();
		text(ctx, this.clock(now), w / 2, 260, '200 120px ' + FONT, '#ffffff');
		text(
			ctx,
			now.toLocaleDateString('en-US', { weekday: 'long', month: 'long', day: 'numeric' }),
			w / 2,
			310,
			'24px ' + FONT,
			'#e6e6e6'
		);
		ctx.textAlign = 'left';
		this.apps.forEach((a, i) => {
			const ix = gx + (i % cols) * (s + gx);
			const iy = h - 420 + Math.floor(i / cols) * (s + 70);
			this.icon(ctx, a, ix, iy, s, 0.5);
			ctx.textAlign = 'center';
			text(ctx, a.name, ix + s / 2, iy + s + 34, '22px ' + FONT, '#ffffff');
			ctx.textAlign = 'left';
			this.zone(ix, iy, s, s + 40, () => this.open(d, a.win, idx));
		});
	}

	phoneBars(ctx: CanvasRenderingContext2D, d: DeskState, w: number, h: number, idx: number, now: Date): void {
		const app = d.windowsOn(idx).length > 0;
		ctx.fillStyle = app ? '#000000' : 'rgba(0,0,0,0.15)';
		ctx.fillRect(0, 0, w, 40);
		ctx.fillRect(0, h - 56, w, 56);
		text(ctx, this.clock(now), 24, 29, '600 20px ' + FONT, '#ffffff');
		ctx.fillStyle = '#ffffff';
		[6, 10, 14, 18].forEach((bh, i) => ctx.fillRect(w - 110 + i * 7, 30 - bh, 5, bh));
		ctx.strokeStyle = '#ffffff';
		ctx.lineWidth = 2;
		ctx.strokeRect(w - 64, 13, 34, 17);
		ctx.fillRect(w - 61, 16, 22, 11);
		ctx.fillRect(w - 29, 18, 3, 7);
		// Back, home, recent apps
		const cy = h - 28;
		ctx.beginPath();
		ctx.moveTo(w * 0.25 - 10, cy);
		ctx.lineTo(w * 0.25 + 8, cy - 11);
		ctx.lineTo(w * 0.25 + 8, cy + 11);
		ctx.closePath();
		ctx.stroke();
		ctx.beginPath();
		ctx.arc(w * 0.5, cy, 12, 0, Math.PI * 2);
		ctx.stroke();
		ctx.strokeRect(w * 0.75 - 11, cy - 11, 22, 22);
		const top = () => d.windowsOn(idx).pop();
		this.zone(w * 0.25 - 60, h - 56, 120, 56, () => {
			const t = top();
			if (t) this.hide(d, t);
		});
		this.zone(w * 0.5 - 60, h - 56, 120, 56, () => {
			for (const ww of d.windowsOn(idx)) this.hide(d, ww);
		});
		this.zone(w * 0.75 - 60, h - 56, 120, 56, this.toggle(idx, 'drop'));
	}

	drawMenu(ctx: CanvasRenderingContext2D, d: DeskState, w: number, h: number, idx: number): void {
		const which = this.menu?.which;
		const lock = () => {
			d.overlay = 'lock';
		};
		const apps = this.apps.map((a) => ({ label: a.name, act: () => this.open(d, a.win, idx) }));
		const k = this.kind;
		if (which === 'start' && (k === 'windows' || k === 'winserver')) this.startMenu(ctx, d, w, h, idx, lock);
		else if (which === 'start') this.appGrid(ctx, d, w, h, idx);
		else if (k === 'macos')
			this.dropMenu(ctx, 8, 28, 250, [
				{ label: 'About This Mac', act: () => this.open(d, 'settings', idx) },
				{ label: '-' },
				{ label: 'System Settings…', act: () => this.open(d, 'settings', idx) },
				{ label: '-' },
				{ label: 'Lock Screen', act: lock }
			]);
		else if (k === 'linux')
			this.dropMenu(ctx, w - 290, 36, 280, [
				{ label: this.user + '  ' + this.ip },
				{ label: '-' },
				{ label: 'Settings', act: () => this.open(d, 'settings', idx) },
				{ label: 'Lock', act: lock }
			]);
		else if (k === 'linuxserver')
			this.dropMenu(ctx, 4, 32, 250, [...apps, { label: '-' }, { label: 'Lock screen', act: lock }]);
		else if (k === 'phone') {
			const open = d.windows.filter((ww) => ww.monitor === idx && !ww.hidden);
			ctx.fillStyle = 'rgba(0,0,0,0.75)';
			ctx.fillRect(0, 40, w, h - 96);
			this.zone(0, 40, w, h - 96, () => {});
			if (!open.length) {
				ctx.textAlign = 'center';
				text(ctx, 'No recent items', w / 2, h / 2, '24px ' + FONT, '#e6e6e6');
				ctx.textAlign = 'left';
			}
			open.forEach((ww, i) => {
				const cy = 120 + i * 180;
				fillRR(ctx, 60, cy, w - 120, 150, 24, '#2b2f33');
				this.icon(ctx, this.app(ww.id) ?? null, 90, cy + 39, 72, 0.5);
				text(ctx, ww.title, 190, cy + 86, '500 26px ' + FONT, '#ffffff');
				this.zone(60, cy, w - 120, 150, () => this.open(d, ww.id, idx));
			});
		}
	}

	dropMenu(ctx: CanvasRenderingContext2D, x: number, y: number, mw: number, items: MenuItem[]): void {
		const rowH = 32;
		const mh = items.reduce((n, it) => n + (it.label === '-' ? 11 : rowH), 12);
		ctx.save();
		ctx.shadowColor = 'rgba(0,0,0,0.35)';
		ctx.shadowBlur = 20;
		fillRR(ctx, x, y, mw, mh, 8, this.kind === 'macos' ? 'rgba(246,244,248,0.97)' : '#2e3338');
		ctx.restore();
		this.zone(x, y, mw, mh, () => {}, true);
		const fg = this.kind === 'macos' ? '#1d1d1f' : '#e8ecec';
		let iy = y + 6;
		for (const it of items) {
			if (it.label === '-') {
				ctx.fillStyle = this.kind === 'macos' ? '#d6d4d8' : '#454b51';
				ctx.fillRect(x + 12, iy + 5, mw - 24, 1);
				iy += 11;
				continue;
			}
			text(ctx, it.label, x + 18, iy + 21, '14px ' + FONT, it.act ? fg : '#8a9096');
			const act = it.act;
			if (act) this.zone(x, iy, mw, rowH, () => act());
			iy += rowH;
		}
	}

	startMenu(
		ctx: CanvasRenderingContext2D,
		d: DeskState,
		w: number,
		h: number,
		idx: number,
		lock: () => void
	): void {
		const mw = 600;
		const mh = 520;
		const x = this.kind === 'windows' ? (w - mw) / 2 : 0;
		const y = h - 48 - mh - (this.kind === 'windows' ? 12 : 0);
		ctx.save();
		ctx.shadowColor = 'rgba(0,0,0,0.45)';
		ctx.shadowBlur = 30;
		fillRR(ctx, x, y, mw, mh, this.kind === 'windows' ? 10 : 0, 'rgba(36,38,42,0.98)');
		ctx.restore();
		this.zone(x, y, mw, mh, () => {}, true);
		fillRR(ctx, x + 28, y + 26, mw - 56, 36, 18, '#1b1c1f');
		text(ctx, 'Search for apps, settings and documents', x + 54, y + 49, '13px ' + FONT, '#9aa0a6');
		text(ctx, 'Pinned', x + 40, y + 102, '600 14px ' + FONT, '#ffffff');
		this.apps.forEach((a, i) => {
			const tx = x + 28 + (i % 4) * 136;
			const ty = y + 124 + Math.floor(i / 4) * 110;
			this.icon(ctx, a, tx + 46, ty + 10, 44, 0.22);
			ctx.textAlign = 'center';
			text(ctx, a.name, tx + 68, ty + 80, '12px ' + FONT, '#e8ecec');
			ctx.textAlign = 'left';
			this.zone(tx, ty, 136, 100, () => this.open(d, a.win, idx));
		});
		ctx.fillStyle = '#1e2023';
		ctx.fillRect(x, y + mh - 64, mw, 64);
		ctx.fillStyle = '#5a7fa8';
		ctx.beginPath();
		ctx.arc(x + 52, y + mh - 32, 16, 0, Math.PI * 2);
		ctx.fill();
		ctx.textAlign = 'center';
		text(ctx, (this.user[0] ?? 'U').toUpperCase(), x + 52, y + mh - 26, '600 15px ' + FONT, '#ffffff');
		ctx.textAlign = 'left';
		text(ctx, this.user, x + 80, y + mh - 27, '13px ' + FONT, '#e8ecec');
		// Power: locks the screen
		ctx.strokeStyle = '#e8ecec';
		ctx.lineWidth = 1.6;
		ctx.beginPath();
		ctx.arc(x + mw - 46, y + mh - 31, 8, -Math.PI / 2 + 0.6, Math.PI * 1.5 - 0.6);
		ctx.stroke();
		line(ctx, x + mw - 46, y + mh - 42, x + mw - 46, y + mh - 32);
		this.zone(x + mw - 70, y + mh - 56, 48, 48, () => lock());
	}

	/** Launchpad on a Mac, the app grid of GNOME: big icons over a dimmed screen */
	appGrid(ctx: CanvasRenderingContext2D, d: DeskState, w: number, h: number, idx: number): void {
		const top = this.area(h).top;
		ctx.fillStyle = this.kind === 'macos' ? 'rgba(36,28,58,0.9)' : 'rgba(10,10,12,0.82)';
		ctx.fillRect(this.kind === 'linux' ? 64 : 0, top, w, h - top);
		// Empty space closes the grid; it takes the click so nothing below gets it
		this.zone(0, top, w, h - top, () => {});
		fillRR(ctx, w / 2 - 160, top + 40, 320, 36, 18, 'rgba(255,255,255,0.18)');
		ctx.textAlign = 'center';
		text(ctx, 'Search', w / 2, top + 63, '14px ' + FONT, '#e6e6e6');
		const s = 96;
		const gap = 90;
		const total = this.apps.length * (s + gap) - gap;
		this.apps.forEach((a, i) => {
			const ix = (w - total) / 2 + i * (s + gap);
			const iy = h / 2 - s;
			this.icon(ctx, a, ix, iy, s, 0.24);
			text(ctx, a.name, ix + s / 2, iy + s + 30, '15px ' + FONT, '#ffffff');
			this.zone(ix - 20, iy - 10, s + 40, s + 50, () => this.open(d, a.win, idx));
		});
		ctx.textAlign = 'left';
	}
}

/** The name an intranet greets: the first part of the account that is more than an initial (h.lindner: Lindner) */
function greetName(user: string): string {
	const name = user.split(/[._]/).find((p) => p.length > 1) ?? user;
	return name.charAt(0).toUpperCase() + name.slice(1);
}
