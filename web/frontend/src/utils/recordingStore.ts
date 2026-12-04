/**
 * Crash-safe local persistence for in-progress browser recordings.
 *
 * Recordings live in volatile RAM until the user stops and uploads them, so a
 * dismissed dialog, a dead tab, or a hard browser crash loses the whole take.
 * This module persists every recorded chunk to IndexedDB as it arrives, so a
 * recording can be recovered and uploaded (or downloaded) after the fact.
 *
 * Why IndexedDB and not localStorage: localStorage caps at ~5 MB and cannot
 * store raw Blob chunks efficiently; IndexedDB stores Blobs natively.
 *
 * Chunk source: wavesurfer.js 7.10.1 (the version pinned in package.json)
 * RecordPlugin emits `record-data-available` with the raw MediaRecorder chunk
 * on every `mediaRecorderTimeslice` (configured to 1000 ms in AudioRecorder),
 * plus a final chunk when the recorder stops. The plugin's `mediaRecorder`
 * itself is private in 7.10.1, so there is no public `requestData()` to flush
 * a partial timeslice on tab close — the worst case on a hard crash is losing
 * the single in-flight timeslice chunk (< 1 s), never the whole recording.
 *
 * Schema (DB `scriberr-autosave`, version 1):
 * - `sessions` (keyPath `id`): { id, mimeType, startedAt, updatedAt, chunkCount }
 * - `chunks` (autoIncrement key, index `bySession` on `sessionId`):
 *   { sessionId, blob, createdAt }
 *
 * Chunk 0 holds the EBML/WebM init header, so an assembled blob decodes with
 * FFmpeg / WhisperX even when a crash leaves the trailing WebM Duration
 * header missing (an <audio> element may then report `Infinity` — expected).
 *
 * Cleanup contract: a session (and all its chunks) is deleted only after a
 * confirmed successful upload, or on an explicit user Discard. Never on a
 * failed upload or a dialog dismiss.
 */

export interface RecordingSession {
	id: string;
	mimeType: string;
	startedAt: number;
	updatedAt: number;
	chunkCount: number;
}

interface ChunkRecord {
	sessionId: string;
	blob: Blob;
	createdAt: number;
}

const DB_NAME = "scriberr-autosave";
const DB_VERSION = 1;
const SESSIONS_STORE = "sessions";
const CHUNKS_STORE = "chunks";
const CHUNKS_BY_SESSION_INDEX = "bySession";

/** Event fired on window when the recoverable-session set may have changed. */
export const RECOVERY_CHANGED_EVENT = "scriberr:recovery-changed";

/**
 * Id of the session currently being recorded, if any. It is kept in module
 * state (not persisted) so `listRecoverableSessions()` can exclude the live
 * recording — only finished, un-uploaded sessions are recoverable.
 */
let activeSessionId: string | null = null;

export function markSessionActive(id: string | null): void {
	activeSessionId = id;
}

function notifyRecoveryChanged(): void {
	window.dispatchEvent(new Event(RECOVERY_CHANGED_EVENT));
}

function requestToPromise<T>(request: IDBRequest<T>): Promise<T> {
	return new Promise((resolve, reject) => {
		request.onsuccess = () => resolve(request.result);
		request.onerror = () => reject(request.error);
	});
}

function transactionDone(tx: IDBTransaction): Promise<void> {
	return new Promise((resolve, reject) => {
		tx.oncomplete = () => resolve();
		tx.onerror = () => reject(tx.error);
		tx.onabort = () => reject(tx.error);
	});
}

function openDb(): Promise<IDBDatabase> {
	return new Promise((resolve, reject) => {
		const request = indexedDB.open(DB_NAME, DB_VERSION);
		request.onupgradeneeded = () => {
			const db = request.result;
			if (!db.objectStoreNames.contains(SESSIONS_STORE)) {
				db.createObjectStore(SESSIONS_STORE, { keyPath: "id" });
			}
			if (!db.objectStoreNames.contains(CHUNKS_STORE)) {
				const chunks = db.createObjectStore(CHUNKS_STORE, {
					autoIncrement: true,
				});
				chunks.createIndex(CHUNKS_BY_SESSION_INDEX, "sessionId", {
					unique: false,
				});
			}
		};
		request.onsuccess = () => resolve(request.result);
		request.onerror = () => reject(request.error);
	});
}

