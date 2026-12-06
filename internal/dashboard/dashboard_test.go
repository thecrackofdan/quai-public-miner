package dashboard

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"
)

func TestReadOnlySnapshotAndBoundedHistory(t *testing.T) {
	d := &dashboard{}
	for i := 0; i < HistoryLimit+11; i++ {
		d.sample(Snapshot{Version: "test", UptimeSeconds: int64(i), RSSBytes: uint64(i)}, time.Unix(int64(i), 0))
	}
	get := func(method, target, host string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, nil)
		r.Host = host
		w := httptest.NewRecorder()
		d.serve(w, r)
		return w
	}
	w := get("GET", "/api/v1/telemetry", "127.0.0.1:8090")
	var data Snapshot
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil ||
		len(data.History) != HistoryLimit || data.History[0].RSSBytes != 11 || data.History[HistoryLimit-1].RSSBytes != HistoryLimit+10 {
		t.Fatalf("cached history is invalid (HTTP %d, %d points)", w.Code, len(data.History))
	}
	if w := get("POST", "/api/v1/telemetry", "127.0.0.1"); w.Code != 405 {
		t.Fatal("mutation method was accepted")
	}
	if w := get("GET", "/api/v1/telemetry", "untrusted.example"); w.Code != 403 {
		t.Fatal("foreign Host was accepted")
	}
	for _, path := range []string{"/", "/style.css", "/app.js"} {
		if w := get("GET", path, "localhost"); w.Code != 200 || w.Header().Get("Content-Security-Policy") == "" {
			t.Fatalf("embedded asset or CSP missing for %s", path)
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 2*HistoryLimit; i++ {
			d.sample(Snapshot{Version: "test"}, time.Now())
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 2*HistoryLimit; i++ {
			w := get("GET", "/api/v1/telemetry", "[::1]:8090")
			var data Snapshot
			if json.Unmarshal(w.Body.Bytes(), &data) != nil || len(data.History) > HistoryLimit {
				t.Error("read observed a corrupt or unbounded snapshot")
			}
		}
	}()
	wg.Wait()
}

func TestListenerDisabledAndShutdown(t *testing.T) {
	addr, stop, err := Start("", func() Snapshot { panic("disabled sampler ran") })
	if addr != "" || err != nil {
		t.Fatal("disabled dashboard did not return cleanly", err)
	}
	stop()
	if _, _, err := Start("0.0.0.0:0", func() Snapshot { return Snapshot{} }); err == nil {
		t.Fatal("non-loopback listener was accepted")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		if os.Getenv("QUAI_DASHBOARD_REQUIRE_TCP") == "1" {
			t.Fatalf("required loopback listener unavailable: %v", err)
		}
		t.Skipf("loopback listener unavailable: %v", err)
	}
	endpoint := ln.Addr().String()
	ln.Close()
	addr, stop, err = Start(endpoint, func() Snapshot { return Snapshot{Version: "test"} })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(2 * time.Second)
	for {
		res, err := client.Get("http://" + addr + "/api/v1/telemetry")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode == 200 {
			break
		}
		if res.StatusCode != 503 || time.Now().After(deadline) {
			t.Fatal(res.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		conn.Close()
		t.Fatal("listener survived shutdown")
	}
}
