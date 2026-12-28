// Package cognition schedules every LLM turn in one place: user messages
// first, protective explanations next, then the owner's scheduled jobs, then
// background composition and reflection on what is left within a daily token
// budget, every turn under a deadline, and the turns of one session never
// interleaved.
//
// This package only schedules. It does not build a turn, route a message or
// decide what a job says; callers wrap their work in a Job and Submit it. With
// proactive.cognition.enabled=false nothing constructs a Scheduler.
//
// Dependency rule: this package imports only pkg/proactive, pkg/config,
// pkg/sqlitex and pkg/logger.
package cognition

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// Priority orders jobs: a lower value runs first. It lives only in memory (the
// queues are slices indexed by it; nothing persists it), so the order below can
// change without a migration.
//
// The agent loop's entry points (pkg/agent/cognition.go) map onto it as:
//
//	user message, CLI turn                  PriUser              unbudgeted
//	protective explanation                  PriProtective        (no producer yet)
//	system follow-up (approval, subagent)   PriApprovalFollowUp  unbudgeted
//	cron agent turn (cron_legacy, incl.     PriScheduled         unbudgeted
//	  the owner's scheduled dca: buys)
//	proactive composition                   PriProactive         budgeted
//	nightly reflection, news parse          PriReflection        budgeted
//	legacy heartbeat tick                   PriLegacy            budgeted
//
// A scheduled job is something the owner set up and expects on time, so it runs
// before the assistant's own background work; the heartbeat is that background
// work and stays last.
type Priority int

const (
	PriUser Priority = iota
	PriProtective
	PriApprovalFollowUp
	PriScheduled
	PriProactive
	PriReflection
	PriLegacy
)

const numPriorities = int(PriLegacy) + 1

var priorityNames = [numPriorities]string{
	"user", "protective", "approval_followup", "scheduled", "proactive", "reflection", "legacy",
}

// String names the priority for logs and Stats.
func (p Priority) String() string {
	if p < 0 || int(p) >= numPriorities {
		return fmt.Sprintf("priority(%d)", int(p))
	}
	return priorityNames[p]
}

// Fallback reasons passed to Job.Fallback.
const (
	ReasonBudgetExhausted = "budget_exhausted"
	ReasonDeadline        = "deadline"
)

const (
	userDeadline       = 10 * time.Minute
	reflectionDeadline = 3 * time.Minute
	defaultDeadline    = 60 * time.Second
	// fallbackTimeout bounds a Fallback, which runs on a fresh context so a
	// spent deadline does not cancel the template delivery it exists for.
	fallbackTimeout = 30 * time.Second
	// stopGrace bounds how long Run waits for cancelled jobs after it is told
	// to stop.
	stopGrace = 5 * time.Second
	// maxQueued bounds the queue on a small device. A user job is never
	// refused for it.
	maxQueued = 512
)

// Errors a caller can test with errors.Is.
var (
	// ErrStopped is returned by Submit once Run has returned, and is the Result
	// error of jobs dropped or cancelled when it does.
	ErrStopped = errors.New("cognition: scheduler stopped")
	// ErrCancelled marks a job dropped or cancelled by CancelAll.
	ErrCancelled = errors.New("cognition: cancelled")
	// ErrBudgetExhausted is the Result error of an over-budget job that has no
	// Fallback.
	ErrBudgetExhausted = errors.New("cognition: budget exhausted")
	// ErrDeadline is the Result error of a job that overran its deadline and
	// has no Fallback.
	ErrDeadline = errors.New("cognition: deadline exceeded")
	// ErrQueueFull is returned by Submit when maxQueued jobs already wait.
	ErrQueueFull = errors.New("cognition: queue full")
	// ErrQueueWait is the Result error of a job dropped unrun because it waited
	// longer than its MaxQueueWait. Its Fallback does not run.
	ErrQueueWait = fmt.Errorf("cognition: waited too long for a worker: %w", proactive.ErrModelBusy)
	// ErrYielded is what a job's Run returns when it stood down at a safe point
	// because ShouldYield said a job it yields to was waiting. It is not a failure:
	// the work was not done and is for the caller to try again.
	ErrYielded = errors.New("cognition: yielded to a waiting job")
)

