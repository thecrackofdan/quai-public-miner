// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"context"
	"os"
	"testing"
)

func TestReadOnlyStartupDiscovery(t *testing.T) {
	dir := os.Getenv("QUAI_STARTUP_PROPOSAL_DIR")
	if dir == "" {
		t.Skip("explicit read-only host discovery")
	}
	if err := discoverAnchor(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
}
