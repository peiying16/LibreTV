import Database from 'better-sqlite3';
import { createHash } from 'node:crypto';
import { mkdirSync } from 'node:fs';
import { join, resolve } from 'node:path';
import type { HistoryEntry } from '@/lib/db';

type Row = Record<string, unknown>;
const hash = (value: string) => createHash('sha256').update(value).digest('hex').slice(0, 32);
export function libraryId(sourceUrl: string, vodId: string): string {
  const u = new URL(sourceUrl); u.hash = ''; u.pathname = u.pathname.replace(/\/+$/, '');
  return hash(`${u.href.replace(/\/$/, '')}\n${vodId}`);
}
export class LibraryStore {
  readonly db: Database.Database;
  readonly root: string;
  constructor(root: string) {
    this.root = resolve(root); mkdirSync(this.root, { recursive: true });
    this.db = new Database(join(this.root, 'library.sqlite'));
    this.db.pragma('busy_timeout = 5000'); this.db.pragma('journal_mode = WAL'); this.db.pragma('foreign_keys = ON');
    this.db.exec(`
      CREATE TABLE IF NOT EXISTS items (
        id TEXT PRIMARY KEY, source TEXT NOT NULL, vod_id TEXT NOT NULL, title TEXT NOT NULL, cover TEXT NOT NULL DEFAULT '',
        favorite INTEGER NOT NULL DEFAULT 1, generation INTEGER NOT NULL DEFAULT 1, error TEXT, updated_at INTEGER NOT NULL,
        next_check INTEGER NOT NULL DEFAULT 0, cleanup_through INTEGER NOT NULL DEFAULT 0
      );
      CREATE TABLE IF NOT EXISTS episodes (
        id TEXT PRIMARY KEY, item_id TEXT NOT NULL REFERENCES items(id), episode_key TEXT NOT NULL, title TEXT NOT NULL,
        ordinal INTEGER NOT NULL, url TEXT NOT NULL, generation INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'queued',
        completed INTEGER NOT NULL DEFAULT 0, total INTEGER NOT NULL DEFAULT 0, bytes INTEGER NOT NULL DEFAULT 0,
        error TEXT, entry TEXT, owner TEXT NOT NULL DEFAULT '', lease_until INTEGER NOT NULL DEFAULT 0,
        attempts INTEGER NOT NULL DEFAULT 0, retry_at INTEGER NOT NULL DEFAULT 0, UNIQUE(item_id, episode_key)
      );
      CREATE INDEX IF NOT EXISTS episode_queue ON episodes(status, retry_at, lease_until);
      CREATE TABLE IF NOT EXISTS progress (
        episode_id TEXT PRIMARY KEY REFERENCES episodes(id), position REAL NOT NULL, duration REAL NOT NULL,
        updated_at INTEGER NOT NULL
      );
      CREATE TABLE IF NOT EXISTS worker_status (id INTEGER PRIMARY KEY CHECK(id=1), heartbeat INTEGER NOT NULL, error TEXT);
      CREATE TABLE IF NOT EXISTS history (id TEXT PRIMARY KEY, payload TEXT NOT NULL, updated_at INTEGER NOT NULL);
      CREATE TABLE IF NOT EXISTS online_progress (id TEXT PRIMARY KEY, position REAL NOT NULL, duration REAL NOT NULL, updated_at INTEGER NOT NULL);
      CREATE TABLE IF NOT EXISTS revisions (id INTEGER PRIMARY KEY, value INTEGER NOT NULL);
      INSERT OR IGNORE INTO revisions VALUES(1,0);
      PRAGMA user_version = 1;
    `);
    for (const table of ['items', 'episodes', 'progress', 'history']) for (const event of ['INSERT', 'UPDATE', 'DELETE']) {
      this.db.exec(`CREATE TRIGGER IF NOT EXISTS revision_${table}_${event} AFTER ${event} ON ${table} BEGIN UPDATE revisions SET value=value+1 WHERE id=1; END;`);
    }
  }
  close() { this.db.close(); }
  private row(sql: string, ...args: (string | number)[]) { return this.db.prepare(sql).get(...args) as Row | undefined; }
  private rows(sql: string, ...args: (string | number)[]) { return this.db.prepare(sql).all(...args) as Row[]; }
  historyList(): HistoryEntry[] { return this.rows('SELECT * FROM history ORDER BY updated_at DESC LIMIT 100').map(row => JSON.parse(String(row.payload))); }
  saveHistory(entry: Omit<HistoryEntry, 'id'>, onlyIfMissing = false) {
    this.db.transaction(() => {
    const id = libraryId(entry.sourceUrl || entry.sourceKey, entry.vodId);
    const old = this.row('SELECT payload FROM history WHERE id=?', id);
    if (old && onlyIfMissing) return;
    const previous = old ? JSON.parse(String(old.payload)) as HistoryEntry : null;
    const progress = this.onlineProgress(entry.sourceUrl || entry.sourceKey, entry.vodId, entry.episodeIndex);
    const data = { ...previous, ...entry, id, timestamp: Date.now(), playbackPosition: entry.playbackPosition > 0 ? entry.playbackPosition : progress?.position ?? (previous?.episodeIndex === entry.episodeIndex ? previous.playbackPosition : 0), duration: entry.duration || progress?.duration || previous?.duration || 0 };
    this.db.prepare('INSERT INTO history VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET payload=excluded.payload,updated_at=excluded.updated_at').run(id, JSON.stringify(data), data.timestamp);
    this.db.prepare('DELETE FROM history WHERE id NOT IN (SELECT id FROM history ORDER BY updated_at DESC LIMIT 100)').run();
    }).immediate();
  }
  removeHistory(id?: string) {
    this.db.transaction(() => {
      if (id) { this.db.prepare('DELETE FROM history WHERE id=?').run(id); this.db.prepare('DELETE FROM online_progress WHERE id LIKE ?').run(id + ':%'); this.db.prepare('DELETE FROM progress WHERE episode_id IN (SELECT id FROM episodes WHERE item_id=?)').run(id); }
      else { this.db.prepare('DELETE FROM history').run(); this.db.prepare('DELETE FROM online_progress').run(); this.db.prepare('DELETE FROM progress').run(); }
    })();
  }
  onlineProgress(sourceUrl: string, vodId: string, index: number): { position: number; duration: number } | null {
    return this.row('SELECT position,duration FROM online_progress WHERE id=?', `${libraryId(sourceUrl, vodId)}:${index}`) as { position: number; duration: number } | undefined ?? null;
  }
  saveOnlineProgress(sourceUrl: string, vodId: string, index: number, position: number, duration: number, ended = false) {
    if (![position, duration].every(Number.isFinite) || duration <= 0 || index < 0 || !Number.isSafeInteger(index)) return;
    this.db.transaction(() => {
    const id = libraryId(sourceUrl, vodId), value = ended ? 0 : Math.max(0, Math.min(position, duration));
    this.db.prepare('INSERT INTO online_progress VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET position=excluded.position,duration=excluded.duration,updated_at=excluded.updated_at').run(`${id}:${index}`, value, duration, Date.now());
    const row = this.row('SELECT payload FROM history WHERE id=?', id);
    if (row) {
      const payload = JSON.parse(String(row.payload)) as HistoryEntry;
      payload.playbackPosition = value; payload.duration = duration; payload.episodeIndex = index; payload.timestamp = Date.now();
      this.db.prepare('UPDATE history SET payload=?,updated_at=? WHERE id=?').run(JSON.stringify(payload), payload.timestamp, id);
    }
    }).immediate();
  }
}
let singleton: LibraryStore | undefined;
export function libraryStore() { return singleton ??= new LibraryStore(process.env.LIBRARY_DATA_DIR || join(process.cwd(), '.libretv')); }