// Usage is what one job spent.
type Usage struct {
	InputTokens  int
	OutputTokens int
	Model        string
	Duration     time.Duration
}

// Job is one unit of LLM work.
type Job struct {
	ID   string // empty = generated
	Kind proactive.TurnKind
	// Priority orders the job; within a priority the order is submission order.
	Priority Priority
	// SessionKey serialises jobs: a session's next job starts only after its
	// previous one finished. Empty = no session, never held back by another job.
	SessionKey string
	// Deadline bounds Run. Zero = by Kind: user 10m, reflection 3m, others 60s.
	Deadline time.Duration
	// Budgeted jobs count against WakesPerHour and TokensPerDay.
	Budgeted bool
	// Optional marks a Budgeted job whose caller has something complete to fall back on: it
	// leaves the last part of each budget to the jobs that are not (see budgetStore.check),
	// and no job yields to it (YieldTo).
	Optional bool
	// Run does the work and reports what it spent. Its ctx carries the values
	// of the Submit ctx and is cancelled by the deadline, by CancelAll, by the
	// scheduler stopping and by the Submit ctx.
	Run func(ctx context.Context) (Usage, error)
	// MaxQueueWait, when positive, bounds how long the job may wait to start. A job
	// still queued after it is dropped unrun with ErrQueueWait, and the time spent
	// waiting is not part of Deadline, which starts when Run does. Zero = no bound
	// (the Submit ctx still ends the wait).
	MaxQueueWait time.Duration
	// YieldTo lists turn kinds this job gives way to: while it runs, ShouldYield on
	// its ctx reports true once a job of one of these kinds is queued. The job
	// decides where it is safe to stand down (between two model calls, never in the
	// middle of one); the scheduler never interrupts a running job. Priority is not
	// consulted: it is how a job at the same priority as the one waiting (the
	// heartbeat sweep and the composer) lets the waiting one in.
	YieldTo []proactive.TurnKind
	// Fallback runs instead of Run when the job is over budget
	// (ReasonBudgetExhausted) and after Run overran its deadline
	// (ReasonDeadline), on a fresh short context. It never runs for a job
	// cancelled by CancelAll or by the scheduler stopping. May be nil.
	Fallback func(ctx context.Context, reason string) error
}

// Result is the outcome of a Submit-ted job; exactly one is sent.
type Result struct {
	Usage Usage
	// Err is nil on success, and also when a Fallback ran and succeeded. Look at
	// Fallback to tell the two apart.
	Err error
	// Fallback reports that the job's Fallback ran instead of (or after) Run.
	Fallback bool
}

// Clock is the time source; it is satisfied by perception.Clock.
type Clock interface{ Now() time.Time }

type realClock struct{}

//simclock:wall the wall clock itself
func (realClock) Now() time.Time { return time.Now() }

// item is a Job in the scheduler. ctx, base and cancel are set while it runs.
type item struct {
	job    Job
	submit context.Context // the Submit ctx
	res    chan Result
	// base is the job's ctx before its deadline; it is what CancelAll and a
	// stopping scheduler cancel, with a cause.
	base   context.Context
	cancel context.CancelCauseFunc
	// stopWait and endWait end the MaxQueueWait timer; nil without one. Both are
	// safe to call more than once and from any goroutine.
	stopWait func() bool
	endWait  context.CancelFunc
}

// ReserveForNotices keeps a share of the budget for the jobs that write notices
// (proactive.TurnProactive), so that heartbeats cannot use up the day before the first
// one; see budgetStore.check. Call it before Run, and only when notices are written by a
// model at all: the share is nobody else's.
func (s *Scheduler) ReserveForNotices() {
	s.budget.mu.Lock()
	s.budget.reserveNotices = true
	s.budget.mu.Unlock()
}

