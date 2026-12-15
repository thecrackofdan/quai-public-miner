package main

import (
	"sync"
	"time"

	"github.com/dominant-strategies/go-quai/stratum"
)

type timingOperation int

const (
	timingPeerPrime timingOperation = iota
	timingPeerRegion
	timingPeerZone
	timingPacing
	timingExactRetrieval
	timingRangeRecovery
	timingOptionalPoll
	timingPendingSubscription
	timingObservationScreen
	timingOrder
	timingCoincidence
	timingSelection
	timingInstallation
	timingCheckpoint
	timingBackendReadWait
	timingBackendWriteWait
	timingWindowInstallWait
	timingPrune
	timingVerifiedAdmission
	timingFrontierInstalled
	timingOperations
)

var timingNames = [timingOperations]string{
	"peer_io_prime", "peer_io_region", "peer_io_zone", "request_pacing",
	"essential_exact_retrieval", "range_recovery", "optional_poll", "pending_subscription",
	"observation_screen", "order", "coincidence_verification", "coordinator_selection",
	"installation", "checkpoint", "backend_read_lock_wait", "backend_write_lock_wait",
	"window_install_lock_wait", "pruning", "verified_admission", "frontier_installed",
}

type fenceSnapshot struct {
	Sequence uint64 `json:"sequence"`
	TotalNS  int64  `json:"total_ns"`
	Open     bool   `json:"open"`
	OpenNS   int64  `json:"open_ns"`
	// Closed intervals in buckets <=1ms, <=10ms, <=100ms, <=1s, <=5s, and longer.
	ClosedBuckets [6]uint64 `json:"closed_buckets"`
}

type fenceTime struct {
	since time.Time
	fenceSnapshot
}

func (f *fenceTime) set(now time.Time, fenced bool) {
	switch {
	case fenced && f.since.IsZero():
		f.since = now
		f.Sequence++
	case !fenced && !f.since.IsZero():
		elapsed := now.Sub(f.since)
		f.TotalNS += elapsed.Nanoseconds()
		bucket := len(f.ClosedBuckets) - 1
		for i, limit := range [...]time.Duration{time.Millisecond, 10 * time.Millisecond, 100 * time.Millisecond, time.Second, 5 * time.Second} {
			if elapsed <= limit {
				bucket = i
				break
			}
		}
		f.ClosedBuckets[bucket]++
		f.since = time.Time{}
	}
}

func (f *fenceTime) age(now time.Time) time.Duration {
	if f.since.IsZero() {
		return 0
	}
	return now.Sub(f.since)
}

func (f *fenceTime) snapshot(now time.Time) fenceSnapshot {
	s := f.fenceSnapshot
	s.Open = !f.since.IsZero()
	s.OpenNS = f.age(now).Nanoseconds()
	s.TotalNS += s.OpenNS
	return s
}

type operationTiming struct {
	Count            uint64 `json:"count"`
	TotalNS          int64  `json:"total_ns"`
	LocalFencedNS    int64  `json:"local_fenced_ns"`
	IssuanceFencedNS int64  `json:"issuance_fenced_ns"`
}

type timingSpan struct {
	at              time.Time
	local, issuance int64
}

type requestRoute int

const (
	requestExact requestRoute = iota
	requestByHeight
	requestRange
	requestOther
	requestRoutes
)

type requestOutcome int

const (
	requestReply requestOutcome = iota
	requestEmpty
	requestTimeout
	requestCancelled
	requestError
	requestPacingDeadline
	requestPacingCancelled
	requestRejectedView
	requestFirstSource
	requestAlternateSource
	requestSourcesExhausted
	requestNoSources
	requestDispatched
	requestOutcomes
)

var requestRouteNames = [requestRoutes]string{"exact", "by_height", "range", "other"}
var requestOutcomeNames = [requestOutcomes]string{
	"decoded_reply", "empty_reply", "io_timeout", "io_cancelled", "io_error",
	"pre_dispatch_deadline", "pre_dispatch_cancelled", "rejected_view",
	"first_source_success", "alternate_source_success", "sources_exhausted",
	"no_sources", "dispatched",
}

func (t *frontierTiming) countRequest(route requestRoute, axis int, outcome requestOutcome) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.requests[route][axis][outcome]++
	t.mu.Unlock()
}

func (t *frontierTiming) countDuplicateObservation(pending bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if pending {
		t.duplicatePending++
	} else {
		t.duplicateVerified++
	}
	t.mu.Unlock()
}

