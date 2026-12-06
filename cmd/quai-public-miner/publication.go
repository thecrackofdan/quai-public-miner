package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"syscall"
	"time"

	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/internal/stockpilot"
	"github.com/dominant-strategies/go-quai/stratum"
)

func (b *miningBackend) authorizePublication(c stockpilot.Candidate, handoff func() error) error {
	b.lockRead()
	defer b.mu.RUnlock()
	if c.Work == nil || c.Work.AuxPow() == nil || c.Lane != c.Work.AuxPow().PowID() ||
		c.Identity != c.Work.WorkObjectHeader().PowIdentity() {
		return errors.New("publication proof identity mismatch")
	}
	fresh := func() bool {
		now := b.now()
		return b.ready && core.PublicAuxTemplateFresh(c.Work.AuxPow().ConvertToTemplate(), now) &&
			b.window.MiningAncestor(c.Work.ParentHash(2), now)
	}
	if !fresh() {
		return errors.New("publication ancestry or signed template is no longer eligible")
	}
	class, wire, err := b.window.WorkshareWire(c.Work)
	if err != nil {
		return err
	}
	if class != types.Valid || !bytes.Equal(wire, c.Wire) {
		return errors.New("publication requires the exact eligible ordinary workshare")
	}
	if !fresh() {
		return errors.New("publication eligibility expired during validation")
	}
	return handoff()
}

func logPilotAccounting(server *stratum.Server, p *stockpilot.Pilot, started time.Time, timing *frontierTiming) {
	local, err := json.Marshal(server.Stats().ShareAccounting())
	if err != nil {
		log.Printf("cannot encode local Stratum accounting: %v", err)
		return
	}
	byLane := make(map[string]stockpilot.Counters)
	for lane, counters := range p.Snapshot() {
		byLane[lane.String()] = counters
	}
	publication, err := json.Marshal(byLane)
	if err != nil {
		log.Printf("cannot encode stock publication accounting: %v", err)
		return
	}
	sampleAt := time.Now()
	log.Printf("standalone accounting local_stratum=%s stock_publication=%s", local, publication)
	log.Printf("standalone sample sample_utc=%s elapsed_seconds=%.3f",
		sampleAt.UTC().Format(time.RFC3339Nano), sampleAt.Sub(started).Seconds())
	if timing != nil {
		raw, err := json.Marshal(timing.snapshot())
		if err == nil {
			log.Printf("standalone frontier timing sample_utc=%s timing=%s", sampleAt.UTC().Format(time.RFC3339Nano), raw)
		}
	}
	for _, worker := range server.Stats().GetWorkers() {
		decisions, err := json.Marshal(worker.ShareAccounting())
		if err != nil {
			log.Printf("cannot encode worker decision accounting: %v", err)
			continue
		}
		var creditedPerHour float64
		if hours := sampleAt.Sub(worker.ConnectedAt).Hours(); hours > 0 {
			creditedPerHour = worker.CumulativeWork / hours
		}
		log.Printf("standalone worker payout=%s worker=%q algorithm=%s connected=%t connected_at=%s first_share=%s last_share=%s credited_difficulty=%.17g credited_difficulty_per_connection_hour=%.17g last_credited_difficulty=%.17g accounting=%s",
			worker.Address, worker.WorkerName, worker.Algorithm, worker.IsConnected, worker.ConnectedAt.UTC().Format(time.RFC3339Nano),
			worker.FirstShareAt.UTC().Format(time.RFC3339Nano), worker.LastShareAt.UTC().Format(time.RFC3339Nano),
			worker.CumulativeWork, creditedPerHour, worker.LastShareDiff, decisions)
	}
	var usage syscall.Rusage
	stat, err := os.ReadFile("/proc/self/statm")
	var virtual, resident uint64
	if err == nil {
		_, err = fmt.Sscan(string(stat), &virtual, &resident)
	}
	if err == nil && syscall.Getrusage(syscall.RUSAGE_SELF, &usage) == nil {
		log.Printf("standalone resources pid=%d rss_kib=%d cpu_user_seconds=%.6f cpu_system_seconds=%.6f",
			os.Getpid(), resident*uint64(os.Getpagesize())/1024,
			float64(usage.Utime.Nano())/1e9, float64(usage.Stime.Nano())/1e9)
	}
}

func startAccounting(ctx context.Context, server *stratum.Server, p *stockpilot.Pilot, started time.Time, timing *frontierTiming) func() {
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		logPilotAccounting(server, p, started, timing)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				logPilotAccounting(server, p, started, timing)
			}
		}
	}()
	return func() {
		stop()
		<-done
	}
}
