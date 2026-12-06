// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/params"
)

func TestPeerConfigCLICompatibility(t *testing.T) {
	// Each case exits during validation, before any public networking.
	oldFlags, oldArgs := flag.CommandLine, os.Args
	t.Cleanup(func() { flag.CommandLine, os.Args = oldFlags, oldArgs })
	path := cacheFixturePath(t)
	dir := filepath.Dir(path)
	missing := filepath.Join(dir, "missing")
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"mining defaults", nil, "require reviewed"},
		{"anchor defaults", []string{"-discover-anchor", missing}, "discovery output directory must exist"},
		{"mining rejects cache in checkpoint", []string{"-checkpoint-dir", dir, "-peer-cache-file", path}, "peer cache must be outside"},
		{"anchor rejects cache in proposal", []string{"-discover-anchor", dir, "-peer-cache-file", path}, "peer cache must be outside"},
		{"anchor remains read only", []string{"-discover-anchor", dir, "-publish-stock-workshares"}, "anchor discovery is read-only"},
		{"mining valid hints still needs anchor", []string{"-bootstrap-peer", cacheFixture(t, 1), "-peer-cache-file", path}, "require reviewed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flag.CommandLine = flag.NewFlagSet("quai-public-miner", flag.ContinueOnError)
			flag.CommandLine.SetOutput(io.Discard)
			os.Args = append([]string{"quai-public-miner"}, tc.args...)
			if err := run(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("startup validation returned %v; want %q", err, tc.want)
			}
		})
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("startup config created a cache: %v", err)
	}
	if len(common.BootstrapPeers[params.ColosseumName]) != 3 {
		t.Fatal("released official seed count changed")
	}
}