type lendKey struct{}

// Lend runs wait with the worker of ctx's job lent to the queue, so that an idle job does
// not keep others from running. It returns once wait has returned and the job the borrower
// was running has ended, so no more jobs run at once than before. Outside the scheduler it
// only runs wait. A job calls it between two model calls, from its own goroutine.
func Lend(ctx context.Context, wait func() error) error {
	lend, _ := ctx.Value(lendKey{}).(func(func() error) error)
	if lend == nil {
		return wait()
	}
	return lend(wait)
}

func (s *Scheduler) lend(wait func() error) error {
	back, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-back:
				return
			default:
			}
			it, wake, stop := s.next()
			switch {
			case stop:
				return
			case it != nil:
				s.execute(it)
			default:
				select {
				case <-wake:
				case <-back:
					return
				}
			}
		}
	}()
	defer func() {
		close(back)
		<-ended
	}()
	return wait()
}

type yieldKey struct{}

// ShouldYield reports whether ctx belongs to a running job that named kinds in
// YieldTo and a job of one of them is now waiting. The job calls it at a point
// where it can stand down without losing anything (between two model calls), and
// returns ErrYielded. It is false for any other ctx, so a caller outside the
// scheduler pays nothing.
func ShouldYield(ctx context.Context) bool {
	f, _ := ctx.Value(yieldKey{}).(func() bool)
	return f != nil && f()
}

// Scheduler runs Jobs on MaxConcurrentLLM workers. Construct it with New, start
// it with Run, and feed it with Submit.
type Scheduler struct {
	cfg     config.CognitionConfig
	workers int
	clock   Clock
	zone    func() *time.Location
	budget  *budgetStore

	mu sync.Mutex
	// queues[p] holds the waiting jobs of priority p in submission order.
	queues [numPriorities][]*item
	queued int
	// busy is the set of sessions with a running job.
	busy map[string]bool
	// running holds the picked, unfinished jobs, so CancelAll and stopping can
	// cancel them.
	running map[*item]struct{}
	// budgetedRunning counts running Budgeted jobs; at most one runs at a time
	// so that the budget check is never racing another job's usage, which is
	// what bounds the overshoot to one job.
	budgetedRunning int
	// wake is closed and replaced whenever the queue or the running set changes.
	wake    chan struct{}
	started bool
	stopped bool
	seq     uint64
}

// New builds a Scheduler and migrates its table in db (the shared proactive.db).
// clock nil = wall clock; zone nil, or returning nil, = UTC.
func New(cfg config.CognitionConfig, db *sql.DB, clock Clock, zone func() *time.Location) (*Scheduler, error) {
	if clock == nil {
		clock = realClock{}
	}
	if zone == nil {
		zone = func() *time.Location { return time.UTC }
	}
	bs, err := newBudgetStore(context.Background(), db, cfg, clock, zone)
	if err != nil {
		return nil, err
	}
	workers := cfg.MaxConcurrentLLM
	if workers < 1 {
		workers = 1
	}
	return &Scheduler{
		cfg: cfg, workers: workers, clock: clock, zone: zone, budget: bs,
		busy:    map[string]bool{},
		running: map[*item]struct{}{},
		wake:    make(chan struct{}),
	}, nil
}

