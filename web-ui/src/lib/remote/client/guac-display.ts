/**
 * The picture of an RDP or VNC session: guacd draws on numbered layers (0 is
 * the screen, more are shown above it, the negative ones are buffers nobody
 * sees) and marks each finished frame with a sync. Instructions run in the
 * order they came, also when an image takes time to decode.
 */
export interface GuacamoleLayer {
	canvas: HTMLCanvasElement;
	ctx: CanvasRenderingContext2D | null;
	parent: number;
	x: number;
	y: number;
	z: number;
	alpha: number;
}

/** Where the picture is on the page's canvas, in CSS pixels */
export interface GuacamolePlace {
	scale: number;
	x: number;
	y: number;
}

/** guacd's channel masks as canvas operations */
const OPERATIONS: Record<number, GlobalCompositeOperation> = {
	0x1: 'destination-in',
	0x2: 'destination-out',
	0x4: 'source-in',
	0x6: 'source-atop',
	0x8: 'source-out',
	0x9: 'destination-atop',
	0xa: 'xor',
	0xb: 'destination-over',
	0xc: 'copy',
	0xe: 'source-over',
	0xf: 'lighter'
};

/** No side of a remote screen is longer */
const MAX_SIDE = 16384;

interface Task {
	ready: boolean;
	run: () => void;
}

export class GuacamoleDisplay {
	canvas: HTMLCanvasElement;
	ctx: CanvasRenderingContext2D | null;
	layers = new Map<number, GuacamoleLayer>();
	tasks: Task[] = [];
	/** The rectangle of the current path of each layer, which cfill fills */
	paths = new Map<number, [number, number, number, number]>();
	place: GuacamolePlace = { scale: 1, x: 0, y: 0 };

	constructor(canvas: HTMLCanvasElement) {
		this.canvas = canvas;
		this.ctx = canvas.getContext('2d');
	}

	/** Forgets the picture and what waits to be drawn: a new session starts */
	reset(): void {
		this.layers.clear();
		this.paths.clear();
		this.tasks = [];
	}

	get width(): number {
		return this.layers.get(0)?.canvas.width ?? 0;
	}
	get height(): number {
		return this.layers.get(0)?.canvas.height ?? 0;
	}

	/** Draws an instruction's part in its turn; false when it is none of the picture's */
	handle(opcode: string, args: string[]): boolean {
		const n = args.map(Number);
		const at = (i: number) => n[i] || 0;
		switch (opcode) {
			case 'size':
				this.queue(() => this.resizeLayer(at(0), at(1), at(2)));
				return true;
			case 'copy':
				this.queue(() => this.copy(at(0), at(1), at(2), at(3), at(4), at(5), at(6), at(7), at(8)));
				return true;
			case 'transfer':
				// Of the functions for each pixel guacd's RDP and VNC send, SRC (0x3) is a copy and the
				// rest invert or combine colours; those show as the plain source
				this.queue(() => this.copy(at(0), at(1), at(2), at(3), at(4), 0xe, at(6), at(7), at(8)));
				return true;
			case 'rect':
				this.queue(() => this.paths.set(at(0), [at(1), at(2), at(3), at(4)]));
				return true;
			case 'cfill':
				this.queue(() => this.fill(at(0), at(1), `rgba(${at(2)}, ${at(3)}, ${at(4)}, ${at(5) / 255})`));
				return true;
			case 'cursor':
				this.queue(() => this.setCursor(at(0), at(1), at(2), at(3), at(4), at(5), at(6)));
				return true;
			case 'move':
				this.queue(() => {
					const layer = this.layer(at(0));
					[layer.parent, layer.x, layer.y, layer.z] = [at(1), at(2), at(3), at(4)];
				});
				return true;
			case 'shade':
				this.queue(() => {
					this.layer(at(0)).alpha = at(1) / 255;
				});
				return true;
			case 'dispose':
				this.queue(() => {
					this.paths.delete(at(0));
					// The screen itself stays
					if (at(0) !== 0) this.layers.delete(at(0));
				});
				return true;
		}
		return false;
	}

	/** An image, in its turn once decoded; one the browser can't read is left out */
	image(mask: number, layer: number, x: number, y: number, image: Promise<ImageBitmap>): void {
		const task: Task = { ready: false, run: () => {} };
		this.tasks.push(task);
		image
			.then((bitmap) => {
				task.run = () => {
					this.draw(layer, mask, x, y, bitmap.width, bitmap.height, (ctx) => ctx.drawImage(bitmap, x, y));
					bitmap.close();
				};
			})
			.catch(() => {})
			.finally(() => {
				task.ready = true;
				this.pump();
			});
	}

	/** Calls done once everything before it is drawn */
	frame(done: () => void): void {
		this.queue(() => {
			this.render();
			done();
		});
	}

	queue(run: () => void): void {
		this.tasks.push({ ready: true, run });
		this.pump();
	}

	private pump(): void {
		while (this.tasks[0]?.ready) this.tasks.shift()?.run();
	}

	private layer(index: number): GuacamoleLayer {
		let layer = this.layers.get(index);
		if (!layer) {
			const canvas = document.createElement('canvas');
			canvas.width = 0;
			canvas.height = 0;
			layer = {
				canvas,
				ctx: canvas.getContext('2d'),
				parent: index > 0 ? 0 : -1,
				x: 0,
				y: 0,
				z: 0,
				alpha: 1
			};
			this.layers.set(index, layer);
		}
		return layer;
	}

