package main

import (
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/dominant-strategies/go-quai/stratum"
)

func checkRecoveryNotification(t *testing.T, backend *miningBackend, announced time.Time) {
	t.Helper()
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := probe.Addr().String()
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	server := stratum.NewServerWithConfig(stratum.StratumConfig{KawpowAddr: address, JobWorkerCount: 1}, backend)
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer server.Stop()
	worker, err := net.DialTimeout("tcp4", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	if err := worker.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(worker)
	for i, req := range []struct {
		method string
		params []string
	}{
		{"mining.subscribe", []string{"recovery-fixture"}},
		{"mining.authorize", []string{"0x00000000000000000000000000000000000000aa.fixture", ""}},
	} {
		if err := enc.Encode(map[string]any{"id": i + 1, "method": req.method, "params": req.params}); err != nil {
			t.Fatal(err)
		}
	}
	dec := json.NewDecoder(worker)
	for {
		var reply struct {
			Method string
			Error  json.RawMessage
		}
		if err := dec.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if string(reply.Error) != "" && string(reply.Error) != "null" {
			t.Fatalf("Stratum error: %s", reply.Error)
		}
		if reply.Method == "mining.notify" {
			t.Logf("first successful mining.notify reached isolated loopback worker after %s of fixture time", backend.now().Sub(announced))
			return
		}
	}
}
