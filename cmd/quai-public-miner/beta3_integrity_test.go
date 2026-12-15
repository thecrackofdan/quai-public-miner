package main

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestBeta3PendingTipReplacement(t *testing.T) {
	for _, route := range []string{"by_height", "exact", "unavailable"} {
		t.Run(route, func(t *testing.T) { checkPendingTipReplacement(t, route) })
	}
}

func checkPendingTipReplacement(t *testing.T, route string) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 1)
	beta3Connect(t, n, p, ids[0])
	initial, target := s.chain[beta3Knot+1], s.chain[beta3Knot+2]
	wrong := types.CopyWorkObject(target)
	wrong.Body().SetTransactions([]*types.Transaction{types.NewTx(&types.QuaiTx{ChainID: big.NewInt(1), Value: big.NewInt(1), GasPrice: big.NewInt(1), V: big.NewInt(1), R: big.NewInt(1), S: big.NewInt(1)})})
	if wrong.Hash() != target.Hash() {
		t.Fatal("control changed header identity")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := time.Unix(int64(initial.Time()), 0)
	b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
	round, checkpoints, bad, good, exactGood := 0, 0, 0, 0, 0
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		if _, ok := kind.([]*types.WorkObjectBlockView); ok {
			return nil, nil, errors.New("local probe has no range replies")
		}
		if height, ok := query.(*big.Int); ok && height.Uint64() == target.NumberU64(2) {
			if route != "by_height" || round < 6 {
				bad++
				return wrong.ConvertToBlockView(), nil, nil
			}
			good++
		}
		if hash, ok := query.(common.Hash); ok && len(loc) == common.ZONE_CTX && hash == target.Hash() {
			if route == "exact" && round >= 6 {
				exactGood++
			} else {
				return wrong.ConvertToBlockView(), nil, nil
			}
		}
		return s.reply(ctx, h, id, loc, query, kind)
	}
	err := p.followFrontiers(ctx, f, b, func() error { checkpoints++; return nil }, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
		round++
		if route != "unavailable" && f.get(common.ZONE_CTX, target.Hash()) != nil {
			cancel()
			return nil, context.Canceled
		}
		switch round {
		case 1:
			return beta3Announcement(t, initial), nil
		case 2:
			now = now.Add(4 * time.Second)
			return nil, nil
		case 17:
			cancel()
			return nil, context.Canceled
		default:
			now = now.Add(4 * time.Second)
			return beta3Announcement(t, wrong), nil
		}
	})
	if route != "unavailable" {
		if err != nil || bad < 2 || good+exactGood != 1 || checkpoints != 2 || window.Head().Hash() != target.Hash() ||
			f.get(common.ZONE_CTX, target.Hash()) == nil || round >= 17 {
			t.Fatalf("stock replacement did not settle: bad=%d good=%d ready=%t checkpoints=%d round=%d err=%v", bad, good, b.ready, checkpoints, round, err)
		}
		t.Logf("settled via %s after %d invalid by-height replies, one genuine reply, %d iterations and %d checkpoint writes", route, bad, round, checkpoints)
		return
	}
	if err == nil || !strings.Contains(err.Error(), errFrontierPendingBody.Error()) ||
		!strings.Contains(err.Error(), "unsuccessful opportunity allowance") || good != 0 || b.ready ||
		checkpoints != 1 || f.get(common.ZONE_CTX, target.Hash()) != nil {
		t.Fatalf("expected bounded refusal: bad=%d good=%d ready=%t checkpoints=%d err=%v", bad, good, b.ready, checkpoints, err)
	}
	t.Logf("invalid duplicates stayed fenced until refusal: %v", err)
}

func TestBeta3FinalDispatchCeilingSettlesVerifiedCandidates(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	ctx := context.Background()
	var earlier, later *types.WorkObject
	for height := uint64(beta3Knot + 2); height < beta3Knot+18; height++ {
		if order, err := f.order(s.chain[height]); err == nil && order == common.REGION_CTX {
			earlier, later = s.chain[height-1], s.chain[height]
			break
		}
	}
	if later == nil {
		t.Fatal("no Region stock successor")
	}
	if err := f.followPath(ctx, earlier, s.fetch); err != nil {
		t.Fatal(err)
	}
	n, p, ids := beta3MockPeers(t, 1)
	beta3Connect(t, n, p, ids[0])
	r := newFrontierRecovery(time.Now(), window.Head())
	r.finalDispatches = 79
	r.candidates[earlier.Hash()] = &recoveryCandidate{}
	r.candidates[later.Hash()] = &recoveryCandidate{}
	p.request = s.reply
	b := &miningBackend{window: window, now: time.Now, timing: &frontierTiming{}}
	err := p.finalRecovery(ctx, f, b, r, []*types.WorkObject{earlier, later}, func(h common.Hash) { delete(r.candidates, h) }, "review probe")
	if err != nil || r.finalDispatches != 80 || f.get(2, earlier.Hash()) == nil ||
		f.get(2, later.Hash()) == nil || len(r.candidates) != 0 || r.attempts != 1 {
		t.Fatalf("wanted one network attempt and local settlement: dispatches=%d attempts=%d pending=%d err=%v", r.finalDispatches, r.attempts, len(r.candidates), err)
	}
	// Simulate another episode already at the cap, with one verified and one
	// unavailable path. The refusal must identify the genuinely unresolved path.
	unresolved := s.chain[later.NumberU64(2)+2]
	r = newFrontierRecovery(time.Now(), window.Head())
	r.finalDispatches = recoveryFinalDispatch
	r.candidates[earlier.Hash()] = &recoveryCandidate{}
	r.candidates[unresolved.Hash()] = &recoveryCandidate{}
	err = p.finalRecovery(ctx, f, b, r, []*types.WorkObject{earlier, unresolved}, func(h common.Hash) { delete(r.candidates, h) }, "dispatch cap")
	var review *reviewedFrontierError
	if !errors.As(err, &review) || review.hash != unresolved.Hash() || r.finalDispatches != 80 ||
		len(r.candidates) != 1 || r.attempts != 0 || b.ready {
		t.Fatalf("wanted only unresolved path refused: dispatches=%d attempts=%d pending=%d err=%v", r.finalDispatches, r.attempts, len(r.candidates), err)
	}
}

func TestBeta3ExactReplacementPropagatesHardRefusal(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 1)
	beta3Connect(t, n, p, ids[0])
	p.request = s.reply
	tip := s.chain[beta3Knot+1]
	r := newFrontierRecovery(time.Now(), window.Head())
	state := &recoveryCandidate{tipBodyRejected: true}
	r.candidates[tip.Hash()] = state
	want := errors.New("pending observation budget exhausted")
	r.replaceTip = func(genuine *types.WorkObject) (int, error) {
		if genuine.Hash() != tip.Hash() {
			t.Fatal("replacement was not identity-bound")
		}
		return unscreenedOrder, frontierRecoveryRequired(genuine, want)
	}
	ctx, cancel := r.work(context.Background(), time.Now, false)
	defer cancel()
	err := p.tryRecovery(ctx, f, r, tip, unscreenedOrder, func(common.Hash) {
		t.Fatal("hard refusal settled a candidate")
	})
	var refusal *reviewedFrontierError
	if !errors.Is(err, want) || !errors.As(err, &refusal) || refusal.hash != tip.Hash() ||
		r.attempts != 1 || r.ordinaryDispatches != 1 || f.get(common.ZONE_CTX, tip.Hash()) != nil {
		t.Fatalf("hard replacement refusal was absorbed: attempts=%d dispatches=%d err=%v", r.attempts, r.ordinaryDispatches, err)
	}
}
