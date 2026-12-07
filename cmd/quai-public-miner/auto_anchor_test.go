package main

import (
	"context"
	"errors"
	"flag"
	"github.com/dominant-strategies/go-quai/core/types"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
)

func TestAutomaticHintPolicy(t *testing.T) {
	a := startHint{hash: common.Hash{1}, primeHeight: 100, zoneHeight: 0}
	b := startHint{hash: common.Hash{2}, primeHeight: 101, zoneHeight: 1001}
	c := startHint{hash: common.Hash{3}, primeHeight: 102, zoneHeight: 1003}
	for _, tc := range []struct {
		name  string
		hints []startHint
		want  bool
	}{
		{"none", nil, false}, {"one", []startHint{a}, true}, {"sequential", []startHint{c, a, b}, true},
		{"same_height_conflict", []startHint{a, {hash: common.Hash{4}, primeHeight: 100, zoneHeight: 1000}}, false},
		{"invalid", []startHint{{primeHeight: 100}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := orderedAutomaticHints(tc.hints)
			if (err == nil) != tc.want {
				t.Fatalf("got %v %v", got, err)
			}
			if tc.want && got[0] != a {
				t.Fatal("bootstrap order must start at oldest verified candidate, not highest")
			}
		})
	}
}

func TestAutomaticHintResolutionMissingAndStale(t *testing.T) {
	h := startHint{hash: common.Hash{1}, primeHeight: 100}
	missing := errors.New("missing exact Prime context")
	fetch := func(context.Context, int, common.Hash, uint64) (*types.WorkObject, error) { return nil, missing }
	review := func(context.Context, uint64, common.Hash) (*types.WorkObject, error) {
		t.Fatal("review must not run on unresolved Zone height")
		return nil, nil
	}
	if _, err := resolveAutomaticKnot(context.Background(), h, fetch, review, time.Now); !errors.Is(err, missing) {
		t.Fatalf("expected missing witness: %v", err)
	}
	w := types.EmptyZoneWorkObject()
	w.SetNumber(big.NewInt(100), common.PRIME_CTX)
	w.SetNumber(big.NewInt(1000), common.ZONE_CTX)
	w.WorkObjectHeader().SetTime(uint64(time.Now().Add(-10 * time.Minute).Unix()))
	h = startHint{w.Hash(), 100, 1000}
	review = func(context.Context, uint64, common.Hash) (*types.WorkObject, error) { return w, nil }
	if _, err := resolveAutomaticKnot(context.Background(), h, fetch, review, time.Now); err == nil {
		t.Fatal("stale origin accepted")
	}
}

func TestAutomaticRecoveryRefusal(t *testing.T) {
	dir := t.TempDir()
	if err := checkAutomaticRecovery(dir); err != nil {
		t.Fatal(err)
	}
	if err := recordReviewRequired(dir); err != nil {
		t.Fatal(err)
	}
	if err := checkAutomaticRecovery(dir); err == nil {
		t.Fatal("recovery marker ignored")
	}
	if err := clearReviewRequired(dir); err != nil {
		t.Fatal(err)
	}
	if err := checkAutomaticRecovery(dir); err != nil {
		t.Fatal(err)
	}
}

func TestAutomaticCheckpointFloor(t *testing.T) {
	dir := t.TempDir()
	if floor, err := automaticFloor(dir); err != nil || floor != 0 {
		t.Fatalf("%d %v", floor, err)
	}
	path := filepath.Join(dir, "verified-window.json")
	if err := os.WriteFile(path, []byte(`{"genesis":"`+genesis.Hex()+`","reviewed_anchor":"`+(common.Hash{1}).Hex()+`","reviewed_anchor_height":1000,"frontier_recovery_floor":1050}`), 0600); err != nil {
		t.Fatal(err)
	}
	if floor, err := automaticFloor(dir); err != nil || floor != 1050 {
		t.Fatalf("%d %v", floor, err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := automaticFloor(dir); err == nil {
		t.Fatal("nonprivate checkpoint accepted")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := automaticFloor(dir); err == nil {
		t.Fatal("invalid checkpoint allowed")
	}
}

func TestAutomaticCLIValidation(t *testing.T) {
	oldFlags, oldArgs := flag.CommandLine, os.Args
	t.Cleanup(func() { flag.CommandLine, os.Args = oldFlags, oldArgs })
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		flags []string
		want  string
	}{
		{[]string{"-auto-anchor"}, "private checkpoint"},
		{[]string{"-auto-anchor", "-prime-knot-zone-height", "100"}, "mutually exclusive"},
		{[]string{"-auto-anchor", "-discover-anchor", dir}, "mutually exclusive"},
		{[]string{"-auto-anchor", "-checkpoint-dir", dir}, "at least one explicit Stratum"},
	} {
		flag.CommandLine = flag.NewFlagSet("auto-test", flag.ContinueOnError)
		flag.CommandLine.SetOutput(io.Discard)
		os.Args = append([]string{"quai-public-miner"}, tc.flags...)
		if err := run(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v: %v want %s", tc.flags, err, tc.want)
		}
	}
	if err := recordReviewRequired(dir); err != nil {
		t.Fatal(err)
	}
	flag.CommandLine = flag.NewFlagSet("auto-test", flag.ContinueOnError)
	flag.CommandLine.SetOutput(io.Discard)
	os.Args = []string{"quai-public-miner", "-auto-anchor", "-checkpoint-dir", dir}
	if err := run(); err == nil || !strings.Contains(err.Error(), "reviewed frontier required") {
		t.Fatal(err)
	}
}

func TestAutomaticVerifiedAncestryRejectsConflictAndMissingParent(t *testing.T) {
	f := &publicFrontier{objects: make(map[frontierKey]frontierObject)}
	makeNode := func(height uint64, parent *types.WorkObject, stamp uint64) *types.WorkObject {
		w := types.EmptyZoneWorkObject()
		w.SetNumber(new(big.Int).SetUint64(height), common.PRIME_CTX)
		w.SetNumber(new(big.Int).SetUint64(height), common.ZONE_CTX)
		if parent != nil {
			w.SetParentHash(parent.Hash(), common.PRIME_CTX)
			w.SetParentHash(parent.Hash(), common.ZONE_CTX)
		}
		w.WorkObjectHeader().SetTime(stamp)
		return w
	}
	a := makeNode(100, nil, 100)
	unrelated := makeNode(100, nil, 101)
	b := makeNode(101, a, 102)
	c := makeNode(102, b, 103)
	fork := makeNode(101, unrelated, 104)
	for _, w := range []*types.WorkObject{a, unrelated, b, c, fork} {
		f.objects[frontierKey{common.PRIME_CTX, w.Hash()}] = frontierObject{work: w}
		f.objects[frontierKey{common.ZONE_CTX, w.Hash()}] = frontierObject{work: w}
	}
	for _, axis := range []int{common.PRIME_CTX, common.ZONE_CTX} {
		if !verifiedAncestor(f, axis, a, c) {
			t.Fatalf("axis %d: sequential chain refused", axis)
		}
		if verifiedAncestor(f, axis, a, fork) {
			t.Fatalf("axis %d: conflicting branch accepted", axis)
		}
		delete(f.objects, frontierKey{axis, b.Hash()})
		if verifiedAncestor(f, axis, a, c) {
			t.Fatalf("axis %d: missing intermediate ancestor accepted", axis)
		}
	}
}
