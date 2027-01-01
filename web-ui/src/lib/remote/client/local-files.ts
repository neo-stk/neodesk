/**
 * The local folder of the file transfer sheet, through the File System
 * Access API where the browser has it (Chrome and Edge over HTTPS).
 */

/** The File System Access folder picker (Chrome and Edge); TypeScript's DOM lib does not have it */
interface DirectoryPickerWindow {
	showDirectoryPicker?: (options?: { mode?: 'read' | 'readwrite' }) => Promise<FileSystemDirectoryHandle>;
}

interface LocalEntryBase {
	name: string;
	size: number;
	modifiedTime: number;
}

/** A folder in the local list */
export interface LocalDirEntry extends LocalEntryBase {
	isDir: true;
	handle?: FileSystemDirectoryHandle;
}

/** A file in the local list */
export interface LocalFileEntry extends LocalEntryBase {
	isDir: false;
	handle?: FileSystemFileHandle;
}

export type LocalEntry = LocalDirEntry | LocalFileEntry;

/** A folder inside a walked local folder */
export interface LocalWalkDir {
	name: string;
	/** Below the walked folder, with `/` separators */
	relativePath: string;
	isDir: true;
}

/** A file inside a walked local folder */
export interface LocalWalkFile {
	name: string;
	/** Below the walked folder, with `/` separators */
	relativePath: string;
	size: number;
	modifiedTime: number;
	isDir: false;
	/** The file, read during the walk */
	file: File;
}

/** A local folder tree, folders sorted parents first (what RDFileTransfer.uploadFolder takes) */
export interface LocalWalk {
	rootName: string;
	dirs: LocalWalkDir[];
	files: LocalWalkFile[];
}

/** A level above the current folder */
interface StackEntry {
	handle: FileSystemDirectoryHandle | null;
	path: string;
}

function pickerWindow(): Window & DirectoryPickerWindow {
	return window;
}

function isFsAccessSupported(): boolean {
	return typeof pickerWindow().showDirectoryPicker === 'function' && window.isSecureContext === true;
}

function showDirectoryPicker(options: { mode?: 'read' | 'readwrite' }): Promise<FileSystemDirectoryHandle> {
	const picker = pickerWindow().showDirectoryPicker;
	if (typeof picker !== 'function') throw new TypeError('showDirectoryPicker is not a function');
	return picker.call(window, options);
}

/** A folder listing's order: folders first, then by name */
export function foldersFirst(
	a: { isDir: boolean; name: string },
	b: { isDir: boolean; name: string }
): number {
	if (a.isDir !== b.isDir) return a.isDir ? -1 : 1;
	return a.name.localeCompare(b.name, undefined, { sensitivity: 'base' });
}

/** The order folders are made in: parents first */
export function byRelativePath(a: { relativePath: string }, b: { relativePath: string }): number {
	return a.relativePath.length - b.relativePath.length || a.relativePath.localeCompare(b.relativePath);
}

export class LocalFiles {
	_rootHandle: FileSystemDirectoryHandle | null = null;
	_currentHandle: FileSystemDirectoryHandle | null = null;
	/** The levels above the current folder */
	_pathStack: StackEntry[] = [];
	_currentPath = '';

	static isSupported = isFsAccessSupported;

	get currentPath(): string {
		return this._currentPath;
	}

	get hasRoot(): boolean {
		return !!this._rootHandle;
	}

	async pickRoot(): Promise<string> {
		if (!isFsAccessSupported()) {
			throw new Error('unsupported');
		}
		this._rootHandle = await showDirectoryPicker({ mode: 'readwrite' });
		return this.goHome();
	}

	async listCurrent(): Promise<LocalEntry[]> {
		if (!this._currentHandle) return [];
		const entries: LocalEntry[] = [];
		for await (const entry of this._currentHandle.values()) {
			entries.push(
				entry.kind === 'directory'
					? { name: entry.name, isDir: true, size: 0, modifiedTime: 0, handle: entry }
					: { name: entry.name, isDir: false, size: 0, modifiedTime: 0, handle: entry }
			);
		}
		entries.sort(foldersFirst);
		for (const e of entries) {
			if (e.isDir || !e.handle) continue;
			try {
				const file = await e.handle.getFile();
				e.size = file.size;
				e.modifiedTime = file.lastModified ? Math.floor(file.lastModified / 1000) : 0;
			} catch {
				/* ignore */
			}
		}
		return entries;
	}

	async enterDir(entry: LocalEntry | null | undefined): Promise<string | undefined> {
		if (!entry || !entry.isDir || !entry.handle) return;
		this._pathStack.push({ handle: this._currentHandle, path: this._currentPath });
		this._currentHandle = entry.handle;
		this._currentPath = this._currentPath + (this._currentPath.endsWith('/') ? '' : '/') + entry.name;
		return this._currentPath;
	}

	async goUp(): Promise<string> {
		const prev = this._pathStack.pop();
		if (prev) {
			this._currentHandle = prev.handle;
			this._currentPath = prev.path;
		}
		return this._currentPath;
	}

	async goHome(): Promise<string> {
		if (!this._rootHandle) return '';
		this._currentHandle = this._rootHandle;
		this._pathStack = [];
		this._currentPath = this._rootHandle.name || '';
		return this._currentPath;
	}

	async readFile(entry: LocalEntry | null | undefined): Promise<File | null> {
		if (!entry || entry.isDir || !entry.handle) return null;
		return entry.handle.getFile();
	}

	/** Everything in a local folder, its subfolders too */
	async walkFolder(entry: LocalEntry | null | undefined): Promise<LocalWalk> {
		if (!entry || !entry.isDir) {
			return { rootName: '', dirs: [], files: [] };
		}
		const dirs: LocalWalkDir[] = [];
		const files: LocalWalkFile[] = [];
		async function walkHandle(dirHandle: FileSystemDirectoryHandle, relPrefix: string): Promise<void> {
			for await (const child of dirHandle.values()) {
				const rel = relPrefix ? relPrefix + '/' + child.name : child.name;
				if (child.kind === 'directory') {
					dirs.push({ name: child.name, relativePath: rel, isDir: true });
					await walkHandle(child, rel);
				} else {
					const file = await child.getFile();
					files.push({
						name: child.name,
						relativePath: rel,
						size: file.size,
						modifiedTime: file.lastModified ? Math.floor(file.lastModified / 1000) : 0,
						isDir: false,
						file: file
					});
				}
			}
		}
		// A folder of the list always has its handle
		if (!entry.handle) throw new TypeError('No folder handle to walk');
		await walkHandle(entry.handle, '');
		dirs.sort(byRelativePath);
		return { rootName: entry.name || 'folder', dirs, files };
	}

	async saveDownload(fileName: string, blob: Blob): Promise<boolean> {
		if (!this._currentHandle || !isFsAccessSupported()) return false;
		try {
			const fh = await this._currentHandle.getFileHandle(fileName, { create: true });
			const w = await fh.createWritable();
			await w.write(blob);
			await w.close();
			return true;
		} catch (e) {
			console.warn('[LocalFiles] save to folder failed:', e);
			return false;
		}
	}
}