func (t *frontierTiming) countPathRetry() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.sameIterationPathRetries++
	t.mu.Unlock()
}

type frontierTiming struct {
	mu                                  sync.Mutex
	clock                               func() time.Time // nil uses the process monotonic clock.
	active                              bool
	local                               fenceTime
	issuance                            fenceTime
	operations                          [timingOperations]operationTiming
	notifications                       [stratum.MiningNotifyOutcomes]uint64
	requests                            [requestRoutes][3][requestOutcomes]uint64
	duplicatePending, duplicateVerified uint64
	sameIterationPathRetries            uint64
}

func (t *frontierTiming) now() time.Time {
	if t.clock != nil {
		return t.clock()
	}
	return time.Now()
}

// State transitions run under the backend state lock. This diagnostic mutex
// never spans I/O or calls into the backend.
func (t *frontierTiming) activate(ready, localSettled bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.active = true
	now := t.now()
	t.local.set(now, !(ready || localSettled))
	t.issuance.set(now, !ready)
}

func (t *frontierTiming) transition(ready, localSettled bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active {
		now := t.now()
		t.local.set(now, !(ready || localSettled))
		t.issuance.set(now, !ready)
	}
}

func (t *frontierTiming) stop() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.local.set(now, false)
	t.issuance.set(now, false)
	t.active = false
}

func (t *frontierTiming) localFence() (uint64, time.Duration) {
	if t == nil {
		return 0, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.local.since.IsZero() {
		return 0, 0
	}
	return t.local.Sequence, t.local.age(t.now())
}

func (t *frontierTiming) start() timingSpan {
	if t == nil {
		return timingSpan{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	return timingSpan{now, t.local.TotalNS + t.local.age(now).Nanoseconds(),
		t.issuance.TotalNS + t.issuance.age(now).Nanoseconds()}
}

func (t *frontierTiming) finish(kind timingOperation, span timingSpan) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	op := &t.operations[kind]
	op.Count++
	op.TotalNS += now.Sub(span.at).Nanoseconds()
	op.LocalFencedNS += t.local.TotalNS + t.local.age(now).Nanoseconds() - span.local
	op.IssuanceFencedNS += t.issuance.TotalNS + t.issuance.age(now).Nanoseconds() - span.issuance
}

func (t *frontierTiming) notify(outcome stratum.MiningNotifyOutcome) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.notifications[outcome]++
}

type frontierTimingSnapshot struct {
	LocalCredit              fenceSnapshot              `json:"local_credit"`
	Issuance                 fenceSnapshot              `json:"issuance"`
	Operations               map[string]operationTiming `json:"operations"`
	RequestOutcomes          map[string]uint64          `json:"request_outcomes"`
	SameIterationPathRetries uint64                     `json:"same_iteration_path_retries"`
	DuplicateObservations    map[string]uint64          `json:"duplicate_observations"`
	Notifications            map[string]uint64          `json:"notifications"`
}

func (t *frontierTiming) snapshot() frontierTimingSnapshot {
	t.mu.Lock()
	now := t.now()
	local, issuance := t.local.snapshot(now), t.issuance.snapshot(now)
	operations, notifications := t.operations, t.notifications
	requests := t.requests
	pending, verified, retries := t.duplicatePending, t.duplicateVerified, t.sameIterationPathRetries
	t.mu.Unlock()
	s := frontierTimingSnapshot{LocalCredit: local, Issuance: issuance,
		Operations:               make(map[string]operationTiming, len(operations)),
		RequestOutcomes:          make(map[string]uint64, int(requestRoutes)*3*int(requestOutcomes)),
		DuplicateObservations:    map[string]uint64{"already_pending": pending, "already_verified": verified},
		SameIterationPathRetries: retries,
		Notifications:            make(map[string]uint64, len(notifications))}
	for route, contexts := range requests {
		for axis, outcomes := range contexts {
			for outcome, count := range outcomes {
				key := requestRouteNames[route] + "." + [...]string{"prime", "region", "zone"}[axis] + "." + requestOutcomeNames[outcome]
				s.RequestOutcomes[key] = count
			}
		}
	}
	for i, op := range operations {
		s.Operations[timingNames[i]] = op
	}
	for i, count := range notifications {
		s.Notifications[stratum.MiningNotifyOutcome(i).String()] = count
	}
	return s
}

func (t *frontierTiming) beginWindowLock() func() {
	if t == nil {
		return nil
	}
	start := t.start()
	return func() { t.finish(timingWindowInstallWait, start) }
}
