package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/mikaelstaldal/go-server-common/sqlite"
)

// migrations lists schema versions in order. Index 0 is the migration that
// brings a fresh database (user_version 0) up to version 1, and so on. To
// evolve the schema, append a new []string; never edit an existing entry,
// because deployed databases have already applied it.
var migrations = [][]string{
	schemaV1,
	schemaV2,
	schemaV3,
	schemaV4,
	schemaV5,
	schemaV6,
	schemaV7,
	schemaV8,
	schemaV9,
	schemaV10,
}

// linksSchemaVersion is the schema version that introduces the note_links table
// (schemaV6). A database whose user_version is below this when OpenDB runs has
// never had its wikilinks indexed, so OpenDB performs the one-time backfill.
const linksSchemaVersion = 6

// OpenDB opens (creating if absent) the SQLite database at path, applies the
// requested PRAGMAs, and runs any outstanding schema migrations. extraPragmas
// are passed verbatim as `_pragma=` query values (e.g. "synchronous=NORMAL").
//
// Migration is strict (sqlite.MigrateStrict): each batch runs under the write
// lock so two processes starting against the same stale database cannot both
// apply it, and a database written by a newer build — one whose user_version
// exceeds the migrations this binary carries — is refused rather than operated
// on with a schema this binary does not know.
//
// When the database predates linksSchemaVersion, OpenDB additionally runs a
// one-time backfill of the note_links index (see backfillNoteLinks): the
// note_links schema is created by an SQL migration, but populating it requires
// parsing note content for wikilinks, which cannot be expressed in SQL. The
// pre-migration user_version is read before migrating (via an Open with no
// migrations applied, which still opens with the correct PRAGMAs) so the
// backfill runs exactly once, on the upgrade that first creates the table.
func OpenDB(path string, busyTimeout int, extraPragmas ...string) (*sql.DB, error) {
	// Open without applying migrations so the pre-migration user_version is
	// observable; sqlite.Open still configures PRAGMAs and sets WAL on a fresh DB.
	db, err := sqlite.Open(path, busyTimeout, nil, extraPragmas...)
	if err != nil {
		return nil, err
	}
	prevVersion, err := sqlite.UserVersion(db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	// context.Background(): the write-lock wait from BEGIN IMMEDIATE onward is
	// bounded by the busy_timeout the caller passes — 5s from every call site in
	// main.go — not by this ctx, and MyNotes has no cancellable context at
	// startup: main() builds one only for shutdown.
	if err := sqlite.MigrateStrict(context.Background(), db, migrations); err != nil {
		_ = db.Close()
		if errors.Is(err, sqlite.ErrSchemaTooNew) {
			return nil, fmt.Errorf("%s was written by a newer version of MyNotes; upgrade the binary: %w", path, err)
		}
		return nil, err
	}
	if prevVersion < linksSchemaVersion {
		if err := backfillNoteLinks(context.Background(), db); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("backfill note links: %w", err)
		}
	}
	return db, nil
}

// InitSchema brings the database up to the latest schema version, applying any
// migrations the database has not yet seen. It is idempotent and safe to run on
// every startup, and refuses a database newer than this binary understands
// (sqlite.ErrSchemaTooNew), as OpenDB does.
func InitSchema(db *sql.DB) error {
	return sqlite.MigrateStrict(context.Background(), db, migrations)
}

// CreateDataDir ensures the directory holding the database file exists.
func CreateDataDir(dbPath string) error {
	return sqlite.CreateDataDir(dbPath)
}

// schemaV7 adds publishing: the rendered HTML a note was published as, plus the
// set of artifacts that HTML references.
//
// The published page is a snapshot — the title and HTML are those of the moment
// the note was published, and editing the note does not touch them — so title
// and html are stored here rather than read through to `notes`. Keying on
// note_id with ON DELETE CASCADE (the note_links precedent, schemaV6) makes
// deleting a note unpublish it.
//
// published_note_artifacts is what keeps the artifact store private: the public
// artifact route serves a digest only if some published note references it, so
// publishing one note exposes that note's images and nothing else. It is a join
// table rather than a column on `artifacts` because the same artifact may be
// referenced by several published notes, and unpublishing one of them must not
// withdraw the others.
var schemaV7 = []string{
	`CREATE TABLE IF NOT EXISTS published_notes (
		note_id      INTEGER PRIMARY KEY REFERENCES notes(id) ON DELETE CASCADE,
		title        TEXT NOT NULL,
		html         TEXT NOT NULL,
		published_at TEXT NOT NULL
	)`,

	`CREATE TABLE IF NOT EXISTS published_note_artifacts (
		note_id INTEGER NOT NULL REFERENCES published_notes(note_id) ON DELETE CASCADE,
		sha256  TEXT NOT NULL,
		PRIMARY KEY (note_id, sha256)
	)`,

	// The composite PK (note_id, sha256) indexes the "artifacts of published
	// note N" direction. The public artifact route asks the other question — "is
	// this digest published at all?" — which needs its own index since sha256 is
	// not a PK prefix.
	`CREATE INDEX IF NOT EXISTS idx_published_note_artifacts_sha256 ON published_note_artifacts(sha256)`,
}

