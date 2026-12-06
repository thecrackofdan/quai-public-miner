package stratum

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dominant-strategies/go-quai/workshare/miningdiag"
)

// Each actual read records a stream offset and when the read returned. The
// decoder can consume prefetched data from a previous request. JSON whitespace
// alone is not receipt of a request. An overwritten relevant read is unknown.
type requestRead struct {
	start, lastContent int64
	at                 time.Time
}

type requestReadTiming struct {
	reads        [32]requestRead
	next, count  int
	end, evicted int64
}

func (r *requestReadTiming) add(p []byte, at time.Time) {
	if r.count == len(r.reads) {
		if prior := r.reads[r.next].lastContent; prior > r.evicted {
			r.evicted = prior
		}
	} else {
		r.count++
	}
	r.end += int64(len(p))
	var last int64
	for i := len(p) - 1; i >= 0; i-- {
		switch p[i] {
		case ' ', '\t', '\r', '\n':
			continue
		}
		last = r.end - int64(len(p)-i-1)
		break
	}
	r.reads[r.next] = requestRead{r.end - int64(len(p)), last, at}
	r.next = (r.next + 1) % len(r.reads)
}

func (r *requestReadTiming) first(start, end int64) time.Time {
	if r.evicted > start {
		return time.Time{}
	}
	for i := 0; i < r.count; i++ {
		read := r.reads[(r.next-r.count+len(r.reads)+i)%len(r.reads)]
		if read.start >= end {
			break
		}
		if read.lastContent > start {
			return read.at
		}
	}
	return time.Time{}
}

type responseAttempt struct {
	ReadyNS         int64  `json:"ready_ns,omitempty"`
	AcquiredNS      int64  `json:"acquired_ns,omitempty"`
	NotifyWaitNS    int64  `json:"notify_overlap_during_wait_ns,omitempty"`
	GuardStartNS    int64  `json:"guard_start_ns,omitempty"`
	GuardEnterNS    int64  `json:"guard_callback_enter_ns,omitempty"`
	GuardExitNS     int64  `json:"guard_callback_exit_ns,omitempty"`
	GuardEndNS      int64  `json:"guard_end_ns,omitempty"`
	EncodeStartNS   int64  `json:"encode_start_ns,omitempty"`
	EncodeEndNS     int64  `json:"encode_end_ns,omitempty"`
	WriteStartNS    int64  `json:"write_start_ns,omitempty"`
	WriteEndNS      int64  `json:"write_end_ns,omitempty"`
	Bytes           int    `json:"write_bytes,omitempty"`
	RequestedBytes  int    `json:"write_requested_bytes,omitempty"`
	PreparedStartNS int64  `json:"preparation_start_ns,omitempty"`
	ResponseResult  string `json:"response_result,omitempty"`
	Outcome         string `json:"outcome"`
}

type responseEvent struct {
	Kind          string             `json:"kind"`
	Session       uint64             `json:"session"`
	Algorithm     uint32             `json:"algorithm"`
	Job           string             `json:"job_id,omitempty"`
	Task          uint64             `json:"task,omitempty"`
	ReceiptNS     int64              `json:"receipt_ns,omitempty"`
	DecodeNS      int64              `json:"decode_ns,omitempty"`
	DecisionNS    int64              `json:"decision_ns,omitempty"`
	PreparationNS int64              `json:"preparation_start_ns,omitempty"`
	FinishedAt    time.Time          `json:"finished_at"`
	FinishedNS    int64              `json:"finished_ns"`
	TotalNS       int64              `json:"receipt_to_write_end_ns,omitempty"`
	Local         string             `json:"local_decision,omitempty"`
	Attempts      [2]responseAttempt `json:"attempts"`
	Count         int                `json:"attempt_count"`
	Incomplete    bool               `json:"incomplete"`
}

type responseTrace struct {
	event         responseEvent
	sink          *responseRecorder
	preparedStart int64
}

func (t *responseTrace) markDecision(at time.Time, accepted bool, job string) {
	if t == nil {
		return
	}
	t.event.DecisionNS = miningdiag.MonotonicNS(at)
	t.event.Job = job
	t.event.Local = "rejected"
	if accepted {
		t.event.Local = "accepted"
	}
}

func (t *responseTrace) prepare() {
	if t != nil {
		t.preparedStart = responseNow()
	}
}

func (t *responseTrace) lock(s *session) *responseAttempt {
	if t == nil {
		s.encMu.Lock()
		return nil
	}
	a := &t.event.Attempts[t.event.Count]
	t.event.Count++
	a.PreparedStartNS = t.preparedStart
	// Take the overlap snapshots on opposite sides of encoder acquisition.
	before, ready := s.notificationOccupancy()
	a.ReadyNS = miningdiag.MonotonicNS(ready)
	s.encMu.Lock()
	after, acquired := s.notificationOccupancy()
	a.AcquiredNS = miningdiag.MonotonicNS(acquired)
	a.NotifyWaitNS = after - before
	return a
}

