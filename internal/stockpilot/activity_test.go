// SPDX-License-Identifier: GPL-3.0-only

package stockpilot

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
)

func TestActivityAccurateAndBounded(t *testing.T) {
	p := NewSustained()
	p.EnableActivity()
	for i, lane := range []types.PowID{types.SHA_BCH, types.Scrypt, types.Kawpow} {
		id := common.Hash{byte(i + 1)}
		key := fmt.Sprint(i)
		p.Offer(Candidate{Lane: lane, Identity: id, Observer: Attribution{WorkerKey: key, WorkerName: key, Hash: id, Difficulty: 12}})
		c := <-p.queue
		p.process(context.Background(), c, func(_ Candidate, send func() error) error {
			if i == 1 {
				return errors.New("withheld")
			}
			return send()
		}, func([]byte) error {
			if i == 2 {
				return errors.New("failed")
			}
			return nil
		})
	}
	totals, events, workers, _ := p.DashboardSnapshot([]string{"0", "1", "2"})
	if len(events) != 3 || events[2].Outcome != "published" || events[1].Outcome != "withheld" || events[0].Outcome != "publish error" {
		t.Fatalf("unexpected activity: %+v", events)
	}
	for _, e := range events {
		if e.Inclusion != "unverified" || e.Reward != "unverified" || e.Difficulty != 12 {
			t.Fatal("incorrect reward or proof status")
		}
	}
	if workers["0"].Qualified != 1 || workers["0"].Published != 1 || workers["1"].Published != 0 || totals["SHA_BCH"].Published != 1 {
		t.Fatalf("bad attribution: %+v", workers)
	}
	disabled, _ := New(nil)
	disabled.EnableActivity()
	for i := 0; i < 300; i++ {
		disabled.Offer(Candidate{Lane: types.SHA_BCH, Identity: common.Hash{byte(i)}, Observer: Attribution{WorkerKey: fmt.Sprint(i)}})
	}
	_, entries, _, evictions := disabled.DashboardSnapshot(nil)
	if len(entries) != activityLimit || len(disabled.activity.workers) != workerCounterLimit || evictions == 0 || entries[0].Outcome != "disabled" {
		t.Fatal("unbounded or incorrect disabled history")
	}
}
