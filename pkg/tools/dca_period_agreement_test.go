package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/dca"
)

// Loosening when a capped plan may trade needs the owner's agreement; tightening
// it does not.
func TestOneShot_UpdateNeedsAgreementForWhenItTrades(t *testing.T) {
	limit := func(n int, period string) map[string]any {
		return map[string]any{"guardrails": map[string]any{"max_executions_per_period": float64(n), "period": period}}
	}
	cron := func(expr string) map[string]any { return map[string]any{"schedule": map[string]any{"cron": expr}} }
	for _, tc := range []struct {
		name   string
		max    int // the plan's limit before
		period string
		change map[string]any
		ask    bool
		says   string
	}{
		{"raised", 1, "day", limit(2, "day"), true, "at most 2 per day"},
		{"removed", 1, "day", limit(0, "day"), true, "Limit:      none per period any more"},
		{"shorter period", 1, "day", limit(1, "hour"), true, "at most 1 per hour"},
		{"longer period, bigger burst", 1, "day", limit(3, "week"), true, "at most 3 per week"},
		{"shorter period, more in all", 5, "week", limit(1, "day"), true, "at most 1 per day"},
		{"lowered", 3, "day", limit(2, "day"), false, ""},
		{"longer period", 1, "day", limit(1, "week"), false, ""},
		{"shorter period, fewer in all", 100, "week", limit(1, "day"), false, ""},
		{"added", 0, "", limit(1, "day"), false, ""},
		{"same", 1, "day", limit(1, "day"), false, ""},
		{"another schedule", 0, "", cron("* * * * *"), true, "your schedule '* * * * *'"},
		{"the same schedule again", 0, "", cron(oneShot15m), false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOneShotFix(t, "oneshot-limit-"+strings.ReplaceAll(tc.name, " ", "-"))
			f.closedAt()
			id := f.confirmed(t, f.mock.id, 1)
			p := getDCAPlan(t, f.store, id)
			p.MaxExecPerPeriod, p.ExecPeriod = tc.max, tc.period
			if err := f.store.UpdatePlan(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			args := map[string]any{"plan_id": float64(id)}
			for k, v := range tc.change {
				args[k] = v
			}
			state := func(p *dca.Plan) [3]any { return [3]any{p.MaxExecPerPeriod, p.ExecPeriod, p.FrequencyExpr} }
			before := state(getDCAPlan(t, f.store, id))
			res := f.update(args)
			asked := !res.IsError && strings.Contains(res.ForUser, "PREVIEW")
			if res.IsError || asked != tc.ask {
				t.Fatalf("asked = %v, want %v: %s", asked, tc.ask, res.ForLLM)
			}
			if tc.ask && (state(getDCAPlan(t, f.store, id)) != before || !strings.Contains(res.ForUser, tc.says)) {
				t.Errorf("changed, or no %q in:\n%s", tc.says, res.ForUser)
			}
		})
	}
}

// A timezone moves the times of a schedule, at once or when the job is next made.
func TestOneShot_UpdateNeedsAgreementForAnotherTimezone(t *testing.T) {
	f := newOneShotFix(t, "oneshot-zone")
	f.closedAt()
	args := oneShotArgs("oneshot-zone", 1)
	args["schedule"] = map[string]any{"cron": "0 9 * * *"}
	f.create(t, args)
	args["confirm"] = true
	f.create(t, args)
	plans, _ := f.store.ListPlans(context.Background(), dca.QueryFilter{})
	if len(plans) != 1 {
		t.Fatalf("plans = %d", len(plans))
	}
	res := f.update(map[string]any{"plan_id": float64(plans[0].ID), "schedule": map[string]any{"timezone": "Asia/Bangkok"}})
	if p := getDCAPlan(t, f.store, plans[0].ID); res.IsError || !strings.Contains(res.ForUser, "PREVIEW") || p.Timezone != "UTC" {
		t.Errorf("timezone %q: %s", p.Timezone, res.ForLLM)
	}
}

// The per-period limit of a capped plan with no condition is loosened by agreement too.
func TestOneShot_UpdateNeedsAgreementForALimitWithoutATrigger(t *testing.T) {
	f := newOneShotFix(t, "oneshot-plain")
	f.closedAt()
	args := oneShotArgs("oneshot-plain", 3)
	delete(args, "trigger")
	args["schedule"] = map[string]any{"cron": "0 9 * * *"}
	args["guardrails"] = map[string]any{"max_total_executions": float64(3), "max_executions_per_period": float64(1), "period": "day"}
	if res := f.create(t, args); res.IsError {
		t.Fatal(res.ForLLM)
	}
	plans, _ := f.store.ListPlans(context.Background(), dca.QueryFilter{})
	if len(plans) != 1 {
		t.Fatalf("plans = %d", len(plans))
	}
	res := f.update(map[string]any{"plan_id": float64(plans[0].ID), "guardrails": map[string]any{"max_executions_per_period": float64(0)}})
	if p := getDCAPlan(t, f.store, plans[0].ID); res.IsError || !strings.Contains(res.ForUser, "none per period any more") || p.MaxExecPerPeriod != 1 {
		t.Errorf("limit %d: %s", p.MaxExecPerPeriod, res.ForLLM)
	}
}