func (t *responseTrace) finish() {
	if t == nil {
		return
	}
	e := t.event
	now := time.Now()
	e.FinishedNS = miningdiag.MonotonicNS(now)
	e.FinishedAt = now.UTC()
	e.Incomplete = e.Count == 0 || (e.Kind == "submit" && (e.ReceiptNS == 0 || e.DecisionNS == 0))
	if e.Count > 0 {
		a := e.Attempts[e.Count-1]
		e.Incomplete = e.Incomplete || a.Outcome != "written"
		if e.ReceiptNS != 0 && a.WriteEndNS != 0 {
			e.TotalNS = a.WriteEndNS - e.ReceiptNS
		}
	}
	t.sink.emit(e)
}

func responseNow() int64 { return miningdiag.MonotonicNS(time.Now()) }

// Only the existing encoder owner accesses the writer's transient observation.
type responseWriter struct {
	conn   net.Conn
	active bool
	write  responseAttempt
}

func (w *responseWriter) Write(p []byte) (int, error) {
	if !w.active {
		return w.conn.Write(p)
	}
	w.write.WriteStartNS = responseNow()
	n, err := w.conn.Write(p)
	w.write.WriteEndNS = responseNow()
	w.write.Bytes, w.write.RequestedBytes = n, len(p)
	w.write.Outcome = "written"
	if err != nil {
		w.write.Outcome = "write_error"
	} else if n != len(p) {
		w.write.Outcome = "short_write"
	}
	return n, err
}

func (s *session) encodeResponse(v interface{}, a *responseAttempt) error {
	w := s.responseWriter
	if a == nil {
		return s.enc.Encode(v)
	}
	if resp, ok := v.(stratumResp); ok {
		if accepted, _ := resp.Result.(bool); accepted {
			a.ResponseResult = "true"
		} else {
			a.ResponseResult = "false"
		}
	}
	if w != nil {
		w.write = responseAttempt{}
		w.active = true
		defer func() { w.active = false }()
	}
	a.EncodeStartNS = responseNow()
	err := s.enc.Encode(v)
	a.EncodeEndNS = responseNow()
	if w != nil && w.write.WriteStartNS != 0 {
		a.WriteStartNS, a.WriteEndNS = w.write.WriteStartNS, w.write.WriteEndNS
		a.Bytes, a.RequestedBytes, a.Outcome = w.write.Bytes, w.write.RequestedBytes, w.write.Outcome
	} else if err != nil {
		a.Outcome = "encode_error"
	} else {
		a.Outcome = "unobserved_write"
	}
	return err
}

type responseRecorder struct {
	queue                                                chan responseEvent
	attempted, dropped, incomplete, written, writeErrors atomic.Uint64
}

var processResponses = sync.OnceValue(func() *responseRecorder {
	r := &responseRecorder{queue: make(chan responseEvent, 256)}
	go r.run(os.Stdout)
	return r
})

func (r *responseRecorder) emit(e responseEvent) {
	r.attempted.Add(1)
	if e.Incomplete {
		r.incomplete.Add(1)
	}
	select {
	case r.queue <- e:
	default:
		r.dropped.Add(1)
	}
}

type responseRecorderStats struct {
	Attempted   uint64 `json:"attempted"`
	Dropped     uint64 `json:"dropped"`
	Incomplete  uint64 `json:"incomplete"`
	Written     uint64 `json:"written"`
	WriteErrors uint64 `json:"write_errors"`
}

func (r *responseRecorder) run(w io.Writer) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	var last responseRecorderStats
	for {
		select {
		case e := <-r.queue:
			if writeResponseRecord(w, "[STRATUM RESPONSE TIMING V1] ", e) {
				r.written.Add(1)
			} else {
				r.writeErrors.Add(1)
			}
		case <-ticker.C:
			snapshot := responseRecorderStats{r.attempted.Load(), r.dropped.Load(), r.incomplete.Load(), r.written.Load(), r.writeErrors.Load()}
			if snapshot == last {
				continue
			}
			if writeResponseRecord(w, "[STRATUM RESPONSE RECORDER V1] ", snapshot) {
				last = snapshot
			} else {
				r.writeErrors.Add(1)
			}
		}
	}
}

func writeResponseRecord(w io.Writer, prefix string, value any) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	b, err := json.Marshal(value)
	if err != nil {
		return false
	}
	line := append(append([]byte(prefix), b...), '\n')
	n, err := w.Write(line)
	return err == nil && n == len(line)
}

func (a *responseAttempt) finishGuard(err error) {
	if a.GuardEnterNS == 0 {
		a.Outcome = "guard_refused"
		if err == nil {
			a.Outcome = "guard_no_callback"
		}
	} else if a.Outcome == "" {
		a.Outcome = "pre_encode_failure"
	}
}
