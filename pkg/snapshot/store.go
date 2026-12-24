package snapshot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex"
)

const schema = `
CREATE TABLE IF NOT EXISTS snapshots (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    taken_at    TEXT    NOT NULL,
    quote       TEXT    NOT NULL,
    total_value REAL    NOT NULL,
    label       TEXT    NOT NULL DEFAULT '',
    note        TEXT    NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS positions (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    snapshot_id INTEGER NOT NULL REFERENCES snapshots(id) ON DELETE CASCADE,
    source      TEXT    NOT NULL,
    account     TEXT    NOT NULL DEFAULT '',
    category    TEXT    NOT NULL DEFAULT '',
    asset       TEXT    NOT NULL,
    quantity    REAL    NOT NULL,
    price       REAL    NOT NULL DEFAULT 0,
    value       REAL    NOT NULL DEFAULT 0,
    meta        TEXT    NOT NULL DEFAULT '{}'
);

CREATE INDEX IF NOT EXISTS idx_snapshots_taken_at ON snapshots(taken_at);
CREATE INDEX IF NOT EXISTS idx_snapshots_label ON snapshots(label);
CREATE INDEX IF NOT EXISTS idx_positions_snapshot_id ON positions(snapshot_id);
CREATE INDEX IF NOT EXISTS idx_positions_source ON positions(source);
CREATE INDEX IF NOT EXISTS idx_positions_asset ON positions(asset);
`

// Store persists portfolio snapshots in SQLite.
type Store struct {
	db *sql.DB
}

// NewStore opens (or creates) the snapshots database under
// {workspacePath}/memory/snapshots/snapshots.db.
func NewStore(workspacePath string) (*Store, error) {
	dir := filepath.Join(workspacePath, "memory", "snapshots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("snapshot: create dir: %w", err)
	}
	dbPath := filepath.Join(dir, "snapshots.db")
	// sqlitex.Open puts busy_timeout, foreign_keys, WAL and synchronous in the DSN, so
	// EVERY pooled connection has them. Several handles write this file (the agent's
	// tools, the web handler, the scheduled portfolio source); pragmas run through
	// db.Exec configured only one connection and left no busy timeout, so two writers
	// collided with "database is locked" at once.
	db, err := sqlitex.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("snapshot: open db: %w", err)
	}

	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("snapshot: create schema: %w", err)
	}

	// Migrate: add quote column to positions if it doesn't exist yet.
	db.Exec(`ALTER TABLE positions ADD COLUMN quote TEXT NOT NULL DEFAULT ''`) //nolint:errcheck

	return &Store{db: db}, nil
}

// Close releases the database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

// ErrReservedLabel is returned by SaveSnapshot for the label LabelAuto.
var ErrReservedLabel = errors.New("the snapshot label \"auto\" is reserved for scheduled snapshots")

// IsReservedLabel reports whether label is the reserved automatic label, in any
// case and with surrounding spaces.
func IsReservedLabel(label string) bool {
	return strings.EqualFold(strings.TrimSpace(label), LabelAuto)
}

// SaveSnapshot persists a snapshot and its positions. It sets snap.ID on success.
// The label "auto" is reserved for SaveAutoSnapshot and refused here.
func (s *Store) SaveSnapshot(ctx context.Context, snap *Snapshot) (int64, error) {
	if IsReservedLabel(snap.Label) {
		return 0, ErrReservedLabel
	}
	return s.save(ctx, snap)
}

// SaveAutoSnapshot persists a scheduled snapshot: it sets the label, keeps a note
// that is an automatic one (AutoNote, or AutoNoteWith for a snapshot with unpriced
// assets; anything else is replaced by AutoNote) and stores the time in UTC. Only
// the scheduled portfolio source calls it.
func (s *Store) SaveAutoSnapshot(ctx context.Context, snap *Snapshot) (int64, error) {
	snap.Label = LabelAuto
	if !IsAutoNote(snap.Note) {
		snap.Note = AutoNote
	}
	snap.TakenAt = snap.TakenAt.UTC()
	return s.save(ctx, snap)
}