// schemaV6 adds the note_links index: one row per outgoing wikilink from a note
// to another note's slug. target_slug is stored as text (not a note id) so a
// link to a not-yet-created note is retained and resolves automatically once
// that note exists; deleting the source note cascades its rows away, and a link
// pointing at a deleted note simply becomes dangling (dropped by the read-time
// JOIN). Mirrors the note_tags precedent (schemaV4). Existing notes are indexed
// once by backfillNoteLinks (see OpenDB) since populating this needs content
// parsing that SQL cannot express.
var schemaV6 = []string{
	`CREATE TABLE IF NOT EXISTS note_links (
		source_note_id INTEGER NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
		target_slug    TEXT NOT NULL,
		PRIMARY KEY (source_note_id, target_slug)
	)`,

	// The composite PK (source_note_id, target_slug) already indexes the
	// outgoing direction ("links from note N"). The backlink direction ("notes
	// linking to slug S") needs its own index since target_slug is not a PK
	// prefix.
	`CREATE INDEX IF NOT EXISTS idx_note_links_target_slug ON note_links(target_slug)`,
}

// schemaV5 drops the tags.name column: a tag is now identified solely by its
// slug, which doubles as the display label.
var schemaV5 = []string{
	`ALTER TABLE tags DROP COLUMN name`,
}

var schemaV4 = []string{
	`CREATE TABLE IF NOT EXISTS tags (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		slug       TEXT NOT NULL UNIQUE,
		name       TEXT NOT NULL,
		created_at TEXT NOT NULL
	)`,

	`CREATE TABLE IF NOT EXISTS note_tags (
		note_id INTEGER NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
		tag_id  INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
		PRIMARY KEY (note_id, tag_id)
	)`,

	// The composite PK (note_id, tag_id) already indexes the "tags of note N"
	// direction (note_id is the leading column). "notes with tag N" needs its
	// own index since tag_id is not a PK prefix.
	`CREATE INDEX IF NOT EXISTS idx_note_tags_tag_id ON note_tags(tag_id)`,
}

var schemaV3 = []string{
	`ALTER TABLE notes ADD COLUMN version INTEGER NOT NULL DEFAULT 1`,
}

var schemaV2 = []string{
	`CREATE TABLE IF NOT EXISTS artifacts (
		sha256       TEXT PRIMARY KEY,
		content      BLOB NOT NULL,
		content_type TEXT NOT NULL,
		created_at   TEXT NOT NULL
	)`,
}

var schemaV1 = []string{
	`CREATE TABLE IF NOT EXISTS notes (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		slug       TEXT NOT NULL UNIQUE,
		title      TEXT NOT NULL,
		content    TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,

	// Composite index carries the id tie-break so the browse ordering
	// (updated_at DESC, id DESC) is served without a sort step.
	`CREATE INDEX IF NOT EXISTS idx_notes_updated_at ON notes(updated_at DESC, id DESC)`,

	// Full-text index kept in sync with `notes` via triggers. content='notes'
	// makes it an external-content table (no duplicated row storage).
	`CREATE VIRTUAL TABLE IF NOT EXISTS notes_fts USING fts5(
		title,
		content,
		content='notes',
		content_rowid='id'
	)`,

	`CREATE TRIGGER IF NOT EXISTS notes_fts_insert AFTER INSERT ON notes BEGIN
		INSERT INTO notes_fts(rowid, title, content) VALUES (new.id, new.title, new.content);
	END`,

	// External-content tables require the 'delete' bookkeeping command on
	// delete/update; a plain DELETE/INSERT mirror corrupts the index.
	`CREATE TRIGGER IF NOT EXISTS notes_fts_delete AFTER DELETE ON notes BEGIN
		INSERT INTO notes_fts(notes_fts, rowid, title, content) VALUES ('delete', old.id, old.title, old.content);
	END`,

	// Unscoped (AFTER UPDATE ON notes), per ARCHITECTURE.md.
	`CREATE TRIGGER IF NOT EXISTS notes_fts_update AFTER UPDATE ON notes BEGIN
		INSERT INTO notes_fts(notes_fts, rowid, title, content) VALUES ('delete', old.id, old.title, old.content);
		INSERT INTO notes_fts(rowid, title, content) VALUES (new.id, new.title, new.content);
	END`,
}

// schemaV9 replaces edit counters with millisecond timestamps. Normalize older
// second-precision rows too, so textual timestamp ordering remains chronological.
var schemaV9 = []string{
	`ALTER TABLE notes DROP COLUMN version`,
	`UPDATE notes SET created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at), updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)`,
}
