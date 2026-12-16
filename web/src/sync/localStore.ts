import { clientTimeZone } from "../api";
import type { ForgeChange, Project, StatusResponse, StreamEventRecord, SyncSnapshot } from "../api";

const DB_NAME = "pantheon_v2_replica";
const DB_VERSION = 1;
const SNAPSHOT_STORE = "snapshots";
const SNAPSHOT_KEY = "latest";
const DRAFT_STORE = "offlineDrafts";
const GLOBAL_DRAFT_KEY = "__global__";

export interface LocalSnapshot {
  etag: string;
  updatedAt: number;
  spaces: Project[];
  forgeChanges: ForgeChange[];
  events: StreamEventRecord[];
  status: StatusResponse | null;
}

export interface SyncSnapshotResult {
  status: "updated" | "not_modified" | "offline" | "error";
  snapshot: LocalSnapshot | null;
  etag?: string;
}

let dbPromise: Promise<IDBDatabase | null> | null = null;

function isIndexedDBAvailable(): boolean {
  try {
    return typeof indexedDB !== "undefined" && indexedDB !== null;
  } catch {
    return false;
  }
}

function openReplicaDB(): Promise<IDBDatabase | null> {
  if (!isIndexedDBAvailable()) return Promise.resolve(null);
  if (dbPromise) return dbPromise;

  dbPromise = new Promise<IDBDatabase | null>((resolve) => {
    try {
      const req = indexedDB.open(DB_NAME, DB_VERSION);
      req.onupgradeneeded = () => {
        const db = req.result;
        if (!db.objectStoreNames.contains(SNAPSHOT_STORE)) {
          db.createObjectStore(SNAPSHOT_STORE);
        }
        if (!db.objectStoreNames.contains(DRAFT_STORE)) {
          db.createObjectStore(DRAFT_STORE);
        }
      };
      req.onsuccess = () => {
        const db = req.result;
        db.onversionchange = () => {
          db.close();
          dbPromise = null;
        };
        db.onclose = () => {
          dbPromise = null;
        };
        resolve(db);
      };
      req.onerror = () => {
        dbPromise = null;
        resolve(null);
      };
      req.onblocked = () => {
        resolve(null);
      };
    } catch {
      dbPromise = null;
      resolve(null);
    }
  });

  return dbPromise;
}

function draftKey(spaceId: string): string {
  const trimmed = (spaceId || "").trim();
  return trimmed || GLOBAL_DRAFT_KEY;
}

function normalizeSnapshot(raw: unknown): LocalSnapshot | null {
  if (!raw || typeof raw !== "object") return null;
  const obj = raw as Partial<LocalSnapshot>;
  return {
    etag: typeof obj.etag === "string" ? obj.etag : "",
    updatedAt: typeof obj.updatedAt === "number" && Number.isFinite(obj.updatedAt) ? obj.updatedAt : Date.now(),
    spaces: Array.isArray(obj.spaces) ? obj.spaces : [],
    forgeChanges: Array.isArray(obj.forgeChanges) ? obj.forgeChanges : [],
    events: Array.isArray(obj.events) ? obj.events : [],
    status: obj.status && typeof obj.status === "object" ? obj.status : null,
  };
}

export async function loadLocalSnapshot(): Promise<LocalSnapshot | null> {
  const db = await openReplicaDB();
  if (!db) return null;

  return new Promise<LocalSnapshot | null>((resolve) => {
    try {
      const tx = db.transaction(SNAPSHOT_STORE, "readonly");
      const req = tx.objectStore(SNAPSHOT_STORE).get(SNAPSHOT_KEY);
      req.onsuccess = () => resolve(normalizeSnapshot(req.result));
      req.onerror = () => resolve(null);
    } catch {
      resolve(null);
    }
  });
}