// Submit queues j. The returned channel receives exactly one Result and is then
// closed; it never blocks the scheduler, so a caller may ignore it. Jobs may be
// submitted before Run starts. After Run has returned Submit fails with
// ErrStopped.
func (s *Scheduler) Submit(ctx context.Context, j Job) (<-chan Result, error) {
	if j.Run == nil {
		return nil, errors.New("cognition: job has no Run")
	}
	if j.Priority < 0 || int(j.Priority) >= numPriorities {
		return nil, fmt.Errorf("cognition: invalid priority %d", int(j.Priority))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if j.ID == "" {
		j.ID = proactive.NewID()
	}
	it := &item{job: j, submit: ctx, res: make(chan Result, 1)}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil, ErrStopped
	}
	if s.queued >= maxQueued && j.Priority != PriUser {
		return nil, ErrQueueFull
	}
	if j.MaxQueueWait > 0 {
		// A wall-time bound on how long the machine may keep the job waiting, which
		// is a context deadline like every other timeout here. AfterFunc runs once,
		// on its own goroutine, and takes s.mu: next() takes the item under the same
		// lock and stops the timer first, so an item is either started or expired.
		wctx, wcancel := context.WithTimeout(context.Background(), j.MaxQueueWait)
		it.stopWait, it.endWait = context.AfterFunc(wctx, func() { s.expire(it) }), wcancel
	}
	s.queues[j.Priority] = append(s.queues[j.Priority], it)
	s.queued++
	s.broadcastLocked()
	return it.res, nil
}

// CancelAll cancels every running job and drops every queued job. A dropped or
// cancelled job's channel gets a Result whose Err wraps ErrCancelled; its
// Fallback does not run. Jobs submitted afterwards run normally.
func (s *Scheduler) CancelAll(reason string) {
	cause := fmt.Errorf("%w: %s", ErrCancelled, reason)
	s.mu.Lock()
	dropped := s.drainQueuesLocked()
	for it := range s.running {
		it.cancel(cause)
	}
	s.broadcastLocked()
	s.mu.Unlock()
	if len(dropped) > 0 {
		logger.InfoCF("cognition", "cancel all", map[string]any{"reason": reason, "dropped": len(dropped)})
	}
	for _, it := range dropped {
		it.finish(Result{Err: cause})
	}
}

// Run starts the workers and blocks until ctx is done. It then stops accepting
// work, gives queued jobs a cancellation Result, cancels running jobs and waits
// for them for at most stopGrace. It returns nil on a clean stop and an error
// if jobs were still running after the grace period (they are cancelled and
// finish on their own). Run may be called once.
func (s *Scheduler) Run(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("cognition: Run already called")
	}
	s.started = true
	s.mu.Unlock()

	var wg sync.WaitGroup
	for i := 0; i < s.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.worker(ctx)
		}()
	}

	<-ctx.Done()

	// A cause given to the cancellation of ctx reaches the jobs, so that they can tell why.
	stopErr := ErrStopped
	if cause := context.Cause(ctx); !errors.Is(cause, context.Canceled) {
		stopErr = fmt.Errorf("%w: %w", ErrStopped, cause)
	}

	s.mu.Lock()
	s.stopped = true
	dropped := s.drainQueuesLocked()
	for it := range s.running {
		it.cancel(stopErr)
	}
	s.broadcastLocked()
	s.mu.Unlock()
	for _, it := range dropped {
		it.finish(Result{Err: stopErr})
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	//simclock:wall a shutdown wait, bounded in wall time
	t := time.NewTimer(stopGrace)
	defer t.Stop()
	select {
	case <-done:
		return nil
	case <-t.C:
		s.mu.Lock()
		n := len(s.running)
		s.mu.Unlock()
		return fmt.Errorf("cognition: %d job(s) still running %s after stop", n, stopGrace)
	}
}

func (s *Scheduler) worker(ctx context.Context) {
	for {
		it, wake, stop := s.next()
		if stop {
			return
		}
		if it == nil {
			select {
			case <-wake:
			case <-ctx.Done():
				return
			}
			continue
		}
		s.execute(it)
	}
}

