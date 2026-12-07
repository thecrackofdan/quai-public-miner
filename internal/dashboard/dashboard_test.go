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

func TestAPIOnlyReadOnlyAndLoopback(t *testing.T) {
	d := &dashboard{}
	d.sample(Snapshot{ProcessID: 42}, time.Now())
	for _, tc := range []struct {
		method, path, host string
		code               int
	}{
		{"GET", "/api/v1/telemetry", "127.0.0.1:3336", 200},
		{"GET", "/", "127.0.0.1:3336", 404},
		{"GET", "/api/payments", "127.0.0.1:3336", 404},
		{"POST", "/api/v1/telemetry", "127.0.0.1:3336", 405},
		{"GET", "/api/v1/telemetry", "foreign.example", 403},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Host = tc.host
		w := httptest.NewRecorder()
		d.serveAPI(w, r)
		if w.Code != tc.code {
			t.Errorf("%+v got %d", tc, w.Code)
		}
	}
	if _, _, _, err := StartWithAPI("", "0.0.0.0:3336", func() Snapshot { return Snapshot{} }); err == nil {
		t.Fatal("nonloopback API allowed")
	}
}

func TestSharedManagementListeners(t *testing.T) {
	ui, api, stop, err := StartWithAPI("127.0.0.1:0", "127.0.0.1:0", func() Snapshot { return Snapshot{ProcessID: 42} })
	if err != nil {
		if os.Getenv("QUAI_DASHBOARD_REQUIRE_TCP") == "1" {
			t.Fatal(err)
		}
		t.Skipf("ephemeral loopback unavailable: %v", err)
	}
	defer stop()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(2 * time.Second)
	for {
		var bodies [2]string
		ready := true
		for i, addr := range []string{ui, api} {
			res, e := client.Get("http://" + addr + "/api/v1/telemetry")
			if e != nil {
				t.Fatal(e)
			}
			var data Snapshot
			e = json.NewDecoder(res.Body).Decode(&data)
			res.Body.Close()
			if res.StatusCode == 503 {
				ready = false
				continue
			}
			if e != nil || res.StatusCode != 200 || data.ProcessID != 42 || len(data.History) != 1 {
				t.Fatalf("invalid snapshot: %v %v", e, data)
			}
			raw, _ := json.Marshal(data)
			bodies[i] = string(raw)
		}
		if ready {
			if bodies[0] != bodies[1] {
				t.Fatal("listeners did not share sampled snapshot")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sampler not ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	for _, addr := range []string{ui, api} {
		if conn, e := net.DialTimeout("tcp", addr, time.Second); e == nil {
			conn.Close()
			t.Fatal("listener survived cleanup")
		}
	}
}
