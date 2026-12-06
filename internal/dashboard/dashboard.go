// SPDX-License-Identifier: GPL-3.0-only

// Package dashboard exposes process-local, read-only mining telemetry.
package dashboard

import (
	"embed"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dominant-strategies/go-quai/internal/stockpilot"
	"github.com/dominant-strategies/go-quai/stratum"
	"golang.org/x/net/netutil"
)

//go:embed web/*
var assets embed.FS

const HistoryLimit = 120

type Frontier struct {
	Prime  uint64 `json:"prime"`
	Region uint64 `json:"region"`
	Zone   uint64 `json:"zone"`
}

type Point struct {
	Unix     int64      `json:"unix"`
	RSSBytes uint64     `json:"rss_bytes"`
	Accepted uint64     `json:"accepted"`
	Rejected uint64     `json:"rejected"`
	Hashrate [3]float64 `json:"hashrate"`
}

type Snapshot struct {
	Endpoints              [3]string                                  `json:"stratum_endpoints"`
	Activity               []stockpilot.Activity                      `json:"activity"`
	WorkerHistoryEvictions uint64                                     `json:"worker_history_evictions"`
	Version                string                                     `json:"version"`
	UptimeSeconds          int64                                      `json:"uptime_seconds"`
	PeerCount              int                                        `json:"peer_count"`
	Frontier               *Frontier                                  `json:"frontier,omitempty"`
	Status                 string                                     `json:"status"`
	IssuanceReady          bool                                       `json:"issuance_ready"`
	LocalReady             bool                                       `json:"local_ready"`
	Unresolved             int                                        `json:"unresolved"`
	Publication            string                                     `json:"publication_mode"`
	Totals                 map[string]stratum.ShareAccountingSnapshot `json:"totals"`
	Workers                []stratum.DashboardWorker                  `json:"workers"`
	Outcomes               map[string]stockpilot.Counters             `json:"publication"`
	CPUPercent             float64                                    `json:"cpu_percent_one_core"`
	RSSBytes               uint64                                     `json:"rss_bytes"`
	History                []Point                                    `json:"history"`
}

type dashboard struct {
	body    atomic.Pointer[[]byte]
	history [HistoryLimit]Point
	next    int
	count   int
}

// sample has one owner. Handlers only read the immutable encoded snapshot.
func (d *dashboard) sample(data Snapshot, now time.Time) {
	point := Point{Unix: now.Unix(), RSSBytes: data.RSSBytes}
	for _, count := range data.Totals {
		point.Accepted += count.Accepted
		point.Rejected += count.Rejected
	}
	for _, w := range data.Workers {
		switch w.Algorithm {
		case "sha256":
			point.Hashrate[0] += w.Estimated
		case "scrypt":
			point.Hashrate[1] += w.Estimated
		case "kawpow":
			point.Hashrate[2] += w.Estimated
		}
	}
	d.history[d.next] = point
	d.next = (d.next + 1) % HistoryLimit
	d.count = min(d.count+1, HistoryLimit)
	data.History = make([]Point, d.count)
	for i := range data.History {
		data.History[i] = d.history[(d.next+HistoryLimit-d.count+i)%HistoryLimit]
	}
	if body, err := json.Marshal(data); err == nil {
		d.body.Store(&body)
	}
}

func (d *dashboard) serve(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	if !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback() {
		http.Error(w, "dashboard requires a local Host", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "read-only dashboard", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'")
	switch r.URL.Path {
	case "/api/v1/telemetry":
		if data := d.body.Load(); data != nil {
			w.Header().Set("Content-Type", "application/json")
			w.Write(*data)
		} else {
			http.Error(w, "telemetry warming up", http.StatusServiceUnavailable)
		}
	case "/", "/style.css", "/app.js":
		path := r.URL.Path
		if path == "/" {
			path = "/index.html"
		}
		body, _ := assets.ReadFile("web" + path)
		mime := map[string]string{"/index.html": "text/html", "/style.css": "text/css", "/app.js": "text/javascript"}
		w.Header().Set("Content-Type", mime[path]+"; charset=utf-8")
		w.Write(body)
	default:
		http.NotFound(w, r)
	}
}

// Start accepts explicit loopback IPs. A blank address disables both the
// listener and sampler. Its returned cleanup function is idempotent.
func Start(address string, read func() Snapshot) (string, func(), error) {
	noop := func() {}
	if address == "" {
		return "", noop, nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return "", noop, errors.New("dashboard listener requires an explicit loopback IP and port")
	}
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return "", noop, err
	}
	d := &dashboard{}
	srv := &http.Server{Handler: http.HandlerFunc(d.serve), ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second, IdleTimeout: 10 * time.Second,
		MaxHeaderBytes: 8 << 10}
	stop, sampled, served := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(served)
		if err := srv.Serve(netutil.LimitListener(ln, 16)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("local dashboard HTTP stopped: %v", err)
		}
	}()
	go func() {
		defer close(sampled)
		defer func() {
			if failure := recover(); failure != nil {
				log.Print("local dashboard sampler stopped after an internal error")
			}
		}()
		d.sample(read(), time.Now())
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				d.sample(read(), now)
			case <-stop:
				return
			case <-served:
				return
			}
		}
	}()
	var once sync.Once
	return ln.Addr().String(), func() {
		once.Do(func() {
			close(stop)
			_ = srv.Close()
			_ = ln.Close()
			<-served
			<-sampled
		})
	}, nil
}
