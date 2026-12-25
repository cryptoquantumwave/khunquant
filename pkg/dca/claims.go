package dca

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// A plan with a total cap takes one claim for each execution before its order is
// sent. A claim is "open" until the run records what happened, "used" when an
// order exists or may exist, and "released" when it is certain that none does.
// Open and used claims count against the cap.
const claimSchema = `
CREATE TABLE IF NOT EXISTS dca_claims (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    plan_id    INTEGER NOT NULL REFERENCES dca_plans(id) ON DELETE CASCADE,
    claimed_ms INTEGER NOT NULL,
    bar_ms     INTEGER NOT NULL DEFAULT 0,
    state      TEXT    NOT NULL DEFAULT 'open',
    told       INTEGER NOT NULL DEFAULT 0,
    -- receipt: what a used claim's run did, until the owner is sent it.
    receipt    TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_dca_claims_plan ON dca_claims(plan_id);
`

var claimMigrations = []string{
	`ALTER TABLE dca_plans ADD COLUMN max_total_exec INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE dca_plans ADD COLUMN fail_streak INTEGER NOT NULL DEFAULT 0`,
	// off_by_cap: the plan is off only because a claim took its last execution.
	`ALTER TABLE dca_plans ADD COLUMN off_by_cap INTEGER NOT NULL DEFAULT 0`,
	// off_notice: why repeated failures turned the plan off, until the owner is told.
	`ALTER TABLE dca_plans ADD COLUMN off_notice TEXT NOT NULL DEFAULT ''`,
	// receipt: what a run without a claim did, until the owner is sent it.
	`ALTER TABLE dca_executions ADD COLUMN receipt TEXT NOT NULL DEFAULT ''`,
}

const (
	// MaxTotalExecLimit is the highest total cap a plan may carry.
	MaxTotalExecLimit = 1000
	// FailedAttemptsLimit is how many refused orders in a row turn a capped plan off.
	FailedAttemptsLimit = 3
	// ClaimStaleAfter is how long an open claim is taken to belong to a running
	// run. It is well above what an order and its read-back take.
	ClaimStaleAfter = 10 * time.Minute
)

// usedSQL counts the executions taken from the plan in the row being read.
const usedSQL = `(SELECT COUNT(*) FROM dca_claims c WHERE c.plan_id = dca_plans.id AND c.state <> 'released')`

