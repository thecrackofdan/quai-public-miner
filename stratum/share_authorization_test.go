package stratum

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
)

type testShareSettlementRefusal struct {
	predicate string
	settled   <-chan struct{}
}

func (e *testShareSettlementRefusal) Error() string { return e.predicate }
func (e *testShareSettlementRefusal) MiningGuardPredicate() string {
	return e.predicate
}
func (e *testShareSettlementRefusal) MiningShareSettlement() <-chan struct{} {
	return e.settled
}

func testShareSettlementServer() (*Server, *session, *bytes.Buffer) {
	var output bytes.Buffer
	logger := logrus.New()
	logger.SetOutput(&output)
	logger.SetFormatter(&logrus.TextFormatter{DisableTimestamp: true})
	s := &Server{logger: logger, stopped: make(chan struct{})}
	sess := &session{id: 7, chain: "sha256", user: "test", workerName: "worker"}
	return s, sess, &output
}

func testShareSettlementGuard(first, second error) (MiningDispatchFunc, *int32) {
	var calls int32
	return func(f func() error) error {
		atomic.AddInt32(&calls, 1)
		if atomic.LoadInt32(&calls) == 1 {
			return first
		}
		if second != nil {
			return second
		}
		return f()
	}, &calls
}

func setShareSettlementWaitForTest(t *testing.T, wait time.Duration) {
	t.Helper()
	old := shareSettlementWait
	shareSettlementWait = wait
	t.Cleanup(func() { shareSettlementWait = old })
}

func TestShareSettlementDelayedRecovery(t *testing.T) {
	for _, delay := range []time.Duration{300 * time.Millisecond, 600 * time.Millisecond, 900 * time.Millisecond} {
		t.Run(fmt.Sprintf("%dms", delay/time.Millisecond), func(t *testing.T) {
			setShareSettlementWaitForTest(t, delay+250*time.Millisecond)
			s, sess, output := testShareSettlementServer()
			settled := make(chan struct{})
			refusal := &testShareSettlementRefusal{predicate: "frontier_verification", settled: settled}
			guard, calls := testShareSettlementGuard(refusal, nil)
			time.AfterFunc(delay, func() { close(settled) })
			started := time.Now()
			var finalized int32
			err := s.withShareAuthorization(sess, guard, func(func(interface{}) error) error {
				atomic.AddInt32(&finalized, 1)
				return nil
			})
			if err != nil {
				t.Fatalf("settled share rejected: %v", err)
			}
			if got := atomic.LoadInt32(calls); got != 2 {
				t.Fatalf("guard calls=%d want 2", got)
			}
			if got := atomic.LoadInt32(&finalized); got != 1 {
				t.Fatalf("finalized=%d want 1", got)
			}
			if elapsed := time.Since(started); elapsed < delay-20*time.Millisecond {
				t.Fatalf("returned before settlement: %s", elapsed)
			}
			logText := output.String()
			for _, want := range []string{"mining share settlement completed", "outcome=recovered", "retried=true", "settled=true", "original_guard_predicate=frontier_verification"} {
				if !strings.Contains(logText, want) {
					t.Fatalf("settlement log missing %q: %s", want, logText)
				}
			}
		})
	}
}

func TestShareSettlementTimeoutNeverFinalizes(t *testing.T) {
	setShareSettlementWaitForTest(t, 30*time.Millisecond)
	s, sess, output := testShareSettlementServer()
	refusal := &testShareSettlementRefusal{predicate: "frontier_verification", settled: make(chan struct{})}
	guard, calls := testShareSettlementGuard(refusal, nil)
	err := s.withShareAuthorization(sess, guard, func(func(interface{}) error) error {
		t.Fatal("finalized after timeout")
		return nil
	})
	if !errors.Is(err, refusal) {
		t.Fatalf("error=%v want original refusal", err)
	}
	if got := atomic.LoadInt32(calls); got != 1 {
		t.Fatalf("guard calls=%d want 1", got)
	}
	if !strings.Contains(output.String(), "outcome=timeout") {
		t.Fatalf("missing timeout outcome: %s", output.String())
	}
}

