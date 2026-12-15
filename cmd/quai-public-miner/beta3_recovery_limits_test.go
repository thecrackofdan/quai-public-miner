package main

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/params"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestBeta3CandidatePendingBytesIndependentOfCount(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	_, p, _ := beta3MockPeers(t, 0)
	p.request = func(context.Context, host.Host, peer.ID, common.Location, any, any) (any, []byte, error) {
		t.Fatal("request dispatched without a source")
		return nil, nil, errors.New("unreachable")
	}
	const initial = beta3Knot + 1
	now := time.Unix(int64(s.chain[initial].Time()), 0)
	b := &miningBackend{window: window, now: func() time.Time { return now }, timing: &frontierTiming{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The stock seals and headers remain authentic. The synthetic untrusted
	// bodies screen as observations and are never eligible to be admitted.
	padding := types.NewTx(&types.QuaiTx{ChainID: big.NewInt(1), Value: big.NewInt(1), GasPrice: big.NewInt(1), V: big.NewInt(1), R: big.NewInt(1), S: big.NewInt(1), Data: make([]byte, 5<<19)})
	step, total := 0, 0
	err := p.followFrontiers(ctx, f, b, func() error { return nil }, func() error { return nil }, func(context.Context) (*pubsub.Message, error) {
		step++
		if step == 1 {
			return beta3Announcement(t, s.chain[initial]), nil
		}
		if step > 9 {
			cancel()
			return nil, context.Canceled
		}
		w := types.CopyWorkObject(s.chain[initial+uint64(step)])
		w.Body().SetTransactions([]*types.Transaction{padding})
		now = time.Unix(int64(w.Time()), 0)
		msg := beta3Announcement(t, w)
		if len(msg.Data) >= params.MaxGossipsubPacketSize || w.Hash() != s.chain[initial+uint64(step)].Hash() {
			t.Fatal("padded observation exceeded wire cap or changed stock identity")
		}
		total += len(msg.Data)
		return msg, nil
	})
	if err == nil || !strings.Contains(err.Error(), "pending observation budget exhausted") ||
		step != 9 || total <= frontierBytes || window.Head().NumberU64(2) != initial || b.ready {
		t.Fatalf("pending bytes were not refused independently: step=%d wire=%d ready=%t err=%v", step, total, b.ready, err)
	}
}

func TestBeta3CandidateOversizeCheckpointLeavesLastGoodFile(t *testing.T) {
	s := readBeta3Stock(t)
	f, window := s.frontier(t)
	dir := t.TempDir()
	knot := window.Head()
	path := filepath.Join(dir, "verified-window.json")
	if err := saveFrontierCheckpoint(dir, knot.Hash(), beta3Knot, window.Headers(), f); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Synthetic serialization input. Each component stays below its own raw
	// limit while their base64 JSON representation exceeds the final cap.
	graphData := make([]byte, 7<<20)
	for i := uint64(0); i < 2; i++ {
		w := types.EmptyZoneWorkObject()
		w.WorkObjectHeader().SetNonce(types.EncodeNonce(i + 1))
		w.WorkObjectHeader().SetData(graphData)
		if err := f.keep(2, w); err != nil {
			t.Fatal(err)
		}
	}
	header := types.EmptyZoneWorkObject()
	header.WorkObjectHeader().SetData(make([]byte, 12<<20))
	err = saveFrontierCheckpoint(dir, knot.Hash(), beta3Knot, []*types.WorkObject{header, knot}, f)
	if err == nil || !strings.Contains(err.Error(), "verified frontier checkpoint is over its byte budget") {
		t.Fatalf("oversized serialized checkpoint was not refused: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("last good checkpoint changed: %v", err)
	}
}
