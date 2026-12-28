package storage

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"

	"kitsune.com.br/terminal/internal/session"
)

// Store persists terminal tabs and command blocks in SQLite.
type Store struct {
	db *sql.DB
}

// DefaultDBPath returns the macOS/Unix application support SQLite database path.
func DefaultDBPath() (string, error) {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	appDir := filepath.Join(cfgDir, "KitsuneTerminal")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		return "", fmt.Errorf("create app data dir: %w", err)
	}
	return filepath.Join(appDir, "state.db"), nil
}

// Open opens (or creates) a SQLite database at dbPath and runs schema migrations.
func Open(dbPath string) (*Store, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create db parent dir: %w", err)
		}
	}

	dsn := dbPath
	if dbPath != ":memory:" {
		dsn = fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)", dbPath)
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	if dbPath == ":memory:" {
		if _, err := db.Exec(`PRAGMA foreign_keys = ON;`); err != nil {
			_ = db.Close()
			return nil, err
		}
	}

	store := &Store{db: db}
	if err := store.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS tabs (
	id TEXT PRIMARY KEY,
	title TEXT NOT NULL,
	custom_title INTEGER NOT NULL DEFAULT 0,
	position INTEGER NOT NULL,
	cwd TEXT NOT NULL,
	shell TEXT NOT NULL,
	is_active INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS blocks (
	id TEXT PRIMARY KEY,
	tab_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	command TEXT NOT NULL,
	cwd TEXT NOT NULL,
	output TEXT NOT NULL DEFAULT '',
	truncated INTEGER NOT NULL DEFAULT 0,
	exit_code INTEGER,
	status TEXT NOT NULL,
	started_at INTEGER NOT NULL,
	finished_at INTEGER,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	is_collapsed INTEGER NOT NULL DEFAULT 0,
	was_alt_screen INTEGER NOT NULL DEFAULT 0,
	FOREIGN KEY(tab_id) REFERENCES tabs(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_blocks_tab_seq ON blocks(tab_id, seq);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}
	// Backfill custom_title column on pre-existing databases created before this migration.
	_, _ = s.db.Exec(`ALTER TABLE tabs ADD COLUMN custom_title INTEGER NOT NULL DEFAULT 0`)
	return nil
}

// LoadTabs loads all persisted tabs (ordered by position) with their blocks (ordered by seq).
func (s *Store) LoadTabs() ([]session.Tab, error) {
	rows, err := s.db.Query(`
		SELECT id, title, custom_title, position, cwd, shell, is_active, created_at
		FROM tabs
		ORDER BY position ASC, created_at ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query tabs: %w", err)
	}
	defer rows.Close()

	var tabs []session.Tab
	for rows.Next() {
		var t session.Tab
		var customTitle, isActive int
		if err := rows.Scan(&t.ID, &t.Title, &customTitle, &t.Position, &t.CWD, &t.Shell, &isActive, &t.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan tab: %w", err)
		}
		t.CustomTitle = customTitle != 0
		t.IsActive = isActive != 0
		t.Status = session.TabStatusStarting
		t.Blocks = []session.Block{}
		tabs = append(tabs, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range tabs {
		blocks, err := s.loadBlocksForTab(tabs[i].ID)
		if err != nil {
			return nil, err
		}
		tabs[i].Blocks = blocks
		if len(blocks) > 0 {
			last := blocks[len(blocks)-1]
			if last.ExitCode != nil {
				code := *last.ExitCode
				tabs[i].LastExitCode = &code
			}
		}
	}

	return tabs, nil
}

func (s *Store) loadBlocksForTab(tabID string) ([]session.Block, error) {
	rows, err := s.db.Query(`
		SELECT id, tab_id, seq, command, cwd, output, truncated, exit_code, status,
		       started_at, finished_at, duration_ms, is_collapsed, was_alt_screen
		FROM blocks
		WHERE tab_id = ?
		ORDER BY seq ASC
	`, tabID)
	if err != nil {
		return nil, fmt.Errorf("query blocks for tab %s: %w", tabID, err)
	}
	defer rows.Close()

	blocks := []session.Block{}
	for rows.Next() {
		var b session.Block
		var truncated, isCollapsed, wasAlt int
		var exitCode, finishedAt sql.NullInt64
		var status string
		if err := rows.Scan(
			&b.ID, &b.TabID, &b.Seq, &b.Command, &b.CWD, &b.Output,
			&truncated, &exitCode, &status, &b.StartedAt, &finishedAt,
			&b.DurationMs, &isCollapsed, &wasAlt,
		); err != nil {
			return nil, fmt.Errorf("scan block: %w", err)
		}
		b.Truncated = truncated != 0
		b.IsCollapsed = isCollapsed != 0
		b.WasAltScr = wasAlt != 0
		if exitCode.Valid {
			v := int(exitCode.Int64)
			b.ExitCode = &v
		}
		if finishedAt.Valid {
			v := finishedAt.Int64
			b.FinishedAt = &v
		}
		// Any block that was mid-run when the app terminated becomes finished.
		if status != string(session.BlockStatusFinished) {
			b.Status = session.BlockStatusFinished
		} else {
			b.Status = session.BlockStatus(status)
		}
		blocks = append(blocks, b)
	}
	return blocks, rows.Err()
}

// UpsertTab inserts or updates a tab row.
func (s *Store) UpsertTab(t session.Tab) error {
	_, err := s.db.Exec(`
		INSERT INTO tabs (id, title, custom_title, position, cwd, shell, is_active, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title = excluded.title,
			custom_title = excluded.custom_title,
			position = excluded.position,
			cwd = excluded.cwd,
			shell = excluded.shell,
			is_active = excluded.is_active
	`, t.ID, t.Title, boolToInt(t.CustomTitle), t.Position, t.CWD, t.Shell, boolToInt(t.IsActive), t.CreatedAt)
	return err
}

// SetActiveTab marks one tab as active and all others as inactive.
func (s *Store) SetActiveTab(tabID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`UPDATE tabs SET is_active = 0`); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE tabs SET is_active = 1 WHERE id = ?`, tabID); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateTabTitle updates a persisted tab's title and whether it is user-customized.
func (s *Store) UpdateTabTitle(tabID, title string, custom bool) error {
	_, err := s.db.Exec(`UPDATE tabs SET title = ?, custom_title = ? WHERE id = ?`, title, boolToInt(custom), tabID)
	return err
}

// UpdateTabCWD updates a persisted tab's working directory.
func (s *Store) UpdateTabCWD(tabID, cwd string) error {
	_, err := s.db.Exec(`UPDATE tabs SET cwd = ? WHERE id = ?`, cwd, tabID)
	return err
}

// DeleteTab removes a tab and cascades deletion of its blocks.
func (s *Store) DeleteTab(tabID string) error {
	_, err := s.db.Exec(`DELETE FROM tabs WHERE id = ?`, tabID)
	return err
}

// UpsertBlock inserts or updates a block row.
func (s *Store) UpsertBlock(b session.Block) error {
	truncated := boolToInt(b.Truncated)
	collapsed := boolToInt(b.IsCollapsed)
	wasAlt := boolToInt(b.WasAltScr)

	var exitCode any
	if b.ExitCode != nil {
		exitCode = *b.ExitCode
	}
	var finishedAt any
	if b.FinishedAt != nil {
		finishedAt = *b.FinishedAt
	}

	_, err := s.db.Exec(`
		INSERT INTO blocks (
			id, tab_id, seq, command, cwd, output, truncated, exit_code, status,
			started_at, finished_at, duration_ms, is_collapsed, was_alt_screen
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			output = excluded.output,
			truncated = excluded.truncated,
			exit_code = excluded.exit_code,
			status = excluded.status,
			finished_at = excluded.finished_at,
			duration_ms = excluded.duration_ms,
			is_collapsed = excluded.is_collapsed,
			was_alt_screen = excluded.was_alt_screen
	`, b.ID, b.TabID, b.Seq, b.Command, b.CWD, b.Output, truncated, exitCode,
		string(b.Status), b.StartedAt, finishedAt, b.DurationMs, collapsed, wasAlt)
	return err
}

// SetBlockCollapsed updates the collapsed flag of a single block.
func (s *Store) SetBlockCollapsed(blockID string, collapsed bool) error {
	_, err := s.db.Exec(`UPDATE blocks SET is_collapsed = ? WHERE id = ?`, boolToInt(collapsed), blockID)
	return err
}

// SetAllBlocksCollapsed updates the collapsed flag for every block in a tab.
func (s *Store) SetAllBlocksCollapsed(tabID string, collapsed bool) error {
	_, err := s.db.Exec(`UPDATE blocks SET is_collapsed = ? WHERE tab_id = ?`, boolToInt(collapsed), tabID)
	return err
}

// DeleteBlock deletes a single block.
func (s *Store) DeleteBlock(blockID string) error {
	_, err := s.db.Exec(`DELETE FROM blocks WHERE id = ?`, blockID)
	return err
}

// ClearTabBlocks removes all blocks for a given tab.
func (s *Store) ClearTabBlocks(tabID string) error {
	_, err := s.db.Exec(`DELETE FROM blocks WHERE tab_id = ?`, tabID)
	return err
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