func TestShareSettlementRecheckRejectsChangedGuards(t *testing.T) {
	for _, predicate := range []string{"parent_displaced", "template_freshness"} {
		t.Run(predicate, func(t *testing.T) {
			setShareSettlementWaitForTest(t, time.Second)
			s, sess, output := testShareSettlementServer()
			settled := make(chan struct{})
			initial := &testShareSettlementRefusal{predicate: "frontier_verification", settled: settled}
			final := &testShareSettlementRefusal{predicate: predicate}
			guard, calls := testShareSettlementGuard(initial, final)
			time.AfterFunc(20*time.Millisecond, func() { close(settled) })
			err := s.withShareAuthorization(sess, guard, func(func(interface{}) error) error {
				t.Fatal("finalized despite changed guard")
				return nil
			})
			if !errors.Is(err, final) {
				t.Fatalf("error=%v want final %s refusal", err, predicate)
			}
			if got := atomic.LoadInt32(calls); got != 2 {
				t.Fatalf("guard calls=%d want 2", got)
			}
			logText := output.String()
			if !strings.Contains(logText, "outcome=guard_refused") || !strings.Contains(logText, "final_guard_predicate="+predicate) {
				t.Fatalf("missing final predicate: %s", logText)
			}
		})
	}
}

func TestShareSettlementStopInterruptsWait(t *testing.T) {
	setShareSettlementWaitForTest(t, time.Second)
	s, sess, output := testShareSettlementServer()
	refusal := &testShareSettlementRefusal{predicate: "frontier_verification", settled: make(chan struct{})}
	guard, _ := testShareSettlementGuard(refusal, nil)
	time.AfterFunc(30*time.Millisecond, func() { close(s.stopped) })
	started := time.Now()
	err := s.withShareAuthorization(sess, guard, func(func(interface{}) error) error {
		t.Fatal("finalized during shutdown")
		return nil
	})
	if !errors.Is(err, refusal) {
		t.Fatalf("error=%v want original refusal", err)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("shutdown wait took %s", elapsed)
	}
	if !strings.Contains(output.String(), "outcome=stopped") {
		t.Fatalf("missing stopped outcome: %s", output.String())
	}
}

func TestShareSettlementTwoSessionsIndependent(t *testing.T) {
	setShareSettlementWaitForTest(t, time.Second)
	settled := make(chan struct{})
	time.AfterFunc(30*time.Millisecond, func() { close(settled) })
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		s, sess, _ := testShareSettlementServer()
		refusal := &testShareSettlementRefusal{predicate: "frontier_verification", settled: settled}
		guard, calls := testShareSettlementGuard(refusal, nil)
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.withShareAuthorization(sess, guard, func(func(interface{}) error) error { return nil })
			if err != nil {
				t.Errorf("session share rejected: %v", err)
			}
			if got := atomic.LoadInt32(calls); got != 2 {
				t.Errorf("guard calls=%d want 2", got)
			}
		}()
	}
	wg.Wait()
}

func TestShareSettlementDoesNotWaitForRefence(t *testing.T) {
	setShareSettlementWaitForTest(t, time.Second)
	s, sess, output := testShareSettlementServer()
	initialChannel := make(chan struct{})
	close(initialChannel)
	initial := &testShareSettlementRefusal{predicate: "frontier_verification", settled: initialChannel}
	refenced := &testShareSettlementRefusal{predicate: "frontier_verification", settled: make(chan struct{})}
	guard, calls := testShareSettlementGuard(initial, refenced)
	started := time.Now()
	err := s.withShareAuthorization(sess, guard, func(func(interface{}) error) error {
		t.Fatal("finalized after re-fence")
		return nil
	})
	if !errors.Is(err, refenced) {
		t.Fatalf("error=%v want re-fence refusal", err)
	}
	if got := atomic.LoadInt32(calls); got != 2 {
		t.Fatalf("guard calls=%d want 2", got)
	}
	if elapsed := time.Since(started); elapsed > 250*time.Millisecond {
		t.Fatalf("second fence caused another wait: %s", elapsed)
	}
	if !strings.Contains(output.String(), "outcome=guard_refused") {
		t.Fatalf("missing re-fence outcome: %s", output.String())
	}
}

func TestShareSettlementFinalizedShareRejectionIsDistinct(t *testing.T) {
	setShareSettlementWaitForTest(t, time.Second)
	s, sess, output := testShareSettlementServer()
	settled := make(chan struct{})
	refusal := &testShareSettlementRefusal{predicate: "frontier_verification", settled: settled}
	guard, _ := testShareSettlementGuard(refusal, nil)
	close(settled)
	proofErr := errors.New("proof rejected")
	err := s.withShareAuthorization(sess, guard, func(func(interface{}) error) error { return proofErr })
	if !errors.Is(err, proofErr) {
		t.Fatalf("error=%v want proof rejection", err)
	}
	if !strings.Contains(output.String(), "outcome=finalized_rejected") {
		t.Fatalf("missing finalized_rejected outcome: %s", output.String())
	}
}
