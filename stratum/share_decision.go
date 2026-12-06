package stratum

import (
	"errors"
	"time"
)

// ErrRegisteredJobExpired preserves the native guard's existing wire error.
var ErrRegisteredJobExpired = errors.New("registered job expired")

type shareRejectReason uint8

const (
	rejectNone shareRejectReason = iota
	rejectAuthorization
	rejectExpired
	rejectInvalidProof
	rejectDifficulty
	rejectDuplicate
	rejectMalformed
	rejectUnknownJob
	rejectOther
	rejectUnknown
	rejectReasonCount
)

var shareRejectNames = [...]string{
	"", "authorization_stale", "registration_expired", "invalid_pow",
	"insufficient_difficulty", "duplicate", "malformed", "unknown_job",
	"other_classified", "unknown",
}

type shareDecision struct {
	reason                                                                                      shareRejectReason
	stage                                                                                       string
	structural, lookup, authorization, difficulty, proof, nativeQualification, nativeSubmission string
}

func (d *shareDecision) fail(reason shareRejectReason) {
	d.reason = reason
}

func (d *shareDecision) guardFailure(err error) {
	d.authorization = "failed"
	d.fail(rejectAuthorization)
	if errors.Is(err, ErrRegisteredJobExpired) {
		d.fail(rejectExpired)
	}
}

func (d *shareDecision) finish(err error) {
	if err != nil && d.reason == rejectNone {
		d.reason = rejectUnknown
	}
}

type shareDecisionCounts struct {
	accepted uint64
	rejected [rejectReasonCount]uint64
}

func (c *shareDecisionCounts) record(reason shareRejectReason) {
	if reason == rejectNone {
		c.accepted++
	} else {
		c.rejected[reason]++
	}
}

// ShareAccountingSnapshot counts terminal local decisions, independently of
// wire acknowledgements and the legacy valid/invalid/stale statistics.
type ShareAccountingSnapshot struct {
	Submitted uint64            `json:"submitted"`
	Accepted  uint64            `json:"accepted"`
	Rejected  uint64            `json:"rejected"`
	Reasons   map[string]uint64 `json:"rejected_by_reason"`
}

func (c shareDecisionCounts) snapshot() ShareAccountingSnapshot {
	d := ShareAccountingSnapshot{Accepted: c.accepted, Reasons: make(map[string]uint64, rejectReasonCount-1)}
	for i := rejectAuthorization; i < rejectReasonCount; i++ {
		d.Reasons[shareRejectNames[i]] = c.rejected[i]
		d.Rejected += c.rejected[i]
	}
	d.Submitted = d.Accepted + d.Rejected
	return d
}

var shareAccountingAlgorithms = [...]string{"sha256", "scrypt", "kawpow", "unknown"}

func (ps *PoolStats) recordShareDecision(address, worker, algorithm string, d shareDecision) {
	index := len(shareAccountingAlgorithms) - 1
	for i, name := range shareAccountingAlgorithms {
		if algorithm == name {
			index = i
			break
		}
	}
	key := address
	if worker != "" {
		key = address + "." + worker + "." + algorithm
	}
	ps.mu.Lock()
	ps.shareDecisions[index].record(d.reason)
	if w := ps.workers[key]; address != "" && w != nil && w.Algorithm == algorithm {
		w.shareDecisions.record(d.reason)
	}
	ps.mu.Unlock()
}

// ShareAccounting returns process-scoped counters by algorithm.
func (ps *PoolStats) ShareAccounting() map[string]ShareAccountingSnapshot {
	ps.mu.RLock()
	counts := ps.shareDecisions
	ps.mu.RUnlock()
	out := make(map[string]ShareAccountingSnapshot, len(counts))
	for i, name := range shareAccountingAlgorithms {
		out[name] = counts[i].snapshot()
	}
	return out
}

func (w WorkerStats) ShareAccounting() ShareAccountingSnapshot {
	return w.shareDecisions.snapshot()
}

func (s *Server) recordEarlyShareRejection(sess *session, at time.Time, reason shareRejectReason, stage string) time.Time {
	d := shareDecision{reason: reason, stage: stage}
	if stage == "ingress" && reason == rejectMalformed {
		d.structural = "failed"
	}
	s.stats.recordShareDecision(sess.user, sess.workerName, sess.chain, d)
	if s.config.TimingDiagnostics {
		return s.shareResultTiming(s.receivedShareTiming(sess, "", at), errors.New(shareRejectNames[reason]), &d)
	}
	return time.Time{}
}

func shareTrace(traces []*shareDecision) *shareDecision {
	if len(traces) > 0 {
		return traces[0]
	}
	return new(shareDecision)
}

// AccountingStartedAt identifies the lifetime of process-scoped share counters.
func (ps *PoolStats) AccountingStartedAt() time.Time { return ps.startedAt }

func (d *shareDecision) enqueueFailure(err error) {
	var classified shareAuthorizationError
	if errors.As(err, &classified) || errors.Is(err, ErrRegisteredJobExpired) {
		d.guardFailure(err)
	}
}

// MarkShareAuthorizationFailure retains the existing callback error and wire
// text while identifying an authorization failure from inside the handoff.
func MarkShareAuthorizationFailure(err error) error { return shareAuthorizationError{err} }

type shareAuthorizationError struct{ error }

func (e shareAuthorizationError) Unwrap() error { return e.error }
