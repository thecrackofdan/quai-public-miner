package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestBeta3AdversarialBridgeAuthenticatesParent(t *testing.T) {
	s := readBeta3Stock(t)
	for _, keepFirst := range []bool{false, true} {
		name := "restored_genuine_replies"
		if keepFirst {
			name = "repeated_bad_reply_with_honest_alternate"
		}
		t.Run(name, func(t *testing.T) {
			f, window := s.frontier(t)
			n, p, ids := beta3MockPeers(t, 2)
			badSource := ids[0]
			beta3Connect(t, n, p, badSource)
			const initial = beta3Knot + 1
			genuine := s.chain[11479131]
			competing := s.objects[2][common.HexToHash("0x627e1c606c675e954c707e3791b6f503716a956ea1b800b7d5851fd2ab82c603")]
			alternateParent := s.objects[2][competing.ParentHash(2)]
			inconsistent := types.CopyWorkObject(genuine)
			inconsistent.SetParentHash(alternateParent.Hash(), common.ZONE_CTX)
			if inconsistent.Hash() != genuine.Hash() || inconsistent.SealHash() == genuine.SealHash() ||
				inconsistent.ParentHash(2) == genuine.ParentHash(2) || alternateParent.NumberU64(2) != genuine.NumberU64(2)-1 {
				t.Fatal("fixture does not isolate the KawPoW parent commitment")
			}
			target := s.chain[11479162]
			now := time.Unix(int64(s.chain[initial].Time()), 0)
			b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var step, inconsistentReplies int
			p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
				if _, byHeight := query.(*big.Int); step == 1 && byHeight {
					return nil, nil, errors.New("initial poll unavailable")
				}
				hash, exact := query.(common.Hash)
				_, rangeRequest := kind.([]*types.WorkObjectBlockView)
				if exact && !rangeRequest && loc.Context() == common.ZONE_CTX && id == badSource &&
					hash == genuine.Hash() && (step == 2 || keepFirst) {
					inconsistentReplies++
					return inconsistent.ConvertToBlockView(), nil, nil
				}
				return s.reply(ctx, h, id, loc, query, kind)
			}
			err := p.followFrontiers(ctx, f, b, func() error { return nil }, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
				step++
				switch step {
				case 1:
					return beta3Announcement(t, s.chain[initial]), nil
				case 2:
					now = time.Unix(int64(target.Time()), 0)
					return beta3Announcement(t, target), nil
				case 3:
					if keepFirst {
						beta3Connect(t, n, p, ids[1])
					}
				}
				if window.Head().Hash() == target.Hash() || step >= 17 {
					cancel()
					return nil, context.Canceled
				}
				now = now.Add(4 * time.Second)
				return nil, nil
			})
			if admitted := f.get(2, genuine.Hash()); admitted != nil && admitted.SealHash() != genuine.SealHash() {
				t.Fatal("inconsistent work object was admitted")
			}
			if err != nil || inconsistentReplies == 0 || !b.ready || window.Head().Hash() != target.Hash() {
				t.Fatalf("bounded recovery failed after %d inconsistent replies: height=%d ready=%t err=%v", inconsistentReplies, window.Head().NumberU64(2), b.ready, err)
			}
		})
	}
}

func TestBeta3AdversarialCommitmentAlgorithms(t *testing.T) {
	s := readBeta3Stock(t)
	original := s.chain[beta3Knot]
	for _, pow := range []types.PowID{types.Kawpow, types.SHA_BTC, types.SHA_BCH, types.Scrypt} {
		t.Run(fmt.Sprint(pow), func(t *testing.T) {
			w := types.CopyWorkObject(original)
			h := w.WorkObjectHeader()
			template := original.AuxPow().ConvertToTemplate()
			root := h.SealHash()
			var auxiliary []byte
			if pow == types.Scrypt {
				doge := common.Hash{1}
				root = types.CreateAuxMerkleRoot(doge, root)
				auxiliary = doge.Bytes()
			}
			coinbase := types.NewAuxPowCoinbaseTx(pow, template.Height(), template.CoinbaseOut(), root, template.SignatureTime())
			merkle := types.CalculateMerkleRoot(pow, coinbase, nil)
			donor := types.NewBlockHeader(pow, int32(template.Version()), template.PrevHash(), merkle, template.SignatureTime(), template.Bits(), 0, template.Height())
			h.SetAuxPow(types.NewAuxPow(pow, donor, auxiliary, nil, nil, coinbase))
			if err := core.VerifyPublicMiningCommitment(w); err != nil {
				t.Fatalf("valid stock-format commitment rejected: %v", err)
			}
			w.SetParentHash(common.Hash{2}, common.ZONE_CTX)
			if err := core.VerifyPublicMiningCommitment(w); err == nil {
				t.Fatal("parent outside the donor commitment was accepted")
			}
		})
	}
}

func TestBeta3AdversarialObservationDoesNotSuppressGenuineIdentity(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	n, p, ids := beta3MockPeers(t, 1)
	beta3Connect(t, n, p, ids[0])
	initial := s.chain[beta3Knot+1]
	target := s.chain[beta3Knot+2]
	inconsistent := types.CopyWorkObject(target)
	inconsistent.SetParentHash(common.Hash{1}, common.ZONE_CTX)
	now := time.Unix(int64(target.Time()), 0)
	b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.request = func(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, kind any) (any, []byte, error) {
		_, byHeight := query.(*big.Int)
		_, ranged := kind.([]*types.WorkObjectBlockView)
		if byHeight || ranged {
			return nil, nil, errors.New("optional reply disabled")
		}
		return s.reply(ctx, h, id, loc, query, kind)
	}
	step := 0
	err := p.followFrontiers(ctx, f, b, func() error { return nil }, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
		step++
		switch step {
		case 1:
			return beta3Announcement(t, initial), nil
		case 2:
			return beta3Announcement(t, inconsistent), nil
		case 3:
			return beta3Announcement(t, target), nil
		default:
			cancel()
			return nil, context.Canceled
		}
	})
	if err != nil || !b.ready || window.Head().Hash() != target.Hash() || window.Head().SealHash() != target.SealHash() {
		t.Fatalf("genuine observation was suppressed: ready=%t height=%d err=%v", b.ready, window.Head().NumberU64(2), err)
	}
}
