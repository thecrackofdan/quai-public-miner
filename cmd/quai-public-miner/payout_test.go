// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/p2p/pb"
	"github.com/dominant-strategies/go-quai/stratum"
	"google.golang.org/protobuf/proto"
)

// Uses the verified anchored archive from the standalone qualification,
// with the historical clock rather than bypassing freshness or signatures.
func TestMixedLedgerPayoutArchive(t *testing.T) {
	dir := os.Getenv("QUAI_PUBLIC_TEST_ARCHIVE")
	if dir == "" {
		t.Skip("set QUAI_PUBLIC_TEST_ARCHIVE to a verified anchored archive")
	}
	files, err := filepath.Glob(filepath.Join(dir, "header-2-*.pb"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	seen := make(map[common.Hash]bool)
	var history []*types.WorkObject
	for _, path := range files {
		wire, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		msg, err := pb.DecodeQuaiMessage(wire)
		if err != nil {
			t.Fatal(err)
		}
		_, value, err := pb.DecodeQuaiResponse(msg.GetResponse())
		if err != nil {
			t.Fatal(err)
		}
		work := value.(*types.WorkObjectHeaderView).WorkObject
		if !seen[work.Hash()] {
			history = append(history, work)
			seen[work.Hash()] = true
		}
	}
	if len(history) != core.PublicMiningBootstrapDepth+2 {
		t.Fatalf("unexpected archive history length %d", len(history))
	}
	window := core.NewPublicMiningWindow()
	defer window.Close()
	anchor, child := history[len(history)-2], history[len(history)-1]
	if err := window.Bootstrap(history[:len(history)-1], anchor.Hash()); err != nil {
		t.Fatal(err)
	}
	if err := window.Advance(child, nil); err != nil {
		t.Fatal(err)
	}
	quai := common.HexToAddress("0x00000000000000000000000000000000000000aa", zone)
	qi := common.HexToAddress("0x00800000000000000000000000000000000000bb", zone)
	b := &miningBackend{window: window, ready: true, templates: make(map[types.PowID]*types.AuxTemplate)}
	for _, pow := range []types.PowID{types.SHA_BCH, types.Scrypt, types.Kawpow} {
		t.Run(pow.String(), func(t *testing.T) {
			wire, err := os.ReadFile(filepath.Join(dir, "template-"+pow.String()+".pb"))
			if err != nil {
				t.Fatal(err)
			}
			var packet types.ProtoAuxTemplate
			var template types.AuxTemplate
			if err := proto.Unmarshal(wire, &packet); err != nil {
				t.Fatal(err)
			}
			if err := template.ProtoDecode(&packet); err != nil {
				t.Fatal(err)
			}
			b.templates[pow] = &template
			now := time.Unix(int64(max(template.SignatureTime(), uint32(child.Time()))), 0)
			b.now = func() time.Time { return now }
			obs, available := b.ObserveMiningTemplate(pow)
			if !available || obs.QuaiParent != child.Hash() || obs.QuaiHeight != child.NumberU64(common.ZONE_CTX)+1 ||
				obs.DonorParent != common.Hash(template.PrevHash()) || obs.DonorHeight != template.Height() ||
				obs.Revision != common.Hash(template.Hash()) || obs.SignedTime != template.SignatureTime() {
				t.Fatalf("observation mismatch: %+v available=%t", obs, available)
			}
			// Observation itself conveys no mining authority or payout.
			if _, err := b.GetPendingHeader(pow, common.Address{}, nil, 0); err == nil {
				t.Fatal("observation permitted dummy payout work")
			}
			b.ready = false
			if _, available := b.ObserveMiningTemplate(pow); available {
				t.Fatal("fenced frontier advertised available work")
			}
			b.ready = true
			missing := b.templates[pow]
			delete(b.templates, pow)
			if _, available := b.ObserveMiningTemplate(pow); available {
				t.Fatal("missing lane advertised available work")
			}
			b.templates[pow] = missing
			first, _, submit, err := b.GetPendingHeaderForAttributedSubmission(pow, quai, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			second, _, submitQi, err := b.GetPendingHeaderForAttributedSubmission(pow, qi, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			if !first.PrimaryCoinbase().Equal(quai) || !second.PrimaryCoinbase().Equal(qi) {
				t.Fatal("issued work did not retain the requested payout")
			}
			if first.SealHash() == second.SealHash() {
				t.Fatal("different ledger payouts share a seal")
			}
			for _, work := range []*types.WorkObject{first, second} {
				aux := work.AuxPow()
				want := work.SealHash()
				if pow == types.Scrypt {
					want = types.CreateAuxMerkleRoot(common.Hash(aux.AuxPow2()), want)
				}
				got, err := types.ExtractSealHashFromCoinbase(types.ExtractScriptSigFromCoinbaseTx(aux.Transaction()))
				if err != nil || got != want {
					t.Fatalf("donor coinbase does not commit to payout seal: %v", err)
				}
				if aux.Header().MerkleRoot() != types.CalculateMerkleRoot(pow, aux.Transaction(), aux.MerkleBranch()) {
					t.Fatal("donor merkle root does not commit to coinbase")
				}
			}
			for _, err := range []error{submit(second, stratum.MiningAttribution{}), submitQi(first, stratum.MiningAttribution{})} {
				if err == nil || !strings.Contains(err.Error(), "exact issued seal") {
					t.Fatalf("cross-payout submission was not rejected at issued identity: %v", err)
				}
			}
			for _, invalid := range []common.Address{{}, common.Zero, common.HexToAddress("0x10800000000000000000000000000000000000bb", zone)} {
				if _, err := b.GetPendingHeader(pow, invalid, nil, 0); err == nil {
					t.Fatal("accepted invalid payout")
				}
			}
			again, err := b.GetPendingHeader(pow, quai, nil, 0)
			if err != nil || again.SealHash() != first.SealHash() {
				t.Fatalf("interleaved payout changed first worker's job: %v", err)
			}
			b.now = func() time.Time { return now.Add(16 * time.Second) }
			if _, available := b.ObserveMiningTemplate(pow); available {
				t.Fatal("expired donor advertised available work")
			}
			if _, err := b.GetPendingHeader(pow, qi, nil, 0); err == nil {
				t.Fatal("issued Qi work from expired template")
			}
		})
	}
}

// All paths terminate during configuration validation, before opening sockets.
func TestLegacyPayoutCLI(t *testing.T) {
	oldFlags, oldArgs := flag.CommandLine, os.Args
	t.Cleanup(func() { flag.CommandLine, os.Args = oldFlags, oldArgs })
	base := []string{"-prime-knot-zone-height", "100", "-prime-knot-hash", "0x" + strings.Repeat("1", 64)}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"omitted", nil, "require at least one explicit Stratum listener"},
		{"legacy Quai", []string{"-payout", "0x00000000000000000000000000000000000000aa"}, "require at least one explicit Stratum listener"},
		{"legacy Qi", []string{"-payout", "0x00800000000000000000000000000000000000bb"}, "require at least one explicit Stratum listener"},
		{"invalid legacy", []string{"-payout", "bad", "-sha", "127.0.0.1:24333"}, "invalid legacy Zone 0,0 payout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flag.CommandLine = flag.NewFlagSet("quai-public-miner", flag.ContinueOnError)
			flag.CommandLine.SetOutput(io.Discard)
			os.Args = append(append([]string{"quai-public-miner"}, base...), tc.args...)
			if err := run(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// Provide otherwise valid startup arguments; the intentional identity failure
// occurs after all payout/listener checks and before opening public networking.
func TestStartupWithoutPayoutReachesIdentityValidation(t *testing.T) {
	oldFlags, oldArgs := flag.CommandLine, os.Args
	t.Cleanup(func() { flag.CommandLine, os.Args = oldFlags, oldArgs })
	flag.CommandLine = flag.NewFlagSet("quai-public-miner", flag.ContinueOnError)
	flag.CommandLine.SetOutput(io.Discard)
	os.Args = []string{"quai-public-miner", "-prime-knot-zone-height", "100", "-prime-knot-hash", "0x" + strings.Repeat("1", 64),
		"-sha", "127.0.0.1:24333", "-identity-file", filepath.Join(t.TempDir(), "missing-parent", "key"), "-publish-stock-workshares", "-sustained-publication"}
	if err := run(); err == nil || !strings.Contains(err.Error(), "load public peer identity") {
		t.Fatalf("startup without payout stopped at unexpected gate: %v", err)
	}
}
