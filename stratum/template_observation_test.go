// SPDX-License-Identifier: GPL-3.0-only

package stratum

import (
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
)

type observationTestBackend struct {
	MiningBackend // any dummy payout-specific request is a test failure
	observation   MiningTemplateObservation
	available     bool
}

func (b *observationTestBackend) ObserveMiningTemplate(types.PowID) (MiningTemplateObservation, bool) {
	return b.observation, b.available
}

func TestPayoutIndependentTemplateTransitions(t *testing.T) {
	for _, lane := range []string{"sha256", "scrypt", "kawpow"} {
		t.Run(lane, func(t *testing.T) {
			b := &observationTestBackend{observation: MiningTemplateObservation{DonorParent: common.Hash{1}, QuaiParent: common.Hash{2}, QuaiHeight: 100, Revision: common.Hash{3}, SignedTime: 100}, available: false}
			s := NewServerWithConfig(StratumConfig{LogToStderr: true}, b)
			t.Cleanup(func() { _ = s.Stop() })
			check := func(want [4]bool) {
				t.Helper()
				a, c, d, e := s.checkTemplateChanged(lane)
				if got := [4]bool{a, c, d, e}; got != want {
					t.Fatalf("transition = %v want %v", got, want)
				}
			}
			check([4]bool{})
			b.available = true
			check([4]bool{true, true, true, false}) // wake already authorized workers on first availability
			check([4]bool{})
			b.observation.DonorParent = common.Hash{4}
			check([4]bool{true, true, true, false})
			b.observation.QuaiHeight++
			b.observation.QuaiParent = common.Hash{5}
			check([4]bool{true, false, false, false})
			b.observation.QuaiParent = common.Hash{6}
			check([4]bool{true, true, false, true})
			// Avoid the normal three-second KawPoW same-parent suppression.
			s.templateMu.Lock()
			switch lane {
			case "sha256":
				s.lastTemplateSHA.heightChangedAt = time.Now().Add(-4 * time.Second)
			case "scrypt":
				s.lastTemplateScrypt.heightChangedAt = time.Now().Add(-4 * time.Second)
			case "kawpow":
				s.lastTemplateKawpow.heightChangedAt = time.Now().Add(-4 * time.Second)
			}
			s.templateMu.Unlock()
			b.observation.Revision = common.Hash{7}
			if lane == "kawpow" {
				check([4]bool{true, false, false, false})
			} else {
				check([4]bool{})
			}
			b.available = false
			check([4]bool{})
			b.available = true
			check([4]bool{true, true, true, false})
		})
	}
}

func TestTemplateObservationPerLaneAndConcurrentPolling(t *testing.T) {
	b := &observationTestBackend{available: true, observation: MiningTemplateObservation{DonorParent: common.Hash{1}, QuaiParent: common.Hash{2}, QuaiHeight: 100, Revision: common.Hash{3}, SignedTime: 100}}
	s := NewServerWithConfig(StratumConfig{LogToStderr: true}, b)
	defer s.Stop()
	for _, lane := range []string{"sha256", "scrypt", "kawpow"} {
		s.checkTemplateChanged(lane)
	}
	// A change in one lane must not mark an independent lane rapid/clean.
	b.observation.QuaiHeight++
	b.observation.QuaiParent = common.Hash{4}
	for _, lane := range []string{"sha256", "scrypt", "kawpow"} {
		changed, clean, _, _ := s.checkTemplateChanged(lane)
		if !changed || clean {
			t.Fatalf("%s inherited another lane's height-change timestamp", lane)
		}
	}
	var wg sync.WaitGroup
	for _, lane := range []string{"sha256", "scrypt", "kawpow"} {
		wg.Add(1)
		go func(l string) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				s.checkTemplateChanged(l)
			}
		}(lane)
	}
	wg.Wait()
}