// next picks the first runnable job: lowest priority value first, submission
// order within it, skipping a job whose session is busy and a Budgeted job
// while another Budgeted job runs. It marks the pick running under the lock.
func (s *Scheduler) next() (it *item, wake <-chan struct{}, stop bool) {
	var dropped []*item
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil, nil, true
	}
	for p := range s.queues {
		for i := 0; i < len(s.queues[p]); i++ {
			c := s.queues[p][i]
			if err := c.submit.Err(); err != nil { // the submitter gave up
				s.queues[p] = slices.Delete(s.queues[p], i, i+1)
				s.queued--
				dropped = append(dropped, c)
				i--
				continue
			}
			if k := c.job.SessionKey; k != "" && s.busy[k] {
				continue
			}
			if c.job.Budgeted && s.budgetedRunning > 0 {
				continue
			}
			s.queues[p] = slices.Delete(s.queues[p], i, i+1)
			s.queued--
			c.releaseWait()
			if k := c.job.SessionKey; k != "" {
				s.busy[k] = true
			}
			if c.job.Budgeted {
				s.budgetedRunning++
			}
			it = c
			break
		}
		if it != nil {
			break
		}
	}
	if it != nil {
		it.base, it.cancel = context.WithCancelCause(it.submit)
		s.running[it] = struct{}{}
	}
	wake = s.wake
	s.mu.Unlock()
	for _, d := range dropped {
		d.finish(Result{Err: context.Cause(d.submit)})
	}
	return it, wake, false
}

// execute runs one picked job to completion and releases its session.
func (s *Scheduler) execute(it *item) {
	res := s.runItem(it)
	it.cancel(nil)
	it.finish(res)

	s.mu.Lock()
	delete(s.running, it)
	if k := it.job.SessionKey; k != "" {
		delete(s.busy, k)
	}
	if it.job.Budgeted {
		s.budgetedRunning--
	}
	s.broadcastLocked()
	s.mu.Unlock()
}

func (s *Scheduler) runItem(it *item) Result {
	j := it.job
	var day string
	if j.Budgeted {
		var reason string
		day, reason = s.budget.check(it.base, j.Kind, j.Optional)
		if reason != "" {
			return s.fallback(it, reason, ErrBudgetExhausted)
		}
	}
	if err := it.base.Err(); err != nil { // cancelled while waiting for its turn
		return Result{Err: cancelErr(it, err)}
	}

	ctx, cancel := context.WithTimeout(it.base, s.deadline(j))
	defer cancel()
	if len(j.YieldTo) > 0 {
		ctx = context.WithValue(ctx, yieldKey{}, func() bool { return s.waitingKind(it, j.YieldTo) })
	}
	ctx = context.WithValue(ctx, lendKey{}, s.lend)
	start := s.clock.Now()
	usage, err := safe(func() (Usage, error) { return j.Run(ctx) })
	if usage.Duration <= 0 {
		usage.Duration = s.clock.Now().Sub(start)
	}
	if j.Budgeted {
		s.budget.add(day, j.Kind, usage)
	}
	if err != nil && it.base.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		res := s.fallback(it, ReasonDeadline, ErrDeadline)
		res.Usage = usage
		return res
	}
	if err != nil && it.base.Err() != nil {
		err = cancelErr(it, err)
	}
	return Result{Usage: usage, Err: err}
}

// fallback runs the job's Fallback for reason on a fresh short context, unless
// the job has been cancelled.
func (s *Scheduler) fallback(it *item, reason string, sentinel error) Result {
	if err := it.base.Err(); err != nil {
		return Result{Err: cancelErr(it, err)}
	}
	fb := it.job.Fallback
	if fb == nil {
		return Result{Err: sentinel}
	}
	ctx, cancel := context.WithTimeout(it.base, fallbackTimeout)
	defer cancel()
	_, err := safe(func() (Usage, error) { return Usage{}, fb(ctx, reason) })
	if err != nil {
		err = errors.Join(sentinel, err)
	}
	return Result{Err: err, Fallback: true}
}

// cancelErr is the Result error of a cancelled job: the cause (ErrCancelled or
// ErrStopped) with the job's own error underneath.
func cancelErr(it *item, err error) error {
	cause := context.Cause(it.base)
	if cause == nil || errors.Is(err, cause) {
		return err
	}
	return fmt.Errorf("%w (job: %w)", cause, err)
}

