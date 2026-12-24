package cognition

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex"
)

const (
	dayLayout    = "2006-01-02"
	accountLimit = 5 * time.Second
)

var migrations = []sqlitex.Migration{{
	Component: "cognition",
	Version:   1,
	SQL: `CREATE TABLE cognition_usage (
	day           TEXT    NOT NULL,
	kind          TEXT    NOT NULL,
	wakes         INTEGER NOT NULL DEFAULT 0,
	input_tokens  INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (day, kind)
)`,
}}

// BudgetUse is what the Budgeted jobs of one kind spent on one day.
type BudgetUse struct {
	Wakes        int
	InputTokens  int
	OutputTokens int
	// Skipped is how many were not run because the budget had nothing left for them.
	Skipped int
}

// SkippedKind is the kind under which cognition_usage counts the jobs of kind that the
// budget refused.
func SkippedKind(kind proactive.TurnKind) string { return string(kind) + skippedSuffix }

// budgetStore enforces WakesPerHour and TokensPerDay over every Budgeted kind
// together. The token total is persisted per (day, kind), so it survives a
// restart; the rolling hour of wakes is kept in memory and starts empty after a
// restart. A limit of 0 (or less) allows no budgeted work at all: the owner who
// sets it is asking for no background model spend, and reading it as "unlimited"
// would fail open on cost.
type budgetStore struct {
	db    *sql.DB
	cfg   config.CognitionConfig
	clock Clock
	zone  func() *time.Location

	mu sync.Mutex
	// reserveNotices keeps a share of the budget for notices; see check.
	reserveNotices bool
	wakes          []wake            // the wakes of the last hour
	logged         map[string]string // kind -> day the exhaustion was last logged
}

// wake is one budgeted job that ran.
type wake struct {
	at     time.Time
	notice bool // of kind TurnProactive
}

// skippedSuffix marks the row of cognition_usage that counts, in wakes, the jobs of a kind
// the budget refused on a day. It is a kind of its own and not a column, so that an older
// binary can still open the table.
const skippedSuffix = ":skipped"

func newBudgetStore(ctx context.Context, db *sql.DB, cfg config.CognitionConfig, clock Clock,
	zone func() *time.Location,
) (*budgetStore, error) {
	if db == nil {
		return nil, errors.New("cognition: nil database")
	}
	if err := sqlitex.Migrate(ctx, db, migrations...); err != nil {
		return nil, fmt.Errorf("cognition: migrate: %w", err)
	}
	return &budgetStore{db: db, cfg: cfg, clock: clock, zone: zone, logged: map[string]string{}}, nil
}

// dayKey is the owner-local calendar day of t.
func (b *budgetStore) dayKey(t time.Time) string {
	loc := b.zone()
	if loc == nil {
		loc = time.UTC
	}
	return t.In(loc).Format(dayLayout)
}

// Who gives way when the budget runs short. The budget is one, and jobs of very different
// sizes spend it: a heartbeat costs ten to twenty times what the words of a notice do, so
// left to themselves a few heartbeats would leave every later notice of the day without any.
// The order, from the first to give way:
//
//   - heartbeats, news and the reflection. While notices are reserved for (reserveNotices)
//     they leave a third of the hour's wakes and a quarter of the day's tokens to them, less
//     what notices have used of that; and since a job's cost is known only afterwards, one is
//     not started when a job of its kind usually costs more than is left to it. The first job
//     of a day always starts, whatever its kind usually costs.
//   - the words of an ordinary notice (Optional): the message goes out from its template
//     without them. They leave a sixth of the wakes and a tenth of the tokens.
//   - the explanation of an escalated notice, which may use all there is.
//
// Nothing here can hold up a protective Critical: it is sent without a model.
const (
	noticeWakes, noticeTokens   = 3, 4  // a third and a quarter
	explainWakes, explainTokens = 6, 10 // a sixth and a tenth
)