func (s *Store) save(ctx context.Context, snap *Snapshot) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`INSERT INTO snapshots (taken_at, quote, total_value, label, note) VALUES (?, ?, ?, ?, ?)`,
		snap.TakenAt.Format(time.RFC3339), snap.Quote, snap.TotalValue, snap.Label, snap.Note,
	)
	if err != nil {
		return 0, fmt.Errorf("snapshot: insert snapshot: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	snap.ID = id

	for i := range snap.Positions {
		p := &snap.Positions[i]
		p.SnapshotID = id

		meta := "{}"
		if len(p.Meta) > 0 {
			b, _ := json.Marshal(p.Meta)
			meta = string(b)
		}

		_, err := tx.ExecContext(ctx,
			`INSERT INTO positions (snapshot_id, source, account, category, asset, quantity, quote, price, value, meta)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, p.Source, p.Account, p.Category, p.Asset, p.Quantity, p.Quote, p.Price, p.Value, meta,
		)
		if err != nil {
			return 0, fmt.Errorf("snapshot: insert position %s/%s: %w", p.Source, p.Asset, err)
		}
	}

	return id, tx.Commit()
}

// GetSnapshot retrieves a single snapshot by ID, including positions.
func (s *Store) GetSnapshot(ctx context.Context, id int64) (*Snapshot, error) {
	snap := &Snapshot{}
	var takenAt string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, taken_at, quote, total_value, label, note FROM snapshots WHERE id = ?`, id,
	).Scan(&snap.ID, &takenAt, &snap.Quote, &snap.TotalValue, &snap.Label, &snap.Note)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("snapshot %d not found", id)
		}
		return nil, err
	}
	snap.TakenAt, _ = time.Parse(time.RFC3339, takenAt)

	positions, err := s.loadPositions(ctx, id)
	if err != nil {
		return nil, err
	}
	snap.Positions = positions
	return snap, nil
}

// QuerySnapshots returns snapshots matching the filter. Positions are loaded
// only if the caller needs them (via GetSnapshot).
func (s *Store) QuerySnapshots(ctx context.Context, f QueryFilter) ([]Snapshot, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}

	var where []string
	var args []any

	if f.Since != nil {
		where = append(where, "s.taken_at >= ?")
		args = append(args, f.Since.Format(time.RFC3339))
	}
	if f.Until != nil {
		where = append(where, "s.taken_at <= ?")
		args = append(args, f.Until.Format(time.RFC3339))
	}
	if f.Label != "" {
		where = append(where, "s.label = ?")
		args = append(args, f.Label)
	}
	// Automatic snapshots appear only when they are asked for by their label.
	where, args = excludeAuto(f.Label, where, args)

	// Source and Asset filters require a join to positions.
	needJoin := f.Source != "" || f.Asset != ""
	fromClause := "snapshots s"
	if needJoin {
		fromClause = "snapshots s JOIN positions p ON p.snapshot_id = s.id"
		if f.Source != "" {
			where = append(where, "p.source = ?")
			args = append(args, f.Source)
		}
		if f.Asset != "" {
			where = append(where, "p.asset = ?")
			args = append(args, strings.ToUpper(f.Asset))
		}
	}

	query := fmt.Sprintf("SELECT DISTINCT s.id, s.taken_at, s.quote, s.total_value, s.label, s.note FROM %s", fromClause)
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY s.taken_at DESC"
	query += fmt.Sprintf(" LIMIT %d OFFSET %d", limit, f.Offset)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []Snapshot
	for rows.Next() {
		var snap Snapshot
		var takenAt string
		if err := rows.Scan(&snap.ID, &takenAt, &snap.Quote, &snap.TotalValue, &snap.Label, &snap.Note); err != nil {
			return nil, err
		}
		snap.TakenAt, _ = time.Parse(time.RFC3339, takenAt)
		results = append(results, snap)
	}
	return results, rows.Err()
}