func (s *Scheduler) deadline(j Job) time.Duration {
	switch {
	case j.Deadline > 0:
		return j.Deadline
	case j.Kind == proactive.TurnUser:
		return userDeadline
	case j.Kind == proactive.TurnReflection:
		return reflectionDeadline
	}
	return defaultDeadline
}

// safe calls f, turning a panic into an error so the worker survives.
func safe(f func() (Usage, error)) (u Usage, err error) {
	defer func() {
		if r := recover(); r != nil {
			u, err = Usage{}, fmt.Errorf("cognition: job panicked: %v", r)
			logger.ErrorCF("cognition", "job panicked", map[string]any{"panic": fmt.Sprint(r)})
		}
	}()
	return f()
}

// releaseWait ends the MaxQueueWait timer of a job that has left the queue.
func (it *item) releaseWait() {
	if it.stopWait != nil {
		it.stopWait()
		it.endWait()
	}
}

// expire drops it unrun if it is still queued. It runs when MaxQueueWait ends.
func (s *Scheduler) expire(it *item) {
	s.mu.Lock()
	found := false
	for p := range s.queues {
		if i := slices.Index(s.queues[p], it); i >= 0 {
			s.queues[p] = slices.Delete(s.queues[p], i, i+1)
			s.queued--
			found = true
			break
		}
	}
	if found {
		s.broadcastLocked()
	}
	s.mu.Unlock()
	if !found {
		return
	}
	logger.InfoCF("cognition", "job dropped: it waited too long for a worker", map[string]any{
		"kind": string(it.job.Kind), "priority": it.job.Priority.String(), "max_wait": it.job.MaxQueueWait.String(),
	})
	it.finish(Result{Err: fmt.Errorf("%w (%s)", ErrQueueWait, it.job.MaxQueueWait)})
}

// waitingKind reports whether a job other than self, of one of kinds and not Optional, is
// queued and its submitter still waits for it.
func (s *Scheduler) waitingKind(self *item, kinds []proactive.TurnKind) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for p := range s.queues {
		for _, c := range s.queues[p] {
			if c != self && !c.job.Optional && slices.Contains(kinds, c.job.Kind) && c.submit.Err() == nil {
				return true
			}
		}
	}
	return false
}

func (it *item) finish(r Result) {
	it.releaseWait()
	it.res <- r // buffered 1, written once
	close(it.res)
}

func (s *Scheduler) drainQueuesLocked() []*item {
	var out []*item
	for p := range s.queues {
		out = append(out, s.queues[p]...)
		s.queues[p] = nil
	}
	s.queued = 0
	return out
}

func (s *Scheduler) broadcastLocked() {
	close(s.wake)
	s.wake = make(chan struct{})
}

// Pending is how many jobs are queued or running. It takes the lock only, so it
// is cheap enough to poll (Stats reads the database).
func (s *Scheduler) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queued + len(s.running)
}

// Stats is a point-in-time view of the scheduler. It holds no secrets.
type Stats struct {
	Workers int
	Running int
	// Queued is the queue depth by priority name.
	Queued map[string]int
	// Day is the owner-local day the budget figures are for.
	Day           string
	WakesLastHour int
	// Budget is the usage so far today by turn kind; it covers Budgeted jobs.
	Budget       map[string]BudgetUse
	TokensPerDay int
	WakesPerHour int
}

// Stats returns the current queue depth, running count and budget use.
func (s *Scheduler) Stats() Stats {
	st := Stats{
		Workers: s.workers, Queued: map[string]int{},
		TokensPerDay: s.cfg.TokensPerDay, WakesPerHour: s.cfg.WakesPerHour,
	}
	s.mu.Lock()
	st.Running = len(s.running)
	for p := range s.queues {
		st.Queued[Priority(p).String()] = len(s.queues[p])
	}
	s.mu.Unlock()
	st.Day, st.WakesLastHour, st.Budget = s.budget.snapshot()
	return st
}
