package attention

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// Which queued items are news the owner never needs. They are data_stale's: an
// outage nobody was told of and whose recovery has been decided since, whatever
// became of that decision, and the recovery of such an outage. An owner who was
// told of an outage (a delivered decision) is told that it ended. An outage with no
// recovery on record counts as still going on.

// onlyEnded reports whether no item needs telling.
func onlyEnded(ctx context.Context, tx *sql.Tx, items []Decision) (bool, error) {
	for _, it := range items {
		over, err := ended(ctx, tx, it)
		if err != nil || !over {
			return false, err
		}
	}
	return true, nil
}

func ended(ctx context.Context, tx *sql.Tx, it Decision) (bool, error) {
	key := it.Candidate.DedupKey
	since := it.At.UnixMilli()
	switch {
	case strings.HasPrefix(key, kindPrefixAccountsBack):
		told, err := toldOutage(ctx, tx, it, "", "")
		return !told, err
	case strings.HasPrefix(key, kindPrefixAccountsOut):
		return accountsBack(ctx, tx, stringList(it.Candidate.Evidence["accounts_out"]), since)
	}
	name, ev, ok := staleItem(it)
	if !ok {
		return false, nil
	}
	if !ev.bad {
		n := strings.TrimPrefix(key, kindPrefixStale+name+":ok")
		told, err := toldOutage(ctx, tx, it, kindPrefixStale+name+":stale"+n, key)
		return !told, err
	}
	n := strings.TrimPrefix(key, kindPrefixStale+name+":stale")
	return exists(ctx, tx, `SELECT 1 FROM attention_decisions WHERE dedup_key = ? AND at_ms >= ? LIMIT 1`,
		kindPrefixStale+name+":ok"+n, since)
}

// toldOutage reports whether the recovery it ends an outage the owner was told of
// and not yet told the end of: the source's own, when it has one (the delivered
// decision of key out, with no delivered one of key back since), or that of any
// account it says is back (named by a delivered notice, with no delivered recovery
// of that account since).
func toldOutage(ctx context.Context, tx *sql.Tx, it Decision, out, back string) (bool, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT dedup_key, candidate_json FROM attention_decisions
		  WHERE delivered = 1 AND substr(dedup_key, 1, ?) = ? AND at_ms <= ?
		  ORDER BY at_ms, id`,
		len(kindPrefixStale), kindPrefixStale, it.At.UnixMilli())
	if err != nil {
		return false, fmt.Errorf("attention: read told outages: %w", err)
	}
	defer rows.Close()
	source := false
	accounts := map[string]bool{} // told to be out, not yet told to be back
	for rows.Next() {
		var key, js string
		if err := rows.Scan(&key, &js); err != nil {
			return false, fmt.Errorf("attention: read told outages: %w", err)
		}
		switch key {
		case out:
			source = true
		case back:
			source = false
		}
		c, ok := decodeCandidate(js)
		if !ok {
			continue
		}
		for _, a := range stringList(c.Evidence["accounts_out"]) {
			accounts[a] = true
		}
		for _, a := range stringList(c.Evidence["accounts_back"]) {
			delete(accounts, a)
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("attention: read told outages: %w", err)
	}
	return source || slices.ContainsFunc(stringList(it.Candidate.Evidence["accounts_back"]),
		func(a string) bool { return accounts[a] }), nil
}

// accountsBack reports whether every one of the accounts has been said to be back
// since sinceMs.
func accountsBack(ctx context.Context, tx *sql.Tx, accounts []string, sinceMs int64) (bool, error) {
	if len(accounts) == 0 {
		return false, nil
	}
	// The account recoveries, and the portfolio's own "is back", which lists the
	// accounts that returned with it.
	const sourceBack = kindPrefixStale + "portfolio:ok"
	rows, err := tx.QueryContext(ctx,
		`SELECT candidate_json FROM attention_decisions
		  WHERE (substr(dedup_key, 1, ?) = ? OR substr(dedup_key, 1, ?) = ?) AND at_ms >= ?`,
		len(kindPrefixAccountsBack), kindPrefixAccountsBack, len(sourceBack), sourceBack, sinceMs)
	if err != nil {
		return false, fmt.Errorf("attention: read recoveries: %w", err)
	}
	defer rows.Close()
	var back []string
	for rows.Next() {
		var js string
		if err := rows.Scan(&js); err != nil {
			return false, fmt.Errorf("attention: read recoveries: %w", err)
		}
		if c, ok := decodeCandidate(js); ok {
			back = append(back, stringList(c.Evidence["accounts_back"])...)
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("attention: read recoveries: %w", err)
	}
	return !slices.ContainsFunc(accounts, func(a string) bool { return !slices.Contains(back, a) }), nil
}

// stringList reads a list of strings from evidence, as built or as decoded from JSON.
func stringList(v any) []string {
	switch l := v.(type) {
	case []string:
		return l
	case []any:
		out := make([]string, 0, len(l))
		for _, e := range l {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// closeEnded takes the items out of the queue as dropped: nobody was told, so no
// state is written and nothing counts them as delivered.
func closeEnded(ctx context.Context, tx *sql.Tx, items []Decision, at time.Time) error {
	for _, it := range items {
		if _, err := tx.ExecContext(ctx,
			`UPDATE attention_decisions SET disposition = ?, reason = ? WHERE id = ? AND delivered = 0`,
			string(proactive.DispDrop), ReasonEndedBeforeDigest, it.ID); err != nil {
			return fmt.Errorf("attention: close ended item: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE attention_digest_queue SET flushed_ms = ? WHERE decision_id = ? AND flushed_ms IS NULL`,
			at.UnixMilli(), it.ID); err != nil {
			return fmt.Errorf("attention: flush ended item: %w", err)
		}
	}
	return nil
}
