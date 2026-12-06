package stratum

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/workshare/miningdiag"
)

// MiningTimingBackend supplies observations only. It must not authorize work,
// invoke guards, or perform network I/O. Called outside authorization callbacks.
type MiningTimingBackend interface{ MiningTimingSnapshot() miningdiag.Event }

// TimedRegisteredMiningBackend adds immutable observations to the same validated
// registration result. No metadata field is consulted by any authorization gate.
type TimedRegisteredMiningBackend interface {
	GetPendingHeaderForTimedSubmission(types.PowID, common.Address, []byte, uint8) (*types.WorkObject, MiningDispatchFunc, func(*types.WorkObject, MiningAttribution) error, miningdiag.Event, error)
}

func (s *Server) pendingForTimedSubmission(pow types.PowID, address common.Address, extra []byte, lock uint8) (*types.WorkObject, MiningDispatchFunc, func(*types.WorkObject) error, func(*types.WorkObject, MiningAttribution) error, miningdiag.Event, error) {
	if backend, ok := s.backend.(TimedRegisteredMiningBackend); ok && s.config.TimingDiagnostics {
		work, guard, submit, timing, err := backend.GetPendingHeaderForTimedSubmission(pow, address, extra, lock)
		if err == nil && (guard == nil || submit == nil) {
			return nil, nil, nil, nil, miningdiag.Event{}, fmt.Errorf("registered backend returned missing authority")
		}
		return work, guard, nil, submit, timing, err
	}
	work, guard, submit, attributed, err := s.pendingForAttributedSubmission(pow, address, extra, lock)
	return work, guard, submit, attributed, miningdiag.Event{}, err
}

type notificationTiming struct {
	mu           sync.Mutex
	latest       string // Server-generated ID only; no unbounded history.
	completed    time.Time
	writing      bool
	writeStarted time.Time
	occupied     time.Duration
}

func (s *session) beginNotification() {
	s.timing.mu.Lock()
	s.timing.writing = true
	s.timing.writeStarted = time.Now()
	s.timing.mu.Unlock()
}
func (s *session) finishNotification(id string, at time.Time, success bool) {
	s.timing.mu.Lock()
	s.timing.writing = false
	if !s.timing.writeStarted.IsZero() {
		// Occupancy snapshots and their endpoints use the same mutex.
		// The earlier legacy completion stamp can precede a concurrent snapshot.
		s.timing.occupied += time.Since(s.timing.writeStarted)
		s.timing.writeStarted = time.Time{}
	}
	if success {
		s.timing.latest = id
		s.timing.completed = at
	}
	s.timing.mu.Unlock()
}

// notificationOccupancy returns cumulative encoder occupancy by mining.notify.
// The timing lock is never held while waiting on the encoder or doing I/O.
func (s *session) notificationOccupancy() (int64, time.Time) {
	s.timing.mu.Lock()
	defer s.timing.mu.Unlock()
	now := time.Now()
	used := s.timing.occupied
	if !s.timing.writeStarted.IsZero() {
		used += now.Sub(s.timing.writeStarted)
	}
	return used.Nanoseconds(), now
}

func (s *session) shareTiming(id string, at time.Time) miningdiag.Event {
	s.timing.mu.Lock()
	defer s.timing.mu.Unlock()
	e := miningdiag.Stamp(miningdiag.Event{JobID: id, LatestJobID: s.timing.latest, NotifyInProgress: s.timing.writing}, at)
	if !s.timing.completed.IsZero() {
		e.LatestNotifyMonotonicNS = miningdiag.MonotonicNS(s.timing.completed)
	}
	// The latest write can complete after receipt but before this snapshot. Never
	// call that a newer notification already completed at share receipt.
	if id != "" && s.timing.latest != "" && s.timing.latest != id && !s.timing.completed.After(at) {
		e.NewerNotified = true
		e.TrailingNS = at.Sub(s.timing.completed).Nanoseconds()
	}
	return e
}
func (s *Server) timingEvent(sess *session, e miningdiag.Event) miningdiag.Event {
	if backend, ok := s.backend.(MiningTimingBackend); ok {
		state := backend.MiningTimingSnapshot()
		e.StateMonotonicNS = miningdiag.MonotonicNS(time.Now())
		e.CurrentGeneration = state.CurrentGeneration
		e.CurrentParent = state.CurrentParent
		e.CoordinatorKnown = state.CoordinatorKnown
		e.CoordinatorSuspended = state.CoordinatorSuspended
		e.CurrentRevocation = state.CurrentRevocation
		e.CurrentEpoch = state.CurrentEpoch
	}
	e.Session = sess.id
	e.Algorithm = uint32(powIDFromChain(sess.chain))
	return e
}
func (s *Server) emitTiming(sess *session, e miningdiag.Event) {
	if !s.config.TimingDiagnostics {
		return
	}
	s.timingDiagnostics.Emit(s.timingEvent(sess, e))
}

