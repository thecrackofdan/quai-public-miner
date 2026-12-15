package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	"google.golang.org/protobuf/proto"
)

const (
	checkpointLimit = 32 << 20
	checkpointFile  = "verified-window.json"
	proposalFile    = "proposal.txt"
)

// Recovery files and temporary names are reserved even in another invocation's
// directory. Non-recovery writers must never use them as output names.
func checkNonRecoveryOutput(path string) error {
	name := filepath.Base(path)
	switch {
	case name == checkpointFile, name == reviewRequiredFile, name == proposalFile,
		strings.HasPrefix(name, ".verified-"), strings.HasPrefix(name, ".review-required-"):
		return errors.New("output name is reserved for recovery state")
	default:
		return nil
	}
}

type checkpointContextObject struct {
	Context int    `json:"context"`
	Body    []byte `json:"block_view"`
}

// Persist the bounded verified context for inspection. Startup still requires
// an explicitly reviewed anchor. A local file cannot silently advance trust.
func saveCheckpoint(dir string, anchor common.Hash, height uint64, history []*types.WorkObject) error {
	return saveFrontierCheckpoint(dir, anchor, height, history, nil)
}

func saveFrontierCheckpoint(dir string, anchor common.Hash, height uint64, history []*types.WorkObject, frontier *publicFrontier) error {
	if len(history) == 0 || len(history) > core.PublicMiningHistory {
		return errors.New("verified checkpoint is outside its header count bound")
	}
	state := struct {
		Genesis       common.Hash               `json:"genesis"`
		Anchor        common.Hash               `json:"reviewed_anchor"`
		AnchorHeight  uint64                    `json:"reviewed_anchor_height"`
		Headers       [][]byte                  `json:"stock_header_views"`
		Frontier      *[3]common.Hash           `json:"selected_frontier,omitempty"`
		Entropy       string                    `json:"frontier_entropy,omitempty"`
		RecoveryFloor uint64                    `json:"frontier_recovery_floor,omitempty"`
		Objects       int                       `json:"retained_context_objects,omitempty"`
		WireBytes     int                       `json:"retained_context_wire_bytes,omitempty"`
		ContextBodies []checkpointContextObject `json:"retained_context_views,omitempty"`
	}{Genesis: genesis, Anchor: anchor, AnchorHeight: height}
	if frontier != nil {
		heads, entropy := frontier.selector.Best()
		if heads[2] != history[len(history)-1].Hash() {
			return errors.New("checkpoint selection changed")
		}
		state.Frontier, state.Entropy = &heads, entropy.String()
		state.RecoveryFloor = frontier.floor
		state.Objects, state.WireBytes = len(frontier.objects), frontier.bytes
		keys := make([]frontierKey, 0, len(frontier.objects))
		for key := range frontier.objects {
			keys = append(keys, key)
		}
		slices.SortFunc(keys, func(a, b frontierKey) int {
			if a.ctx != b.ctx {
				return a.ctx - b.ctx
			}
			return bytes.Compare(a.hash[:], b.hash[:])
		})
		for _, key := range keys {
			view, err := frontier.objects[key].work.ConvertToBlockView().ProtoEncode()
			if err != nil {
				return err
			}
			wire, err := proto.Marshal(view)
			if err != nil {
				return err
			}
			state.ContextBodies = append(state.ContextBodies, checkpointContextObject{Context: key.ctx, Body: wire})
		}
	}
	var payloadBytes int
	for _, h := range history {
		view, err := h.ConvertToHeaderView().ProtoEncode()
		if err != nil {
			return err
		}
		wire, err := proto.Marshal(view)
		if err != nil {
			return err
		}
		payloadBytes += len(wire)
		if payloadBytes > checkpointLimit/2 {
			return errors.New("verified checkpoint is over its byte budget")
		}
		state.Headers = append(state.Headers, wire)
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if len(raw) > checkpointLimit {
		return errors.New("verified frontier checkpoint is over its byte budget")
	}
	f, err := os.CreateTemp(dir, ".verified-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(raw); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, checkpointFile)); err != nil {
		return err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}
