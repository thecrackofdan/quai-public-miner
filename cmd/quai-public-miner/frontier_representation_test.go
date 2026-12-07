// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
)

func TestFrontierRepresentationRequiresReview(t *testing.T) {
	// The admission error is only emitted after independent verification.
	// Every follower path (direct announcement, range, and pending retry)
	// uses this classifier before it can leave competing evidence pending.
	w := types.EmptyZoneWorkObject()
	w.SetNumber(big.NewInt(11511411), common.ZONE_CTX)
	cause := fmt.Errorf("%w: distinct frontier at aggregate entropy 300", errFrontierRepresentation)
	if !hardFrontierLimit(cause) {
		t.Fatal("verified representation failure is indefinitely retryable")
	}
	err := frontierRecoveryRequired(w, cause)
	if !errors.Is(err, errFrontierRepresentation) || !strings.Contains(err.Error(), "reviewed frontier required: Zone height=11511411 hash="+w.Hash().Hex()) {
		t.Fatalf("missing exact terminal recovery identity: %v", err)
	}
	if hardFrontierLimit(errors.New("temporary unavailable witness")) {
		t.Fatal("ordinary retrieval failure incorrectly terminal")
	}
}