// SnapshotSummary computes aggregate statistics over matching snapshots.
func (s *Store) SnapshotSummary(ctx context.Context, f SummaryFilter) (*Summary, error) {
	var where []string
	var args []any

	if f.Since != nil {
		where = append(where, "s.taken_at >= ?")
		args = append(args, f.Since.Format(time.RFC3339))
	}
	if f.Until != nil {
		where = append(where, "s.taken_at <= ?")
		args = append(args, f.Until.Format(time.RFC3339))
	}
	if f.Label != "" {
		where = append(where, "s.label = ?")
		args = append(args, f.Label)
	}
	where, args = excludeAuto(f.Label, where, args)

	needJoin := f.Source != ""
	fromClause := "snapshots s"
	if needJoin {
		fromClause = "snapshots s JOIN positions p ON p.snapshot_id = s.id"
		where = append(where, "p.source = ?")
		args = append(args, f.Source)
	}

	whereClause := ""
	if len(where) > 0 {
		whereClause = " WHERE " + strings.Join(where, " AND ")
	}

	// Aggregate query.
	aggQuery := fmt.Sprintf(
		`SELECT COUNT(*), COALESCE(MIN(s.taken_at),''), COALESCE(MAX(s.taken_at),''),
		        COALESCE(MIN(s.total_value),0), COALESCE(MAX(s.total_value),0),
		        COALESCE(AVG(s.total_value),0), COALESCE(s.quote,'')
		 FROM (SELECT DISTINCT s.id, s.taken_at, s.total_value, s.quote FROM %s%s) s`,
		fromClause, whereClause,
	)

	summary := &Summary{}
	var earliest, latest, quote string
	err := s.db.QueryRowContext(ctx, aggQuery, args...).Scan(
		&summary.Count, &earliest, &latest,
		&summary.MinValue, &summary.MaxValue, &summary.AvgValue, &quote,
	)
	if err != nil {
		return nil, err
	}
	summary.Quote = quote

	if summary.Count == 0 {
		return summary, nil
	}

	summary.Earliest, _ = time.Parse(time.RFC3339, earliest)
	summary.Latest, _ = time.Parse(time.RFC3339, latest)

	// Get earliest and latest values for change calculation.
	var earliestValue, latestValue float64
	earlyQ := fmt.Sprintf(
		`SELECT s.total_value FROM (SELECT DISTINCT s.id, s.taken_at, s.total_value FROM %s%s ORDER BY s.taken_at ASC LIMIT 1) s`,
		fromClause, whereClause,
	)
	s.db.QueryRowContext(ctx, earlyQ, args...).Scan(&earliestValue)

	lateQ := fmt.Sprintf(
		`SELECT s.total_value FROM (SELECT DISTINCT s.id, s.taken_at, s.total_value FROM %s%s ORDER BY s.taken_at DESC LIMIT 1) s`,
		fromClause, whereClause,
	)
	s.db.QueryRowContext(ctx, lateQ, args...).Scan(&latestValue)

	summary.LatestValue = latestValue
	summary.Change = latestValue - earliestValue
	if earliestValue != 0 {
		summary.ChangePct = (summary.Change / earliestValue) * 100
	}

	// Get second-to-last snapshot value for prev-change calculation.
	prevQ := fmt.Sprintf(
		`SELECT s.total_value FROM (SELECT DISTINCT s.id, s.taken_at, s.total_value FROM %s%s ORDER BY s.taken_at DESC LIMIT 2) s ORDER BY s.taken_at ASC LIMIT 1`,
		fromClause, whereClause,
	)
	var prevValue float64
	s.db.QueryRowContext(ctx, prevQ, args...).Scan(&prevValue)
	summary.PrevValue = prevValue
	summary.PrevChange = latestValue - prevValue
	if prevValue != 0 {
		summary.PrevChangePct = (summary.PrevChange / prevValue) * 100
	}

	if f.Label == LabelAuto {
		if err := s.coverage(ctx, summary, fromClause, whereClause, args); err != nil {
			return nil, err
		}
	}

	// Group-by queries.
	if f.GroupBy != "" {
		groups, err := s.computeGroups(ctx, f, fromClause, whereClause, args)
		if err != nil {
			return nil, err
		}
		summary.Groups = groups
	}

	return summary, nil
}