// MiningNotifyOutcome records the boundary reached by one notification.
type MiningNotifyOutcome uint8

const (
	MiningNotifyGuardRefused MiningNotifyOutcome = iota
	MiningNotifyWriteFailed
	MiningNotifySucceeded
	MiningNotifyTransportSetupFailed
	MiningNotifyOutcomes
)

func (o MiningNotifyOutcome) String() string {
	return [...]string{"pre_write_guard_refused", "write_failed", "succeeded", "transport_setup_failed"}[o]
}

type notifyWriteState struct {
	authorized, started bool
	err                 error
}

func (w *notifyWriteState) outcome() MiningNotifyOutcome {
	switch {
	case !w.authorized:
		return MiningNotifyGuardRefused
	case !w.started:
		return MiningNotifyTransportSetupFailed
	case w.err != nil:
		return MiningNotifyWriteFailed
	default:
		return MiningNotifySucceeded
	}
}

// The control update and job are written under the same dispatch guard.
type guardedMiningNotification struct {
	update interface{}
	job    interface{}
}

var errMiningNotifyNotDispatched = errors.New("mining.notify refused before write")

// Observe actual Encode completion under encoder serialization. The timing mutex
// never spans I/O; incoming receipts can observe an in-progress notification.
// Backend state is sampled outside the authorization callback to avoid recursion.
func (s *Server) notifyWithTiming(sess *session, note interface{}, guard MiningDispatchFunc, id string, work *types.WorkObject, notified *atomic.Int64, prepareStart time.Time, original ...*miningdiag.Event) (err error) {
	backend, observed := s.backend.(interface{ ObserveMiningNotify(MiningNotifyOutcome) })
	_, guarded := note.(guardedMiningNotification)
	var state *notifyWriteState
	if observed || guarded {
		state = new(notifyWriteState)
		defer func() {
			outcome := state.outcome()
			if observed {
				backend.ObserveMiningNotify(outcome)
			}
			var refusal interface{ MiningGuardPredicate() string }
			if guarded && outcome == MiningNotifyGuardRefused && errors.As(err, &refusal) {
				err = fmt.Errorf("%w: %w", errMiningNotifyNotDispatched, err)
			}
		}()
	}
	if !s.config.TimingDiagnostics {
		err := sess.sendMiningNotifyObserved(note, guard, nil, nil, state)
		if err == nil && notified != nil {
			notified.Store(miningdiag.MonotonicNS(time.Now()))
		}
		return err
	}
	e := miningdiag.Event{}
	if len(original) != 0 && original[0] != nil {
		e = *original[0]
	}
	e.Task = sess.activeTimingTask
	e.JobID = id
	e.Parent = work.ParentHash(common.ZONE_CTX)
	e.Seal = work.SealHash()
	e = s.timingEvent(sess, e)
	var trace *responseTrace
	if sess.responseSink != nil {
		trace = &responseTrace{sink: sess.responseSink, event: responseEvent{
			Kind: "notify", Session: sess.id, Algorithm: e.Algorithm, Job: id, Task: e.Task,
		}}
		if !prepareStart.IsZero() {
			trace.event.PreparationNS = miningdiag.MonotonicNS(prepareStart)
		}
		defer trace.finish()
	}
	var start time.Time
	authorized := false
	observedGuard := guard
	if guard != nil {
		observedGuard = func(write func() error) error { return guard(func() error { authorized = true; return write() }) }
	}
	return sess.sendMiningNotifyObserved(note, observedGuard, func(begin bool, at time.Time, err error) {
		if begin {
			start = at
			sess.beginNotification()
			e.Kind = miningdiag.ClientNotifyStart
		} else {
			if err == nil && notified != nil {
				notified.Store(miningdiag.MonotonicNS(at))
			}
			sess.finishNotification(id, at, err == nil)
			e.Kind = miningdiag.ClientNotifyDone
			e.DurationNS = at.Sub(start).Nanoseconds()
			e.StartedMonotonicNS = miningdiag.MonotonicNS(start)
			e.AuthorizationChecked = guard != nil
			e.AuthorizationPassed = authorized
			e.Predicate = miningdiag.Success
			if err != nil {
				e.Predicate = miningdiag.LocalFailure
			}
		}
		s.timingDiagnostics.Emit(miningdiag.Stamp(e, at))
	}, trace, state)
}

