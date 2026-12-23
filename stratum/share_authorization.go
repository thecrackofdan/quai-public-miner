package stratum

import (
	"errors"
	"fmt"
	"time"

	"github.com/dominant-strategies/go-quai/log"
)

// shareGuardFields adds the standalone diagnostic without changing the error
// delivered to the miner or enabling the response recorder.
func shareGuardFields(fields log.Fields, stage string, err error) log.Fields {
	var predicate interface{ MiningGuardPredicate() string }
	if errors.As(err, &predicate) {
		fields["guard_stage"] = stage
		fields["guard_predicate"] = predicate.MiningGuardPredicate()
		var fence interface {
			MiningGuardFence() (uint64, time.Duration)
		}
		if errors.As(err, &fence) {
			seq, age := fence.MiningGuardFence()
			fields["frontier_fence_seq"] = seq
			fields["frontier_fence_elapsed_ns"] = age.Nanoseconds()
		}
	}
	return fields
}

// withMiningAuthorization runs the handoff under the captured generation guard.
// Proof computation must remain outside this callback. Unguarded backends keep
// their existing behavior. Guard callbacks must be bounded and must not reenter
// the coordinator; the lightweight publication backend refuses immediately.
func withMiningAuthorization(guard MiningDispatchFunc, handoff func() error) error {
	if guard == nil {
		return handoff()
	}
	called := false
	err := guard(func() error { called = true; return handoff() })
	if !called {
		if err == nil {
			err = fmt.Errorf("guard did not authorize handoff")
		}
		return fmt.Errorf("stale mining authorization: %w", err)
	}
	return err
}

// Bound the additional wait for a verifying/installing fence to settle.
// This is independent of the 250 ms guarded socket-write deadline below.
// It is a variable so focused tests can use shorter deadlines without sleeping.
var shareSettlementWait = time.Second

// withShareAuthorization defers guarded difficulty/target writes until after
// releasing authorization. Notifications take encMu, so writing them inside
// the handoff would invert the encoder-before-authorization lock order.
func (s *Server) withShareAuthorization(sess *session, guard MiningDispatchFunc, handoff func(func(interface{}) error) error) error {
	var notifications []interface{}
	notify := sess.sendJSON
	if guard != nil {
		notify = func(v interface{}) error { notifications = append(notifications, v); return nil }
	}
	entered := false
	finalize := func() error {
		entered = true
		return handoff(notify)
	}
	err := withMiningAuthorization(guard, finalize)
	var pending interface{ MiningShareSettlement() <-chan struct{} }
	if !entered && errors.As(err, &pending) {
		if settled := pending.MiningShareSettlement(); settled != nil {
			started := time.Now()
			refusal := err
			deadline := started.Add(shareSettlementWait)
			timer := time.NewTimer(time.Until(deadline))
			defer timer.Stop()
			retried, settledObserved, stopped, deadlineExpired := false, false, false, false
			var waitNS int64
			retry := func() {
				retried = true
				err = withMiningAuthorization(guard, func() error {
					select {
					case <-s.stopped:
						stopped = true
						return refusal
					default:
					}
					if !time.Now().Before(deadline) {
						deadlineExpired = true
						return refusal
					}
					return finalize()
				})
			}
			// Hold no encoder, session, or authorization lock while waiting.
			// The same final guard still decides under the selected frontier.
			select {
			case <-settled:
				waitNS = time.Since(started).Nanoseconds()
				settledObserved = true
				retry()
			case <-s.stopped:
				waitNS = time.Since(started).Nanoseconds()
				stopped = true
			case <-timer.C:
				waitNS = time.Since(started).Nanoseconds()
				// If settlement and the timer become ready together, prefer a
				// final guarded retry over randomly discarding the submission.
				select {
				case <-settled:
					settledObserved = true
					retry()
				default:
				}
			}
			outcome := "timeout"
			switch {
			case stopped:
				outcome = "stopped"
			case retried && err == nil:
				outcome = "recovered"
			case deadlineExpired:
				outcome = "timeout"
			case entered:
				outcome = "finalized_rejected"
			case retried:
				outcome = "guard_refused"
			}
			fields := log.Fields{
				"sid": sess.id, "chain": sess.chain,
				"worker":  sess.user + "." + sess.workerName,
				"wait_ns": waitNS,
				"retried": retried, "settled": settledObserved,
				"outcome":                  outcome,
				"original_guard_predicate": miningGuardPredicate(refusal),
				"final_guard_predicate":    miningGuardPredicate(err),
			}
			s.logger.WithFields(fields).Info("mining share settlement completed")
		}
	}
	for _, note := range notifications {
		if writeErr := sess.sendJSON(note); writeErr != nil {
			s.logger.WithField("error", writeErr).Debug("failed to send guarded share difficulty update")
		}
	}
	return err
}

func miningGuardPredicate(err error) string {
	var predicate interface{ MiningGuardPredicate() string }
	if errors.As(err, &predicate) {
		return predicate.MiningGuardPredicate()
	}
	return ""
}

// acknowledgeShare rechecks authorization at the actual success write, after
// waiting for the encoder. Refresh scheduling belongs to the same handoff.
func (s *Server) acknowledgeShare(sess *session, id interface{}, guard MiningDispatchFunc, refresh bool, traces ...*responseTrace) error {
	var trace *responseTrace
	if len(traces) != 0 {
		trace = traces[0]
	}
	trace.prepare()
	success := stratumResp{ID: id, Result: true, Error: nil}
	if guard == nil {
		if err := sess.sendResponse(success, trace); err != nil {
			return err
		}
		if refresh {
			s.jobPool.submit(sess, true)
		}
		return nil
	}
	a := trace.lock(sess)
	if a != nil {
		a.GuardStartNS = responseNow()
	}
	attempted := false
	err := withMiningAuthorization(guard, func() error {
		attempted = true
		if a != nil {
			a.GuardEnterNS = responseNow()
			defer func() { a.GuardExitNS = responseNow() }()
		}
		if err := sess.conn.SetWriteDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
			return err
		}
		defer sess.conn.SetWriteDeadline(time.Time{})
		if err := sess.encodeResponse(success, a); err != nil {
			return err
		}
		if refresh {
			s.jobPool.submit(sess, true)
		}
		return nil
	})
	if a != nil {
		a.GuardEndNS = responseNow()
		a.finishGuard(err)
	}
	sess.encMu.Unlock()
	if !attempted && err != nil {
		trace.prepare()
		writeErr := sess.sendResponse(stratumResp{ID: id, Result: false, Error: err.Error()}, trace)
		fields := shareGuardFields(log.Fields{}, "response_guard", err)
		if len(fields) != 0 {
			fields["sid"] = sess.id
			fields["chain"] = sess.chain
			fields["worker"] = sess.user + "." + sess.workerName
			fields["socket_write_completed"] = writeErr == nil
			s.logger.WithFields(fields).Warn("credited share acknowledgement fenced")
		}
		return writeErr
	}
	return err
}