export async function saveLocalSnapshot(snap: Partial<LocalSnapshot>): Promise<void> {
  const db = await openReplicaDB();
  if (!db) return;

  const existing = await loadLocalSnapshot();
  const merged: LocalSnapshot = {
    etag: snap.etag !== undefined ? snap.etag : existing?.etag || "",
    updatedAt: typeof snap.updatedAt === "number" && Number.isFinite(snap.updatedAt) ? snap.updatedAt : Date.now(),
    spaces: snap.spaces !== undefined ? snap.spaces : existing?.spaces || [],
    forgeChanges: snap.forgeChanges !== undefined ? snap.forgeChanges : existing?.forgeChanges || [],
    events: snap.events !== undefined ? snap.events : existing?.events || [],
    status: snap.status !== undefined ? snap.status : existing?.status || null,
  };

  return new Promise<void>((resolve) => {
    try {
      const tx = db.transaction(SNAPSHOT_STORE, "readwrite");
      tx.objectStore(SNAPSHOT_STORE).put(merged, SNAPSHOT_KEY);
      tx.oncomplete = () => resolve();
      tx.onerror = () => resolve();
      tx.onabort = () => resolve();
    } catch {
      resolve();
    }
  });
}

export async function saveOfflineDraft(spaceId: string, text: string): Promise<void> {
  const db = await openReplicaDB();
  if (!db) return;

  const key = draftKey(spaceId);
  return new Promise<void>((resolve) => {
    try {
      const tx = db.transaction(DRAFT_STORE, "readwrite");
      if (!text) {
        tx.objectStore(DRAFT_STORE).delete(key);
      } else {
        tx.objectStore(DRAFT_STORE).put({ text, updatedAt: Date.now() }, key);
      }
      tx.oncomplete = () => resolve();
      tx.onerror = () => resolve();
      tx.onabort = () => resolve();
    } catch {
      resolve();
    }
  });
}

export async function loadOfflineDraft(spaceId: string): Promise<string> {
  const db = await openReplicaDB();
  if (!db) return "";

  const key = draftKey(spaceId);
  return new Promise<string>((resolve) => {
    try {
      const tx = db.transaction(DRAFT_STORE, "readonly");
      const req = tx.objectStore(DRAFT_STORE).get(key);
      req.onsuccess = () => {
        const res = req.result as { text?: string } | string | undefined;
        if (typeof res === "string") resolve(res);
        else if (res && typeof res.text === "string") resolve(res.text);
        else resolve("");
      };
      req.onerror = () => resolve("");
    } catch {
      resolve("");
    }
  });
}

export async function clearOfflineDraft(spaceId: string): Promise<void> {
  const db = await openReplicaDB();
  if (!db) return;

  const key = draftKey(spaceId);
  return new Promise<void>((resolve) => {
    try {
      const tx = db.transaction(DRAFT_STORE, "readwrite");
      tx.objectStore(DRAFT_STORE).delete(key);
      tx.oncomplete = () => resolve();
      tx.onerror = () => resolve();
      tx.onabort = () => resolve();
    } catch {
      resolve();
    }
  });
}

export async function syncSnapshotFromServer(apiBase = "", token = ""): Promise<SyncSnapshotResult> {
  const existing = await loadLocalSnapshot();
  const base = apiBase.replace(/\/+$/, "");
  const url = `${base}/api/v1/sync/snapshot`;
  const headers = new Headers({ Accept: "application/json" });
  if (token) {
    headers.set("Authorization", `Bearer ${token}`);
  }
  const zone = clientTimeZone();
  if (zone) headers.set("X-Client-Timezone", zone);
  if (existing?.etag) {
    headers.set("If-None-Match", existing.etag);
  }

  let resp: Response;
  try {
    resp = await fetch(url, {
      method: "GET",
      headers,
      credentials: "same-origin",
    });
  } catch {
    return { status: "offline", snapshot: existing, etag: existing?.etag };
  }

  if (resp.status === 304) {
    const etag = resp.headers.get("ETag") || existing?.etag || "";
    return { status: "not_modified", snapshot: existing, etag };
  }

  if (!resp.ok) {
    return { status: "error", snapshot: existing, etag: existing?.etag };
  }

  try {
    const data = (await resp.json()) as Partial<SyncSnapshot>;
    const etag = resp.headers.get("ETag") || data.etag || data.version || "";
    const next: LocalSnapshot = {
      etag,
      updatedAt: Date.now(),
      spaces: Array.isArray(data.spaces) ? data.spaces : existing?.spaces || [],
      forgeChanges: Array.isArray(data.forge_changes) ? data.forge_changes : existing?.forgeChanges || [],
      events: Array.isArray(data.events) ? data.events : existing?.events || [],
      status: data.status !== undefined ? data.status : existing?.status || null,
    };
    await saveLocalSnapshot(next);
    return { status: "updated", snapshot: next, etag };
  } catch {
    return { status: "error", snapshot: existing, etag: existing?.etag };
  }
}