func TestObservedPollingDoesNotStarvePeriodicRenewal(t *testing.T) {
	b := &observationTestBackend{available: true}
	s := NewServerWithConfig(StratumConfig{LogToStderr: true}, b)
	defer s.Stop()
	sess := &session{id: 1, authorized: true, chain: "sha256", jobFrequency: 5 * time.Second, lastJobSent: time.Now().Add(-10 * time.Second), lastShareTime: time.Now()}
	s.sessionsSHA[sess] = struct{}{}
	s.lastUpdateTime = time.Now() // a recent unrelated poll is not proof of a delivered job
	s.forceBroadcastStale("sha256")
	select {
	case task := <-s.jobPool.tasks:
		if task.sess != sess {
			t.Fatal("wrong session queued")
		}
	default:
		t.Fatal("recent poll suppressed stale session renewal")
	}
}

// The restored central broadcast can race an already-authorized session
// changing its address. Exercise real authorize handling with a fenced
// scheduling backend, no live network or synthetic proof authority.
type observingReauthBackend struct{ observationTestBackend }

func (*observingReauthBackend) NodeLocation() common.Location                         { return common.Location{0, 0} }
func (*observingReauthBackend) MiningWorkRevision(types.PowID, common.Address) string { return "" }

func TestObservedBroadcastDuringReauthorization(t *testing.T) {
	b := &observingReauthBackend{}
	s := NewServerWithConfig(StratumConfig{LogToStderr: true, DashboardAccounting: true, VarDiffEnabled: true}, b)
	defer s.Stop()
	client, server := net.Pipe()
	done := make(chan struct{})
	s.activeConns.Add(1)
	go func() { defer close(done); s.handleConn(server, "sha256") }()
	defer func() { client.Close(); <-done }()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	enc, dec := json.NewEncoder(client), json.NewDecoder(client)
	auth := func(address, password string) {
		t.Helper()
		if err := enc.Encode(map[string]interface{}{"id": 1, "method": "mining.authorize", "params": []string{address + ".rig", password}}); err != nil {
			t.Fatal(err)
		}
		var reply struct{ Result bool }
		if err := dec.Decode(&reply); err != nil || !reply.Result {
			t.Fatalf("authorize: %+v %v", reply, err)
		}
	}
	auth("0x00000000000000000000000000000000000000aa", "x")
	s.sessionsMu.RLock()
	var authorized *session
	for sess := range s.sessionsSHA {
		authorized = sess
	}
	s.sessionsMu.RUnlock()
	if authorized == nil {
		t.Fatal("authorized session missing")
	}
	authorized.jobSendMu.Lock()
	authorized.lastSHAJob = &job{id: "prior-identity"}
	authorized.jobSendMu.Unlock()
	auth("0x00800000000000000000000000000000000000bb", "d=10000")
	authorized.jobSendMu.Lock()
	retained := authorized.lastSHAJob
	authorized.jobSendMu.Unlock()
	if retained != nil {
		t.Fatal("reauthorization retained prior identity's SHA continuation")
	}
	stop := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			select {
			case <-stop:
				return
			default:
			}
			s.broadcastJob("sha256", false, false, false)
			s.broadcastJob("sha256", false, false, true)
			s.forceBroadcastStale("sha256")
			s.DashboardAccounting(time.Now())
			time.Sleep(time.Millisecond)
		}
	}()
	defer func() { close(stop); <-finished }()
	for i := 0; i < 3; i++ {
		auth("0x00800000000000000000000000000000000000bb", "d=10000")
		auth("0x00000000000000000000000000000000000000aa", "x")
	}
}

func TestJobDispatchObservationDurations(t *testing.T) {
	start := time.Now()
	task := jobTask{sess: &session{id: 7, chain: "scrypt"}, trigger: jobTrigger{kind: "template_transition", at: start}, queuedAt: start.Add(2 * time.Millisecond)}
	fields := jobDispatchObservation(task, start.Add(5*time.Millisecond), start.Add(12*time.Millisecond), true, nil)
	if fields["queue_wait_ms"] != float64(3) || fields["dispatch_to_completion_ms"] != float64(7) || fields["trigger_to_completion_ms"] != float64(12) || fields["outcome"] != "notified" {
		t.Fatalf("incorrect timing: %v", fields)
	}
}