// check decides whether a Budgeted job of kind may run now. On success it
// records the wake and returns the day to charge the job to; otherwise it
// returns the Fallback reason. It fails closed: a budget that cannot be read is
// treated as spent.
func (b *budgetStore) check(ctx context.Context, kind proactive.TurnKind, optional bool) (day, reason string) {
	now := b.clock.Now()
	day = b.dayKey(now)

	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked(now)
	refuse := func(limit string) (string, string) {
		b.logExhaustedLocked(kind, day, limit)
		b.addSkip(day, kind)
		return day, ReasonBudgetExhausted
	}
	wakes, limit := max(b.cfg.WakesPerHour, 0), max(b.cfg.TokensPerDay, 0)
	if limit == 0 {
		return refuse("tokens_per_day")
	}
	use, err := b.dayUse(ctx, day)
	if err != nil {
		if ctx.Err() == nil { // else cancelled mid-check: the caller reports that
			logger.WarnCF("cognition", "budget unreadable, treating as exhausted",
				map[string]any{"kind": string(kind), "error": err.Error()})
		}
		return day, ReasonBudgetExhausted
	}
	used, next := 0, 0
	for _, u := range use {
		used += u.InputTokens + u.OutputTokens
	}
	switch {
	case optional:
		wakes, limit = wakes-wakes/explainWakes, limit-limit/explainTokens
	case b.reserveNotices && kind != proactive.TurnProactive:
		noticed := 0
		for _, w := range b.wakes {
			if w.notice {
				noticed++
			}
		}
		n := use[string(proactive.TurnProactive)]
		wakes -= max(wakes/noticeWakes-noticed, 0)
		limit -= max(limit/noticeTokens-n.InputTokens-n.OutputTokens, 0)
		if used > 0 {
			next = b.usualCost(ctx, kind)
		}
	}
	if len(b.wakes) >= wakes {
		return refuse("wakes_per_hour")
	}
	if used >= limit || used+next > limit {
		return refuse("tokens_per_day")
	}
	b.wakes = append(b.wakes, wake{now, kind == proactive.TurnProactive})
	return day, ""
}

func (b *budgetStore) pruneLocked(now time.Time) {
	cut := now.Add(-time.Hour)
	i := 0
	for i < len(b.wakes) && !b.wakes[i].at.After(cut) {
		i++
	}
	b.wakes = b.wakes[i:]
}

// logExhaustedLocked logs budget_exhausted once per day per kind.
func (b *budgetStore) logExhaustedLocked(kind proactive.TurnKind, day, limit string) {
	if b.logged[string(kind)] == day {
		return
	}
	b.logged[string(kind)] = day
	logger.InfoCF("cognition", ReasonBudgetExhausted,
		map[string]any{"kind": string(kind), "day": day, "limit": limit})
}

// usualCost is what a job of kind cost on average on the last day one ran; 0 when none has,
// or it cannot be read.
func (b *budgetStore) usualCost(ctx context.Context, kind proactive.TurnKind) int {
	var n int
	if err := b.db.QueryRowContext(ctx,
		`SELECT (input_tokens + output_tokens) / wakes FROM cognition_usage WHERE kind = ? AND wakes > 0 ORDER BY day DESC LIMIT 1`,
		string(kind)).Scan(&n); err != nil {
		return 0
	}
	return n
}

// dayUse is what each kind spent on day.
func (b *budgetStore) dayUse(ctx context.Context, day string) (map[string]BudgetUse, error) {
	rows, err := b.db.QueryContext(ctx,
		`SELECT kind, wakes, input_tokens, output_tokens FROM cognition_usage WHERE day = ?`, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	use := map[string]BudgetUse{}
	for rows.Next() {
		var kind string
		var u BudgetUse
		if err := rows.Scan(&kind, &u.Wakes, &u.InputTokens, &u.OutputTokens); err != nil {
			return nil, err
		}
		if of, ok := strings.CutSuffix(kind, skippedSuffix); ok {
			v := use[of]
			v.Skipped = u.Wakes
			use[of] = v
			continue
		}
		u.Skipped = use[kind].Skipped
		use[kind] = u
	}
	return use, rows.Err()
}

// addSkip counts one job of kind the budget refused on day.
func (b *budgetStore) addSkip(day string, kind proactive.TurnKind) {
	b.add(day, kind+skippedSuffix, Usage{})
}

// add charges one finished job to (day, kind). It must survive a cancelled
// job context: the tokens were spent either way.
func (b *budgetStore) add(day string, kind proactive.TurnKind, u Usage) {
	ctx, cancel := context.WithTimeout(context.Background(), accountLimit)
	defer cancel()
	_, err := b.db.ExecContext(ctx,
		`INSERT INTO cognition_usage (day, kind, wakes, input_tokens, output_tokens) VALUES (?, ?, 1, ?, ?)
		 ON CONFLICT (day, kind) DO UPDATE SET
		   wakes = wakes + 1,
		   input_tokens = input_tokens + excluded.input_tokens,
		   output_tokens = output_tokens + excluded.output_tokens`,
		day, string(kind), max(u.InputTokens, 0), max(u.OutputTokens, 0))
	if err != nil {
		logger.WarnCF("cognition", "recording usage failed",
			map[string]any{"kind": string(kind), "day": day, "error": err.Error()})
	}
}

// snapshot reports today's day, the wakes of the last hour and today's use by
// kind.
func (b *budgetStore) snapshot() (day string, wakes int, use map[string]BudgetUse) {
	now := b.clock.Now()
	day = b.dayKey(now)
	use = map[string]BudgetUse{}

	b.mu.Lock()
	b.pruneLocked(now)
	wakes = len(b.wakes)
	b.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), accountLimit)
	defer cancel()
	got, err := b.dayUse(ctx, day)
	if err != nil {
		logger.DebugCF("cognition", "stats read failed", map[string]any{"error": err.Error()})
		return day, wakes, use
	}
	return day, wakes, got
}