// coverage fills the summary's account-coverage fields from the notes of the
// snapshots it counted.
func (s *Store) coverage(ctx context.Context, summary *Summary, fromClause, whereClause string, args []any) error {
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(
		`SELECT DISTINCT s.id, s.taken_at, s.note FROM %s%s ORDER BY s.taken_at ASC, s.id ASC`,
		fromClause, whereClause), args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var covers []string // the accounts left out, per snapshot, oldest first
	missing := map[string]bool{}
	for rows.Next() {
		var id int64
		var takenAt, note string
		if err := rows.Scan(&id, &takenAt, &note); err != nil {
			return err
		}
		m := MissingFromNote(note)
		if len(m) > 0 {
			summary.Partial++
		}
		for _, a := range m {
			missing[a] = true
		}
		covers = append(covers, strings.Join(m, ","))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for a := range missing {
		summary.Missing = append(summary.Missing, a)
	}
	sort.Strings(summary.Missing)
	for _, c := range covers {
		summary.MixedCoverage = summary.MixedCoverage || c != covers[0]
	}
	if n := len(covers); n > 1 {
		summary.ChangeMixed = covers[n-1] != covers[0]
		summary.PrevMixed = covers[n-1] != covers[n-2]
	}
	return nil
}

func (s *Store) computeGroups(ctx context.Context, f SummaryFilter, fromClause, whereClause string, args []any) ([]GroupSummary, error) {
	var groupExpr string
	switch f.GroupBy {
	case "day":
		groupExpr = "SUBSTR(s.taken_at, 1, 10)"
	case "week":
		groupExpr = "STRFTIME('%Y-W%W', s.taken_at)"
	case "month":
		groupExpr = "SUBSTR(s.taken_at, 1, 7)"
	case "source":
		// Need positions join for source grouping.
		if !strings.Contains(fromClause, "positions") {
			fromClause = "snapshots s JOIN positions p ON p.snapshot_id = s.id"
		}
		groupExpr = "p.source"
	default:
		return nil, nil
	}

	query := fmt.Sprintf(
		`SELECT %s AS grp, COUNT(DISTINCT s.id), AVG(s.total_value), MIN(s.total_value), MAX(s.total_value)
		 FROM %s%s GROUP BY grp ORDER BY grp`,
		groupExpr, fromClause, whereClause,
	)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var groups []GroupSummary
	for rows.Next() {
		var g GroupSummary
		if err := rows.Scan(&g.Key, &g.Count, &g.AvgValue, &g.MinValue, &g.MaxValue); err != nil {
			return nil, err
		}
		groups = append(groups, g)
	}
	return groups, rows.Err()
}

// DeleteSnapshots removes snapshots matching the filter. It always keeps the
// most recent KeepLast snapshots (default 5) as a safety measure.
//
// Automatic snapshots (see LabelAuto) are the pipeline's baselines and are handled
// apart from the owner's:
//   - the KeepLast safety net is computed over the owner's snapshots, so that the
//     96 automatic rows a day cannot take it up; a delete by the label "auto"
//     computes it over the automatic ones instead;
//   - a filter touches automatic rows only when its Label is exactly "auto", or when
//     it names one by ID (an explicit request; the ID is not protected by KeepLast
//     unless it is among the newest automatic rows of a label=auto delete). A delete
//     by time or by another label never removes one: PruneAuto is their retention.
func (s *Store) DeleteSnapshots(ctx context.Context, f DeleteFilter) (int, error) {
	keepLast := f.KeepLast
	if keepLast <= 0 {
		keepLast = 5
	}

	// Get IDs to keep (most recent N), of the class this delete works on.
	autoCond, autoArgs := autoSQL("")
	keepQuery := `SELECT id FROM snapshots WHERE NOT ` + autoCond + ` ORDER BY taken_at DESC LIMIT ?`
	if f.Label == LabelAuto {
		keepQuery = `SELECT id FROM snapshots WHERE ` + autoCond + ` ORDER BY taken_at DESC LIMIT ?`
	}
	keepRows, err := s.db.QueryContext(ctx, keepQuery, append(autoArgs, keepLast)...)
	if err != nil {
		return 0, err
	}
	var keepIDs []int64
	for keepRows.Next() {
		var id int64
		keepRows.Scan(&id)
		keepIDs = append(keepIDs, id)
	}
	keepRows.Close()

	var where []string
	var args []any

	if f.ID != nil {
		where = append(where, "id = ?")
		args = append(args, *f.ID)
	}
	if f.Before != nil {
		where = append(where, "taken_at < ?")
		args = append(args, f.Before.Format(time.RFC3339))
	}
	if f.Label != "" {
		where = append(where, "label = ?")
		args = append(args, f.Label)
	}

	if len(where) == 0 {
		return 0, fmt.Errorf("delete requires at least one filter (id, before, or label)")
	}
	// Without the label "auto" or an explicit ID, automatic rows are out of reach.
	if f.Label != LabelAuto && f.ID == nil {
		where = append(where, "NOT "+autoCond)
		args = append(args, autoArgs...)
	}

	// Exclude kept IDs.
	if len(keepIDs) > 0 {
		placeholders := make([]string, len(keepIDs))
		for i, id := range keepIDs {
			placeholders[i] = "?"
			args = append(args, id)
		}
		where = append(where, fmt.Sprintf("id NOT IN (%s)", strings.Join(placeholders, ",")))
	}

	// Delete positions first (cascade may handle this, but be explicit).
	delPosQuery := fmt.Sprintf(
		"DELETE FROM positions WHERE snapshot_id IN (SELECT id FROM snapshots WHERE %s)",
		strings.Join(where, " AND "),
	)
	s.db.ExecContext(ctx, delPosQuery, args...)

	delQuery := fmt.Sprintf("DELETE FROM snapshots WHERE %s", strings.Join(where, " AND "))
	res, err := s.db.ExecContext(ctx, delQuery, args...)
	if err != nil {
		return 0, err
	}

	n, _ := res.RowsAffected()
	return int(n), nil
}

func (s *Store) loadPositions(ctx context.Context, snapshotID int64) ([]Position, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, snapshot_id, source, account, category, asset, quantity, quote, price, value, meta
		 FROM positions WHERE snapshot_id = ?`, snapshotID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var positions []Position
	for rows.Next() {
		var p Position
		var metaJSON string
		if err := rows.Scan(&p.ID, &p.SnapshotID, &p.Source, &p.Account, &p.Category,
			&p.Asset, &p.Quantity, &p.Quote, &p.Price, &p.Value, &metaJSON); err != nil {
			return nil, err
		}
		if metaJSON != "" && metaJSON != "{}" {
			json.Unmarshal([]byte(metaJSON), &p.Meta)
		}
		positions = append(positions, p)
	}
	return positions, rows.Err()
}

// PruneAuto deletes automatic snapshots (label LabelAuto and an automatic note, see
// IsAutoNote) taken
// more than keepDays days before now, except the first of each UTC day. It never
// touches a snapshot with any other label, so snapshots the owner or the model took
// are safe. It returns the number of snapshots deleted. keepDays must be positive:
// zero would delete every day's first snapshot too.
func (s *Store) PruneAuto(ctx context.Context, keepDays int) (int, error) {
	return s.pruneAutoAt(ctx, time.Now(), keepDays)
}

func (s *Store) pruneAutoAt(ctx context.Context, now time.Time, keepDays int) (int, error) {
	if keepDays <= 0 {
		return 0, fmt.Errorf("snapshot: PruneAuto keepDays must be positive (got %d)", keepDays)
	}
	cutoff := now.UTC().AddDate(0, 0, -keepDays)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	autoCond, autoArgs := autoSQL("")
	rows, err := tx.QueryContext(ctx,
		`SELECT id, taken_at FROM snapshots WHERE `+autoCond+` ORDER BY taken_at ASC, id ASC`, autoArgs...)
	if err != nil {
		return 0, err
	}
	var doomed []int64
	firstOfDay := map[string]bool{}
	for rows.Next() {
		var id int64
		var takenAt string
		if err := rows.Scan(&id, &takenAt); err != nil {
			rows.Close()
			return 0, err
		}
		t, perr := time.Parse(time.RFC3339, takenAt)
		if perr != nil {
			continue // not a time we wrote: leave it
		}
		t = t.UTC()
		day := t.Format("2006-01-02")
		first := !firstOfDay[day]
		firstOfDay[day] = true
		if t.Before(cutoff) && !first {
			doomed = append(doomed, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	// Positions are deleted explicitly although foreign_keys is on for every
	// connection (see NewStore): the cascade is then redundant, not required. The
	// snapshot delete repeats the automatic test, so nothing else can be removed.
	for _, id := range doomed {
		if _, err := tx.ExecContext(ctx, `DELETE FROM positions WHERE snapshot_id = ?`, id); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM snapshots WHERE id = ? AND `+autoCond, append([]any{id}, autoArgs...)...); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(doomed), nil
}