// Claim takes one execution of a capped plan, or returns 0 when the plan is off,
// has no execution left, or (barMS > 0) already acted on that bar or a later one.
// Taking the last one turns the plan off in the same transaction.
func (s *Store) Claim(ctx context.Context, planID, barMS int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("dca: claim plan %d: %w", planID, err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		`INSERT INTO dca_claims (plan_id, claimed_ms, bar_ms)
		 SELECT id, ?, ? FROM dca_plans
		 WHERE id = ? AND enabled = 1 AND max_total_exec > 0 AND `+usedSQL+` < max_total_exec
		   AND (? = 0 OR NOT EXISTS (SELECT 1 FROM dca_claims b WHERE b.plan_id = dca_plans.id AND b.bar_ms >= ?))`,
		s.clock().UnixMilli(), barMS, planID, barMS, barMS)
	if err != nil {
		return 0, fmt.Errorf("dca: claim plan %d: %w", planID, err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE dca_plans SET enabled = 0, off_by_cap = 1 WHERE id = ? AND `+usedSQL+` >= max_total_exec`,
		planID); err != nil {
		return 0, fmt.Errorf("dca: claim plan %d: %w", planID, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("dca: claim plan %d: %w", planID, err)
	}
	return id, nil
}

// Receipt is what the owner is sent about a run that placed, or may have placed, an
// order. A claimed run keeps it on its claim, any other on its execution row.
type Receipt struct {
	// Kind is "filled", "pending" or "unknown".
	Kind    string  `json:"kind"`
	Side    string  `json:"side"`
	Symbol  string  `json:"symbol"`
	Qty     float64 `json:"qty,omitempty"`
	Price   float64 `json:"price,omitempty"`
	OrderID string  `json:"order_id,omitempty"`
	Paper   bool    `json:"paper,omitempty"`
}

// receiptLateAfter is how old a run on its execution row is when its receipt says
// when it was: one that was not sent at the time waits for the plan's next run.
const receiptLateAfter = 10 * time.Minute

// PendingReceipt is a receipt the owner has not been sent.
type PendingReceipt struct {
	// ClaimID is the claim it is kept on, and Execution which of the plan's
	// executions that was. Both are 0 for a run that took no claim, whose execution
	// row is ExecID.
	ClaimID   int64
	Execution int
	ExecID    int64
	// Late is when the run was, set only when that was a while ago.
	Late time.Time
	// Unrecorded says that the run's execution row could not be written.
	Unrecorded bool
	Receipt
}

// PendingReceipts returns the plan's receipts still to be sent, oldest first.
func (s *Store) PendingReceipts(ctx context.Context, planID int64) ([]PendingReceipt, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, 0, receipt,
		        (SELECT COUNT(*) FROM dca_claims b WHERE b.plan_id = c.plan_id AND b.id <= c.id AND b.state <> 'released'), ''
		 FROM dca_claims c WHERE plan_id = ? AND receipt <> ''
		 UNION ALL
		 SELECT 0, id, receipt, 0, executed_at FROM dca_executions WHERE plan_id = ? AND receipt <> ''
		 ORDER BY 1, 2`, planID, planID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingReceipt
	for rows.Next() {
		var p PendingReceipt
		var raw, ranAt string
		if err := rows.Scan(&p.ClaimID, &p.ExecID, &raw, &p.Execution, &ranAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &p.Receipt); err != nil {
			return nil, fmt.Errorf("dca: receipt of claim %d, execution %d: %w", p.ClaimID, p.ExecID, err)
		}
		if at, err := time.Parse(time.RFC3339, ranAt); err == nil && s.clock().Sub(at) >= receiptLateAfter {
			p.Late = at
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ClearReceipt records that a receipt was sent.
func (s *Store) ClearReceipt(ctx context.Context, r PendingReceipt) error {
	table, id := "dca_claims", r.ClaimID
	if id == 0 {
		table, id = "dca_executions", r.ExecID
	}
	_, err := s.db.ExecContext(ctx, `UPDATE `+table+` SET receipt = '' WHERE id = ?`, id)
	return err
}

// keepReceipt stores the receipt of a run that took no claim on its execution row.
func keepReceipt(ctx context.Context, tx *sql.Tx, execID int64, receipt *Receipt) error {
	b, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("dca: receipt of execution %d: %w", execID, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE dca_executions SET receipt = ? WHERE id = ?`, string(b), execID); err != nil {
		return fmt.Errorf("dca: receipt of execution %d: %w", execID, err)
	}
	return nil
}

// keepClaim marks an open claim used, with the receipt still to be sent, if any.
func keepClaim(ctx context.Context, tx *sql.Tx, planID, claimID int64, receipt *Receipt) error {
	raw := ""
	if receipt != nil {
		b, err := json.Marshal(receipt)
		if err != nil {
			return fmt.Errorf("dca: keep claim %d: %w", claimID, err)
		}
		raw = string(b)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE dca_claims SET state = 'used', receipt = ? WHERE id = ? AND plan_id = ? AND state = 'open'`,
		raw, claimID, planID); err != nil {
		return fmt.Errorf("dca: keep claim %d: %w", claimID, err)
	}
	_, err := tx.ExecContext(ctx, `UPDATE dca_plans SET fail_streak = 0 WHERE id = ?`, planID)
	return err
}

// releaseClaim gives an open claim back. A plan that claim alone turned off is
// turned on again. failure, when not empty, counts one refused order; the last
// allowed one turns the plan off and reports true.
func releaseClaim(ctx context.Context, tx *sql.Tx, planID, claimID int64, failure string) (bool, error) {
	res, err := tx.ExecContext(ctx,
		`UPDATE dca_claims SET state = 'released' WHERE id = ? AND plan_id = ? AND state = 'open'`, claimID, planID)
	if err != nil {
		return false, fmt.Errorf("dca: release claim %d: %w", claimID, err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE dca_plans SET enabled = 1, off_by_cap = 0 WHERE id = ? AND off_by_cap = 1`, planID); err != nil {
		return false, fmt.Errorf("dca: release claim %d: %w", claimID, err)
	}
	if failure == "" {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE dca_plans SET fail_streak = fail_streak + 1 WHERE id = ?`, planID); err != nil {
		return false, err
	}
	res, err = tx.ExecContext(ctx,
		`UPDATE dca_plans SET enabled = 0, off_notice = ? WHERE id = ? AND fail_streak >= ?`,
		failure, planID, FailedAttemptsLimit)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ResetTurnOff is for the owner switching a plan on or off: their choice replaces
// whatever the cap or the failures had decided.
func (s *Store) ResetTurnOff(ctx context.Context, planID int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE dca_plans SET off_by_cap = 0, fail_streak = 0, off_notice = '' WHERE id = ?`, planID)
	return err
}

// ClearOffNotice records that the owner was told why the plan turned off.
func (s *Store) ClearOffNotice(ctx context.Context, planID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE dca_plans SET off_notice = '' WHERE id = ?`, planID)
	return err
}

// BarClaimed reports whether the plan already acted on the bar opening at barMS
// or on a later one.
func (s *Store) BarClaimed(ctx context.Context, planID, barMS int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM dca_claims WHERE plan_id = ? AND bar_ms >= ?`, planID, barMS).Scan(&n)
	return n > 0, err
}

// UnfinishedClaims returns the open claims too old to belong to a running run.
// With untoldOnly, those the owner has not been told about.
func (s *Store) UnfinishedClaims(ctx context.Context, planID int64, untoldOnly bool) ([]int64, error) {
	query := `SELECT id FROM dca_claims WHERE plan_id = ? AND state = 'open' AND claimed_ms <= ?`
	if untoldOnly {
		query += ` AND told = 0`
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY id`, planID, s.clock().Add(-ClaimStaleAfter).UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// MarkClaimTold records that the owner was told a run did not finish.
func (s *Store) MarkClaimTold(ctx context.Context, claimID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE dca_claims SET told = 1 WHERE id = ?`, claimID)
	return err
}

// PriorExecutions counts the runs on record that placed, or may have placed, an
// order: what a cap added to an existing plan starts from.
func (s *Store) PriorExecutions(ctx context.Context, planID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM dca_executions WHERE plan_id = ? AND status IN ('completed', 'pending', 'unknown')`,
		planID).Scan(&n)
	return n, err
}

// seedClaims gives a plan that is getting its first cap one used claim for each
// prior execution, unless it already holds claims.
func seedClaims(ctx context.Context, tx *sql.Tx, planID, nowMS int64) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO dca_claims (plan_id, claimed_ms, state)
		 SELECT plan_id, ?, 'used' FROM dca_executions
		 WHERE plan_id = ? AND status IN ('completed', 'pending', 'unknown')
		   AND NOT EXISTS (SELECT 1 FROM dca_claims WHERE plan_id = ?)`,
		nowMS, planID, planID)
	if err != nil {
		return fmt.Errorf("dca: count the prior executions of plan %d: %w", planID, err)
	}
	return nil
}

// OwedMessages counts what only the plan's job can still tell the owner: open
// claims, of any age, they have not been told about, and receipts not yet sent.
// While there is one the job must keep ticking.
func (s *Store) OwedMessages(ctx context.Context, planID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM dca_claims WHERE plan_id = ? AND ((state = 'open' AND told = 0) OR receipt <> ''))
		      + (SELECT COUNT(*) FROM dca_executions WHERE plan_id = ? AND receipt <> '')`,
		planID, planID).Scan(&n)
	return n, err
}

// LastKeptClaim is the newest of the plan's claims that was not given back, 0 for
// none. A run after which it is the same has placed no order.
func (s *Store) LastKeptClaim(ctx context.Context, planID int64) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM dca_claims WHERE plan_id = ? AND state <> 'released'`, planID).Scan(&id)
	return id, err
}