	/** Changes a layer's size and keeps what is drawn on it */
	private resizeLayer(index: number, width: number, height: number): void {
		const layer = this.layer(index);
		const w = Math.min(Math.max(0, width), MAX_SIDE);
		const h = Math.min(Math.max(0, height), MAX_SIDE);
		if (layer.canvas.width === w && layer.canvas.height === h) return;
		const before = layer.canvas;
		layer.canvas = document.createElement('canvas');
		layer.canvas.width = w;
		layer.canvas.height = h;
		layer.ctx = layer.canvas.getContext('2d');
		if (before.width && before.height) layer.ctx?.drawImage(before, 0, 0);
	}

	/** Runs a drawing of the rectangle on a layer; a buffer grows to hold it */
	private draw(
		index: number,
		mask: number,
		x: number,
		y: number,
		w: number,
		h: number,
		paint: (ctx: CanvasRenderingContext2D) => void
	): void {
		const { canvas } = this.layer(index);
		if (index < 0 && (x + w > canvas.width || y + h > canvas.height))
			this.resizeLayer(index, Math.max(canvas.width, x + w), Math.max(canvas.height, y + h));
		const { ctx } = this.layer(index);
		if (!ctx) return;
		ctx.save();
		// Some operations clear everything outside of what they draw
		ctx.beginPath();
		ctx.rect(x, y, w, h);
		ctx.clip();
		ctx.globalCompositeOperation = OPERATIONS[mask] ?? 'source-over';
		paint(ctx);
		ctx.restore();
	}

	private copy(
		from: number,
		sx: number,
		sy: number,
		w: number,
		h: number,
		mask: number,
		to: number,
		x: number,
		y: number
	): void {
		const { canvas } = this.layer(from);
		// Only the part the source has: the rest is nothing, not a scaled picture
		const width = Math.min(w, canvas.width - sx);
		const height = Math.min(h, canvas.height - sy);
		if (width <= 0 || height <= 0) return;
		this.draw(to, mask, x, y, width, height, (ctx) =>
			ctx.drawImage(canvas, sx, sy, width, height, x, y, width, height)
		);
	}

	private fill(mask: number, index: number, color: string): void {
		const path = this.paths.get(index);
		if (!path) return;
		this.paths.delete(index);
		this.draw(index, mask, ...path, (ctx) => {
			ctx.fillStyle = color;
			ctx.fillRect(...path);
		});
	}

	private setCursor(
		hotX: number,
		hotY: number,
		from: number,
		x: number,
		y: number,
		w: number,
		h: number
	): void {
		const { canvas } = this.layer(from);
		if (w <= 0 || h <= 0 || !canvas.width || !canvas.height) return;
		const image = document.createElement('canvas');
		image.width = w;
		image.height = h;
		image.getContext('2d')?.drawImage(canvas, x, y, w, h, 0, 0, w, h);
		this.canvas.style.cursor = `url(${image.toDataURL()}) ${hotX} ${hotY}, default`;
	}

	/** Fits the picture into the canvas, which is as large as its place on the page */
	resize(): void {
		const box = this.canvas.parentElement?.getBoundingClientRect();
		if (!box?.width || !box.height) return;
		const dpr = window.devicePixelRatio || 1;
		const width = Math.round(box.width * dpr);
		const height = Math.round(box.height * dpr);
		if (this.canvas.width !== width || this.canvas.height !== height) {
			this.canvas.width = width;
			this.canvas.height = height;
		}
		this.canvas.style.width = `${box.width}px`;
		this.canvas.style.height = `${box.height}px`;
		this.render();
	}

	/** The remote position under a point of the canvas (CSS pixels) */
	toRemote(x: number, y: number): { x: number; y: number } {
		const clamp = (value: number, size: number) =>
			Math.min(Math.max(0, Math.floor(value)), Math.max(0, size - 1));
		return {
			x: clamp((x - this.place.x) / this.place.scale, this.width),
			y: clamp((y - this.place.y) / this.place.scale, this.height)
		};
	}

	render(): void {
		const { ctx, canvas, width, height } = this;
		if (!width || !height) return;
		const dpr = window.devicePixelRatio || 1;
		const [w, h] = [canvas.width / dpr, canvas.height / dpr];
		const scale = Math.min(w / width, h / height) || 1;
		this.place = { scale, x: (w - width * scale) / 2, y: (h - height * scale) / 2 };
		if (!ctx) return;
		ctx.setTransform(1, 0, 0, 1, 0, 0);
		ctx.clearRect(0, 0, canvas.width, canvas.height);
		ctx.setTransform(scale * dpr, 0, 0, scale * dpr, this.place.x * dpr, this.place.y * dpr);
		ctx.beginPath();
		ctx.save();
		ctx.rect(0, 0, width, height);
		ctx.clip();
		this.renderLayer(ctx, 0, 0, 0, 1);
		ctx.restore();
	}

	private renderLayer(
		ctx: CanvasRenderingContext2D,
		index: number,
		x: number,
		y: number,
		alpha: number
	): void {
		const layer = this.layers.get(index);
		if (!layer) return;
		const shown = alpha * layer.alpha;
		ctx.globalAlpha = shown;
		if (layer.canvas.width && layer.canvas.height) ctx.drawImage(layer.canvas, x, y);
		const above = [...this.layers].filter(([i, l]) => i > 0 && i !== index && l.parent === index);
		above.sort(([, a], [, b]) => a.z - b.z);
		for (const [i, l] of above) this.renderLayer(ctx, i, x + l.x, y + l.y, shown);
	}
}
