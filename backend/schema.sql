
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

CREATE INDEX IF NOT EXISTS episode_url ON episodes(url);
CREATE INDEX IF NOT EXISTS follow_due ON items(favorite,next_check);