// Emit receipt before proof/authorization work, then join the looked-up job's
// immutable work identity. Never copy untrusted submitted strings to the sink.
func (s *Server) receivedShareTiming(sess *session, id string, at time.Time) miningdiag.Event {
	if !s.config.TimingDiagnostics {
		return miningdiag.Event{}
	}
	// Only server-generated job IDs in the session/global cache are instrumented.
	var work *types.WorkObject
	var original miningdiag.Event
	var submittedNotice int64
	var sameSession bool
	if powIDFromChain(sess.chain) == types.Kawpow {
		j, ok := sess.kawJobs.Peek(id)
		if !ok {
			j, ok = s.globalKawJobs.Peek(id)
		}
		if ok {
			work, _ = j.pending.(*types.WorkObject)
			submittedNotice = j.notified.Load()
			sameSession = j.timingSession == sess.id
			if j.timing != nil {
				original = *j.timing
			}
		}
	} else {
		j, ok := sess.jobs.Peek(id)
		if !ok {
			j, ok = s.globalJobs.Peek(id)
		}
		if ok {
			work = j.pending
			submittedNotice = j.notified.Load()
			sameSession = j.timingSession == sess.id
			if j.timing != nil {
				original = *j.timing
			}
		}
	}
	e := sess.shareTiming("", at)
	if work != nil {
		e = sess.shareTiming(id, at)
		e.Parent = work.ParentHash(common.ZONE_CTX)
		e.Seal = work.SealHash()
		e.Registration = original.Registration
		e.ClientGeneration = original.ClientGeneration
		e.ServerGeneration = original.ServerGeneration
		e.RequestedServerGeneration = original.RequestedServerGeneration
		e.Epoch = original.Epoch
		e.Revocation = original.Revocation
		e.UntilMS = original.UntilMS
		e.LocalUntilMS = original.LocalUntilMS
	}
	// Global recognition and differing IDs do not prove notification order.
	// A cached-but-unwritten new job must not make the old latest job "newer".
	e.JobOrderKnown = sameSession && submittedNotice > 0 && e.LatestNotifyMonotonicNS > 0
	if !e.JobOrderKnown || submittedNotice >= e.LatestNotifyMonotonicNS {
		e.NewerNotified = false
		e.TrailingNS = 0
	}
	e.Kind = miningdiag.ClientShareReceived
	e = s.timingEvent(sess, e)
	s.timingDiagnostics.Emit(e)
	return e
}
func (s *Server) shareResultTiming(e miningdiag.Event, err error, decisions ...*shareDecision) time.Time {
	if !s.config.TimingDiagnostics {
		return time.Time{}
	}
	e.Kind = miningdiag.ClientShareResult
	if len(decisions) != 0 {
		d := decisions[0]
		e.AccountingVersion = 1
		e.ShareRejectReason = shareRejectNames[d.reason]
		e.ShareDecisionStage = d.stage
		e.ShareStructural = shareStageValue(d.structural)
		e.ShareLookup = shareStageValue(d.lookup)
		e.ShareAuthorization = shareStageValue(d.authorization)
		e.ShareDifficulty = shareStageValue(d.difficulty)
		e.ShareProof = shareStageValue(d.proof)
		e.ShareNativeQualification = shareStageValue(d.nativeQualification)
		e.ShareNativeSubmission = shareStageValue(d.nativeSubmission)
	}
	e.StartedMonotonicNS = e.MonotonicNS
	now := time.Now()
	e.DurationNS = miningdiag.MonotonicNS(now) - e.MonotonicNS
	e.Predicate = miningdiag.Success
	// Result is local processing only. An error may be authorization, proof or
	// duplicate failure; do not infer which without the existing guard diagnostic.
	if err != nil {
		e.Predicate = miningdiag.LocalFailure
	}
	s.timingDiagnostics.Emit(miningdiag.Stamp(e, now))
	return now
}

// Disabled diagnostics allocate no per-job timing metadata.
func (s *Server) jobTiming(e miningdiag.Event) *miningdiag.Event {
	if !s.config.TimingDiagnostics {
		return nil
	}
	return &e
}

func shareStageValue(value string) string {
	if value == "" {
		return "not_checked"
	}
	return value
}
