// SPDX-License-Identifier: GPL-3.0-only

package stratum

import (
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
)

// A fenced backend records the authorized address passed to the scheduler
// without starting network listeners or issuing synthetic proof authority.
type payoutAuthorizationBackend struct {
	MiningBackend
	requested chan common.Address
}

func (*payoutAuthorizationBackend) NodeLocation() common.Location { return common.Location{0, 0} }
func (b *payoutAuthorizationBackend) MiningWorkRevision(_ types.PowID, address common.Address) string {
	b.requested <- address
	return ""
}

func TestPayoutAuthorization(t *testing.T) {
	backend := &payoutAuthorizationBackend{requested: make(chan common.Address, 16)}
	s := NewServerWithConfig(StratumConfig{LogToStderr: true}, backend)
	t.Cleanup(func() { _ = s.Stop() })
	parent := t
	for _, tc := range []struct {
		username string
		valid    bool
	}{
		{"0x00000000000000000000000000000000000000aa.rig", true},
		{"0x00800000000000000000000000000000000000bb.rig", true},
		{"0x00aa.rig", false},
		{"0x0000000000000000000000000000000000000000.rig", false},
		{"0x10800000000000000000000000000000000000bb.rig", false},
		{"0x00000000000000000000000000000000000000ag.rig", false},
	} {
		t.Run(tc.username, func(t *testing.T) {
			client, server := net.Pipe()
			done := make(chan struct{})
			s.activeConns.Add(1)
			go func() { defer close(done); s.handleConn(server, "sha256") }()
			// Hold authorized workers open until the parent test completes so
			// QUAI and Qi sessions coexist while subsequent workers authorize.
			cleanup := func() { client.Close(); <-done }
			if tc.valid {
				parent.Cleanup(cleanup)
			} else {
				defer cleanup()
			}
			_ = client.SetDeadline(time.Now().Add(3 * time.Second))
			if err := json.NewEncoder(client).Encode(map[string]interface{}{"id": 1, "method": "mining.authorize", "params": []string{tc.username, "x"}}); err != nil {
				t.Fatal(err)
			}
			var response struct{ Result bool }
			if err := json.NewDecoder(client).Decode(&response); err != nil {
				t.Fatal(err)
			}
			if response.Result != tc.valid {
				t.Fatalf("authorization=%t want %t", response.Result, tc.valid)
			}
			if tc.valid {
				select {
				case got := <-backend.requested:
					address, _ := parseUsername(tc.username)
					if !got.Equal(common.HexToAddress(address, backend.NodeLocation())) {
						t.Fatal("scheduler received a different payout")
					}
				case <-time.After(3 * time.Second):
					t.Fatal("authorized payout was not scheduled")
				}
			}
		})
	}
}

func TestMalformedReauthorizationDoesNotReusePayout(t *testing.T) {
	backend := &payoutAuthorizationBackend{requested: make(chan common.Address, 8)}
	s := NewServerWithConfig(StratumConfig{LogToStderr: true}, backend)
	t.Cleanup(func() { _ = s.Stop() })
	client, server := net.Pipe()
	done := make(chan struct{})
	s.activeConns.Add(1)
	go func() { defer close(done); s.handleConn(server, "sha256") }()
	t.Cleanup(func() { client.Close(); <-done })
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	enc, dec := json.NewEncoder(client), json.NewDecoder(client)
	authorize := func(params []interface{}, want bool) {
		t.Helper()
		if err := enc.Encode(map[string]interface{}{"id": 1, "method": "mining.authorize", "params": params}); err != nil {
			t.Fatal(err)
		}
		var response struct{ Result bool }
		if err := dec.Decode(&response); err != nil {
			t.Fatal(err)
		}
		if response.Result != want {
			t.Fatalf("authorize %v = %t, want %t", params, response.Result, want)
		}
	}
	owner := "0x00000000000000000000000000000000000000aa"
	authorize([]interface{}{owner + ".rig", "x"}, true)
	select {
	case got := <-backend.requested:
		if !got.Equal(common.HexToAddress(owner, backend.NodeLocation())) {
			t.Fatal("wrong original payout")
		}
	case <-time.After(time.Second):
		t.Fatal("no original payout")
	}
	authorize(nil, false)
	authorize([]interface{}{123, "x"}, false)
	authorize([]interface{}{nil, "x"}, false)
	authorize([]interface{}{"", "x"}, false)
	select {
	case got := <-backend.requested:
		t.Fatalf("malformed reauthorization scheduled payout %v", got)
	default:
	}
}