export async function createSession(id: string, mimeType: string): Promise<void> {
	const db = await openDb();
	const now = Date.now();
	const session: RecordingSession = {
		id,
		mimeType,
		startedAt: now,
		updatedAt: now,
		chunkCount: 0,
	};
	const tx = db.transaction(SESSIONS_STORE, "readwrite");
	tx.objectStore(SESSIONS_STORE).put(session);
	await transactionDone(tx);
	db.close();
	notifyRecoveryChanged();
}

export async function appendChunk(sessionId: string, blob: Blob): Promise<void> {
	// wavesurfer.js emits `record-data-available` even for 0-byte chunks; the
	// plugin itself only keeps non-empty ones, and so do we.
	if (blob.size === 0) return;

	const db = await openDb();
	// One transaction across both stores: the chunk and the session's
	// chunkCount / updatedAt update commit (or fail) together.
	const tx = db.transaction([CHUNKS_STORE, SESSIONS_STORE], "readwrite");
	const chunk: ChunkRecord = {
		sessionId,
		blob,
		createdAt: Date.now(),
	};
	tx.objectStore(CHUNKS_STORE).add(chunk);

	const sessionRequest = tx
		.objectStore(SESSIONS_STORE)
		.get(sessionId) as IDBRequest<RecordingSession | undefined>;
	const session = await requestToPromise(sessionRequest);
	if (session) {
		tx.objectStore(SESSIONS_STORE).put({
			...session,
			chunkCount: session.chunkCount + 1,
			updatedAt: Date.now(),
		});
	}
	await transactionDone(tx);
	db.close();
}

export async function listRecoverableSessions(): Promise<RecordingSession[]> {
	const db = await openDb();
	const tx = db.transaction(SESSIONS_STORE, "readonly");
	const sessions = await requestToPromise(
		tx.objectStore(SESSIONS_STORE).getAll(),
	);
	await transactionDone(tx);
	db.close();
	return (sessions as RecordingSession[])
		.filter((s) => s.chunkCount > 0 && s.id !== activeSessionId)
		.sort((a, b) => b.startedAt - a.startedAt);
}

export async function assembleSessionBlob(
	session: RecordingSession,
): Promise<Blob> {
	const db = await openDb();
	const tx = db.transaction(CHUNKS_STORE, "readonly");
	const index = tx.objectStore(CHUNKS_STORE).index(CHUNKS_BY_SESSION_INDEX);
	// getAll on the index returns records in autoIncrement key order, i.e.
	// insertion order, which is the order the chunks were recorded in.
	const chunks = await requestToPromise(
		index.getAll(IDBKeyRange.only(session.id)),
	);
	await transactionDone(tx);
	db.close();
	const blobs = (chunks as ChunkRecord[]).map((c) => c.blob);
	return new Blob(blobs, { type: session.mimeType || "audio/webm" });
}

export async function deleteSession(sessionId: string): Promise<void> {
	const db = await openDb();
	const tx = db.transaction([CHUNKS_STORE, SESSIONS_STORE], "readwrite");
	const index = tx.objectStore(CHUNKS_STORE).index(CHUNKS_BY_SESSION_INDEX);
	const keys = await requestToPromise(
		index.getAllKeys(IDBKeyRange.only(sessionId)),
	);
	const chunksStore = tx.objectStore(CHUNKS_STORE);
	for (const key of keys) {
		chunksStore.delete(key);
	}
	tx.objectStore(SESSIONS_STORE).delete(sessionId);
	await transactionDone(tx);
	db.close();
	if (activeSessionId === sessionId) {
		activeSessionId = null;
	}
	notifyRecoveryChanged();
}

/** Trigger a browser download of a blob (used for recovered recordings). */
export function downloadBlob(blob: Blob, filename: string): void {
	const url = URL.createObjectURL(blob);
	const a = document.createElement("a");
	a.href = url;
	a.download = filename;
	document.body.appendChild(a);
	a.click();
	a.remove();
	// Let the download start before revoking.
	setTimeout(() => URL.revokeObjectURL(url), 1000);
}
