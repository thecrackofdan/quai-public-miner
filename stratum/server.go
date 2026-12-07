package stratum

import (
	"bufio"
	"bytes"
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dominant-strategies/go-quai/cmd/utils"
	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/consensus/kawpow"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/log"
	"github.com/dominant-strategies/go-quai/params"
	"github.com/dominant-strategies/go-quai/workshare/miningdiag"
	"github.com/dominant-strategies/go-quai/workshare/miningmetrics"
	lru "github.com/hashicorp/golang-lru/v2"
	proxyproto "github.com/pires/go-proxyproto"
	"github.com/sirupsen/logrus"
	"github.com/spf13/viper"
)

const (
	seenSharesSize      = 1024  // Size of LRU cache for seen shares per session
	jobsCacheSize       = 128   // Size of LRU cache for jobs per session
	globalJobsCacheSize = 10240 // Size of server-wide job cache (backup for reconnecting miners)

	// maxStratumMessageSize is the largest number of bytes a miner can send
	// without completing a JSON message. Stratum messages are well under 1 KiB.
	maxStratumMessageSize = 16 * 1024
	// maxAuthorizationsPerSession is the number of mining.authorize requests a
	// session can send. Each one builds a new job from the pending header.
	maxAuthorizationsPerSession = 8
)

// StratumConfig holds configuration for the stratum server
type StratumConfig struct {
	DashboardAccounting bool   // Collect active session labels for the local read-only dashboard.
	TimingDiagnostics   bool   // Opt-in bounded transition diagnostics; never mining authority.
	LogToStderr         bool   // Standalone mode never requires a node-log directory.
	SHAAddr             string // Address for SHA miners (e.g., ":3333")
	ScryptAddr          string // Address for Scrypt miners (e.g., ":4444")
	KawpowAddr          string // Address for Kawpow miners (e.g., ":5555")
	VarDiffEnabled      bool   // Enable automatic variable difficulty for liveness (default true)
	JobWorkerCount      int    // Number of workers in the job broadcast pool (default 4)
	MaxConnections      int    // Maximum concurrent connections (default 10000, 0 = unlimited)
	ProxyProtocol       bool   // Enable PROXY protocol support for load balancer (default false)
	PoolTag             string // Tag to identify the mining pool that is set in the coinbase
}

// Connection limits and liveness timeout constants
const (
	defaultMaxConnections  = 10000            // Default max concurrent connections
	livenessTimeout        = 10 * time.Minute // Close connection if no share within this time
	tickerInterval         = 1 * time.Second  // Interval for template polling and force broadcast loops
	forceBroadcastInterval = 5 * time.Second  // Interval for forced update of the workers
)

// templateState tracks the last template sent for change detection
type templateState struct {
	sealHash        common.Hash // Legacy normalized seal or observed template revision
	parentHash      common.Hash // For change detection (new block on donor chain)
	height          uint64      // Block height
	quaiHeight      uint64      // Quai chain height
	quaiParentHash  common.Hash // Quai chain parent hash (detects reorgs at same height)
	available       bool
	heightChangedAt time.Time // Lane-local transition timing, under templateMu.
	donorHeight     uint32
	signedTime      uint32
}

// jobTrigger records scheduling context only; it is never work authority.
type jobTrigger struct {
	kind string
	at   time.Time
}

// jobTask represents a task to send a job to a session
type jobTask struct {
	trigger  jobTrigger
	timingID uint64
	queuedAt time.Time // Includes Go monotonic clock; never sent as authority.
	revision string    // Optional event identity for per-session deduplication.
	sess     *session
	clean    bool
}

// jobWorkerPool manages a fixed pool of workers for sending jobs to miners.
// This prevents unbounded goroutine growth with thousands of concurrent miners.
type jobWorkerPool struct {
	tasks   chan jobTask
	server  *Server
	workers int
	wg      sync.WaitGroup
	stopped chan struct{}
}

const (
	defaultJobWorkerCount  = 50
	jobWorkerPoolQueueSize = 10000 // Buffered channel size
)

// newJobWorkerPool creates a new worker pool for job broadcasting.
func newJobWorkerPool(server *Server, workers int) *jobWorkerPool {
	if workers <= 0 {
		workers = defaultJobWorkerCount
	}
	return &jobWorkerPool{
		tasks:   make(chan jobTask, jobWorkerPoolQueueSize),
		server:  server,
		workers: workers,
		stopped: make(chan struct{}),
	}
}

// start launches the worker goroutines.
func (p *jobWorkerPool) start() {
	for i := 0; i < p.workers; i++ {
		p.wg.Add(1)
		go p.worker()
	}
	p.server.logger.WithField("workers", p.workers).Info("Job worker pool started")
}

// worker processes job tasks from the queue.
func (p *jobWorkerPool) worker() {
	defer func() {
		if r := recover(); r != nil {
			p.server.logger.WithFields(log.Fields{"error": r, "stack": string(debug.Stack())}).Error("Stratum job worker panic")
		}
	}()

	defer p.wg.Done()
	for {
		select {
		case task, ok := <-p.tasks:
			if !ok {
				return // Channel closed
			}
			p.processTask(task)
		case <-p.stopped:
			return
		}
	}
}

// processTask drops superseded queued wakeups before constructing work.
func (p *jobWorkerPool) processTask(task jobTask) {
	if task.revision != "" {
		task.sess.eventMu.Lock()
		current := task.sess.eventRevision == task.revision
		task.sess.eventMu.Unlock()
		if !current {
			return
		}
	}
	e := miningdiag.Event{Kind: miningdiag.ClientJobDispatch, Task: task.timingID}
	if !task.queuedAt.IsZero() {
		e.StartedMonotonicNS = miningdiag.MonotonicNS(task.queuedAt)
		e.DurationNS = time.Since(task.queuedAt).Nanoseconds()
	}
	p.server.emitTiming(task.sess, e)
	dispatched := time.Now()
	sent, err := p.server.sendJobForRevision(task.sess, task.clean, task.revision, task.timingID)
	if _, observed := p.server.backend.(MiningTemplateObserver); observed {
		completed := time.Now()
		p.server.logger.WithFields(jobDispatchObservation(task, dispatched, completed, sent, err)).Info("mining job dispatch completed")
	}
	if err != nil {
		if task.revision != "" {
			task.sess.eventMu.Lock()
			if _, managed := p.server.backend.(MiningRevisionBackend); !managed && task.sess.eventRevision == task.revision {
				task.sess.eventRevision = ""
			}
			task.sess.eventMu.Unlock()
			fmt.Printf("[P2P DISPATCH REJECTED] algo=%s session=%d trigger=%s error=%v\n", task.sess.chain, task.sess.id, task.revision, err)
		}
		user, worker := task.sess.workerIdentity()
		p.server.logger.WithFields(log.Fields{
			"user":   user,
			"worker": worker,
			"error":  err,
		}).Debug("Worker pool: failed to send job")
	} else if sent && task.revision != "" {
		fmt.Printf("[P2P DISPATCHED] algo=%s session=%d trigger=%s\n", task.sess.chain, task.sess.id, task.revision)
	}
}

// jobDispatchObservation measures monotonic queue/dispatch/trigger durations.
// Completion is a local notification outcome, not miner receipt or credit.
func jobDispatchObservation(task jobTask, dispatched, completed time.Time, sent bool, err error) log.Fields {
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	outcome := "not_sent"
	if err != nil {
		outcome = "failed"
	} else if sent {
		outcome = "notified"
	}
	return log.Fields{"session": task.sess.id, "chain": task.sess.chain, "trigger": task.trigger.kind,
		"outcome": outcome, "error": err,
		"queued_at":                 task.queuedAt.UTC().Format(time.RFC3339Nano),
		"completed_at":              completed.UTC().Format(time.RFC3339Nano),
		"queue_wait_ms":             ms(dispatched.Sub(task.queuedAt)),
		"dispatch_to_completion_ms": ms(completed.Sub(dispatched)),
		"trigger_to_completion_ms":  ms(completed.Sub(task.trigger.at))}
}

// submit queues a job task for a worker to process.
// Returns true if the task was queued, false if the queue is full or pool is stopped.
func (p *jobWorkerPool) submit(sess *session, clean bool, triggers ...jobTrigger) bool {
	task := jobTask{sess: sess, clean: clean}
	if len(triggers) != 0 {
		task.trigger = triggers[0]
	}
	if backend, ok := p.server.backend.(MiningRevisionBackend); ok {
		user, _ := sess.workerIdentity()
		revision := backend.MiningWorkRevision(powIDFromChain(sess.chain), common.HexToAddress(user, p.server.backend.NodeLocation()))
		if revision == "" {
			return true
		}
		sess.eventMu.Lock()
		defer sess.eventMu.Unlock()
		if sess.eventRevision == revision {
			return true
		}
		task.revision = revision
		if !p.submitTask(task) {
			return false
		}
		sess.eventRevision = revision
		return true
	}
	return p.submitTask(task)
}

func (p *jobWorkerPool) submitTask(task jobTask) bool {
	task.queuedAt = time.Now()
	if task.trigger.at.IsZero() {
		task.trigger = jobTrigger{kind: "session_refresh", at: task.queuedAt}
	}
	if p.server.config.TimingDiagnostics {
		task.timingID = p.server.timingTaskSeq.Add(1)
	}
	sess := task.sess
	select {
	case <-p.stopped:
		// Pool is stopped, don't attempt to send (would panic on closed channel)
		return false
	default:
	}

	select {
	case p.tasks <- task:
		p.server.emitTiming(task.sess, miningdiag.Stamp(miningdiag.Event{Kind: miningdiag.ClientJobQueued, Task: task.timingID}, task.queuedAt))
		return true
	case <-p.stopped:
		// Pool stopped while we were trying to send
		return false
	default:
		// Queue full - log and drop to prevent blocking
		user, worker := sess.workerIdentity()
		p.server.logger.WithFields(log.Fields{
			"user":      user,
			"worker":    worker,
			"queueSize": len(p.tasks),
		}).Warn("Job worker pool queue full, dropping task")
		return false
	}
}

// stop gracefully shuts down the worker pool.
func (p *jobWorkerPool) stop() {
	close(p.stopped)
	close(p.tasks)
	// Wait up to 5 seconds for workers to finish, then give up
	if !waitWithTimeout(&p.wg, 5*time.Second) {
		p.server.logger.Warn("Job worker pool shutdown timed out, some workers still running")
	}
	p.server.logger.Info("Job worker pool stopped")
}

// waitWithTimeout waits for a WaitGroup with a timeout.
// Returns true if the WaitGroup finished, false if timeout occurred.
func waitWithTimeout(wg *sync.WaitGroup, timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// Stratum v1 server implementing subscribe/authorize/notify/submit using AuxPow from getPendingHeader.
type Server struct {
	timingTaskSeq       atomic.Uint64
	responseDiagnostics *responseRecorder    // Test override, configured before serving.
	timingDiagnostics   *miningdiag.Recorder // nil uses bounded process recorder.
	config              StratumConfig
	backend             MiningBackend
	// Per-algorithm listeners
	lnSHA    net.Listener
	lnScrypt net.Listener
	lnKawpow net.Listener
	logger   *logrus.Logger
	stats    *PoolStats
	// Expensive share proof computation (native consensus implementation).
	proofs shareProofVerifier
	// Template tracking for change detection (per algorithm)
	templateMu         sync.RWMutex
	lastTemplateSHA    *templateState
	lastTemplateScrypt *templateState
	lastTemplateKawpow *templateState
	// Connected sessions for broadcasting (per algorithm)
	sessionsMu     sync.RWMutex
	sessionsSHA    map[*session]struct{}
	sessionsScrypt map[*session]struct{}
	sessionsKawpow map[*session]struct{}
	// Worker pool for job broadcasting (prevents unbounded goroutine growth)
	jobPool *jobWorkerPool
	// Connection limit tracking (DDoS protection)
	activeConns    atomic.Int64
	maxConnections int
	// Connection tracking for clean shutdown
	connsMu sync.Mutex
	conns   map[net.Conn]struct{}
	// Session ID counter for unique connection identification in logs
	sessionIDCounter atomic.Uint64
	// Shutdown signaling
	stopped chan struct{}
	wg      sync.WaitGroup // tracks background goroutines (template polling, force broadcast)
	// Global job ID counter (atomic) - ensures unique IDs across all sessions/reconnections
	globalJobSeq atomic.Uint32
	// Global job caches - backup for when session cache misses (e.g., after reconnect)
	globalJobs    *lru.Cache[string, *job]       // SHA/Scrypt jobs
	globalKawJobs *lru.Cache[string, *kawpowJob] // Kawpow jobs
	// Body cache - many-to-one mapping from jobs to block bodies
	// Key is BodyCacheKey (excludes coinbase), so all miners on same template share one body
	pendingBodies *lru.Cache[common.Hash, *types.WorkObject]

	lastUpdateTime time.Time // Legacy scheduling throttle, protected by templateMu.
}

// NewServer creates a new stratum server with the given configuration.
// For backward compatibility, if config has empty addresses, it uses the legacy single-port mode.
func NewServer(addr string, backend MiningBackend) *Server {
	// Legacy single-port mode - default to SHA
	return NewServerWithConfig(StratumConfig{SHAAddr: addr}, backend)
}

// NewServerWithConfig creates a new stratum server with per-algorithm ports
func NewServerWithConfig(config StratumConfig, backend MiningBackend) *Server {
	var logger, kawpowLogger *logrus.Logger
	if config.LogToStderr {
		logger = logrus.New()
		logger.SetOutput(os.Stderr)
		kawpowLogger = logrus.New()
		kawpowLogger.SetOutput(os.Stderr)
		kawpowLogger.SetLevel(logrus.ErrorLevel)
	} else {
		logger = log.NewLogger("stratum.log", viper.GetString(utils.LogLevelFlag.Name), viper.GetInt(utils.LogSizeFlag.Name))
		kawpowLogger = log.NewLogger("stratum-kawpow.log", viper.GetString(utils.LogLevelFlag.Name), viper.GetInt(utils.LogSizeFlag.Name))
	}
	kawpowConfig := params.PowConfig{
		PowMode:        params.ModeNormal,
		CachesInMem:    3,
		CachesOnDisk:   0,
		CachesLockMmap: false,
	}
	kawpowEngine := kawpow.New(kawpowConfig, nil, false, kawpowLogger)
	// Set max connections with default
	maxConns := config.MaxConnections
	if maxConns <= 0 {
		maxConns = defaultMaxConnections
	}
	// Initialize global job caches (backup for reconnecting miners)
	globalJobs, _ := lru.New[string, *job](globalJobsCacheSize)
	globalKawJobs, _ := lru.New[string, *kawpowJob](globalJobsCacheSize)
	// Body cache: one entry per template, shared by all miners on that template
	// Size 128 is enough since we only keep recent templates
	pendingBodies, _ := lru.New[common.Hash, *types.WorkObject](128)
	s := &Server{
		config:         config,
		backend:        backend,
		logger:         logger,
		stats:          NewPoolStats(logger),
		proofs:         nativeShareProofVerifier{kawpowEngine},
		sessionsSHA:    make(map[*session]struct{}),
		sessionsScrypt: make(map[*session]struct{}),
		sessionsKawpow: make(map[*session]struct{}),
		maxConnections: maxConns,
		conns:          make(map[net.Conn]struct{}),
		stopped:        make(chan struct{}),
		globalJobs:     globalJobs,
		globalKawJobs:  globalKawJobs,
		pendingBodies:  pendingBodies,
	}
	// Initialize worker pool for job broadcasting
	s.jobPool = newJobWorkerPool(s, config.JobWorkerCount)
	return s
}

// Stats returns the pool statistics tracker
func (s *Server) Stats() *PoolStats {
	return s.stats
}

// registerSession adds a session to the appropriate algorithm's session map
func (s *Server) registerSession(sess *session) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	sess.mu.Lock()
	if s.config.DashboardAccounting {
		mode := "workshare"
		if sess.minerDifficulty != nil {
			mode = "fixed"
		} else if sess.varDiffEnabled {
			mode = "vardiff"
		}
		key := workerAccountingKey(sess.user, sess.workerName, sess.chain)
		name := sess.workerName
		if len(name) > 96 {
			name = name[:96]
		}
		if sess.dashboard.key != "" && sess.dashboard.key != key {
			sess.dashboardAwaitingNotify = true
		}
		payout, ledger := dashboardPayout(sess.user)
		sess.dashboard = dashboardSession{key: key, mode: mode, name: name, algorithm: sess.chain, payout: payout, ledger: ledger}
	}
	switch sess.chain {
	case "sha256":
		s.sessionsSHA[sess] = struct{}{}
	case "scrypt":
		s.sessionsScrypt[sess] = struct{}{}
	case "kawpow":
		s.sessionsKawpow[sess] = struct{}{}
	}
	// Record worker connection metrics
	RecordWorkerConnected(sess.chain)
	RecordWorkerOnline(sess.user, sess.workerName, sess.chain, true)
	sess.mu.Unlock()
	if s.config.DashboardAccounting {
		active := make(map[string]bool)
		for _, lane := range []map[*session]struct{}{s.sessionsSHA, s.sessionsScrypt, s.sessionsKawpow} {
			for session := range lane {
				if session.dashboard.key != "" {
					active[session.dashboard.key] = true
				}
			}
		}
		s.stats.pruneDashboardWorkers(active)
	}
}

// unregisterSession removes a session from the appropriate algorithm's session map
func (s *Server) unregisterSession(sess *session) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	switch sess.chain {
	case "sha256":
		delete(s.sessionsSHA, sess)
	case "scrypt":
		delete(s.sessionsScrypt, sess)
	case "kawpow":
		delete(s.sessionsKawpow, sess)
	}
	// Record worker disconnection metrics (only if session was registered)
	if sess.authorized {
		RecordWorkerDisconnected(sess.chain)
		RecordWorkerOnline(sess.user, sess.workerName, sess.chain, false)
	}
	if s.config.DashboardAccounting {
		active := make(map[string]bool)
		for _, lane := range []map[*session]struct{}{s.sessionsSHA, s.sessionsScrypt, s.sessionsKawpow} {
			for session := range lane {
				if session.dashboard.key != "" {
					active[session.dashboard.key] = true
				}
			}
		}
		s.stats.pruneDashboardWorkers(active)
	}
}

func (s *Server) Start() error {
	if s.backend == nil {
		return fmt.Errorf("nil backend")
	}

	// Start the job worker pool
	s.jobPool.start()

	// Start SHA listener if configured
	if s.config.SHAAddr != "" {
		ln, err := net.Listen("tcp", s.config.SHAAddr)
		if err != nil {
			return fmt.Errorf("failed to start SHA listener on %s: %v", s.config.SHAAddr, err)
		}
		s.lnSHA = ln
		s.logger.WithField("addr", s.config.SHAAddr).Info("sha256 stratum listener started")
		s.wg.Add(1)
		go s.acceptLoop(ln, "sha256")
	}

	// Start Scrypt listener if configured
	if s.config.ScryptAddr != "" {
		ln, err := net.Listen("tcp", s.config.ScryptAddr)
		if err != nil {
			return fmt.Errorf("failed to start Scrypt listener on %s: %v", s.config.ScryptAddr, err)
		}
		s.lnScrypt = ln
		s.logger.WithField("addr", s.config.ScryptAddr).Info("Scrypt stratum listener started")
		s.wg.Add(1)
		go s.acceptLoop(ln, "scrypt")
	}

	// Start Kawpow listener if configured
	if s.config.KawpowAddr != "" {
		ln, err := net.Listen("tcp", s.config.KawpowAddr)
		if err != nil {
			return fmt.Errorf("failed to start Kawpow listener on %s: %v", s.config.KawpowAddr, err)
		}
		s.lnKawpow = ln
		s.logger.WithField("addr", s.config.KawpowAddr).Info("Kawpow stratum listener started")
		s.wg.Add(1)
		go s.acceptLoop(ln, "kawpow")
	}

	// Start template polling loops for each algorithm (check every tickerInterval)
	if s.config.SHAAddr != "" {
		s.wg.Add(1)
		go s.templatePollingLoop("sha256")
	}
	if s.config.ScryptAddr != "" {
		s.wg.Add(1)
		go s.templatePollingLoop("scrypt")
	}
	if s.config.KawpowAddr != "" {
		s.wg.Add(1)
		go s.templatePollingLoop("kawpow")
	}

	// Start force broadcast loops to ensure miners always have work.
	// Runs every 1 second (minimum frequency granularity) and checks each session's
	// individual jobFrequency setting. Miners can configure their frequency via password:
	// frequency=X (1-20 seconds, supports decimals, default 5s)
	if s.config.SHAAddr != "" {
		s.wg.Add(1)
		go s.forceBroadcastLoop("sha256")
	}
	if s.config.ScryptAddr != "" {
		s.wg.Add(1)
		go s.forceBroadcastLoop("scrypt")
	}
	if s.config.KawpowAddr != "" {
		s.wg.Add(1)
		go s.forceBroadcastLoop("kawpow")
	}

	return nil
}

// templatePollingLoop polls for new templates and broadcasts to connected miners
func (s *Server) templatePollingLoop(algorithm string) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.WithFields(log.Fields{"error": r, "stack": string(debug.Stack()), "algo": algorithm}).Error("Stratum template polling loop panic")
		}
	}()

	defer s.wg.Done()
	ticker := time.NewTicker(tickerInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.stopped:
			return
		case <-ticker.C:
			changed, clean, isNewBlock, quaiParentChangedOnly := s.checkTemplateChanged(algorithm)
			if changed {
				s.templateMu.Lock()
				s.lastUpdateTime = time.Now()
				s.templateMu.Unlock()
				s.broadcastJob(algorithm, clean, isNewBlock, quaiParentChangedOnly)
			}
		}
	}
}

// checkTemplateChanged checks if the template has changed for the given algorithm.
// Returns (changed bool, clean bool, isNewBlock bool, quaiParentChangedOnly bool):
//   - changed: true if template changed and broadcast is needed
//   - clean: true if miners should abandon current work
//   - isNewBlock: true if parentHash changed (new block on donor chain), false if only Quai chain changed
//   - quaiParentChangedOnly: true if only quaiParentHash changed (reorg at same height), not quaiHeight
func (s *Server) checkTemplateChanged(algorithm string) (bool, bool, bool, bool) {
	powID := powIDFromChain(algorithm)
	observer, observed := s.backend.(MiningTemplateObserver)
	var newState *templateState
	if observed {
		if o, ok := observer.ObserveMiningTemplate(types.PowID(powID)); ok {
			newState = &templateState{sealHash: o.Revision, parentHash: o.DonorParent,
				height: o.QuaiHeight, quaiHeight: o.QuaiHeight, quaiParentHash: o.QuaiParent,
				available: true, donorHeight: o.DonorHeight, signedTime: o.SignedTime}
		}
	} else {
		// Compatibility path for legacy backends with a dummy-header API.
		pending, err := s.backend.GetPendingHeader(types.PowID(powID), common.Address{}, []byte{}, 0)
		if err != nil || pending == nil || pending.WorkObjectHeader() == nil {
			return false, false, false, false
		}
		header := pending.WorkObjectHeader()
		auxPow := header.AuxPow()
		if auxPow == nil || auxPow.Header() == nil {
			return false, false, false, false
		}
		pendingCopy := types.CopyWorkObjectHeader(header)
		pendingCopy.SetTime(0)
		auxParentHash := auxPow.Header().PrevBlock()
		newState = &templateState{sealHash: pendingCopy.SealHash(), parentHash: common.BytesToHash(auxParentHash[:]),
			height: header.NumberU64(), quaiHeight: pending.NumberU64(common.ZONE_CTX),
			quaiParentHash: pending.ParentHash(common.ZONE_CTX), available: true}
	}

	s.templateMu.Lock()
	defer s.templateMu.Unlock()
	var slot **templateState
	switch algorithm {
	case "sha256":
		slot = &s.lastTemplateSHA
	case "scrypt":
		slot = &s.lastTemplateScrypt
	case "kawpow":
		slot = &s.lastTemplateKawpow
	default:
		return false, false, false, false
	}
	lastState := *slot
	logTransition := func(reason string, broadcast bool) {
		if !observed {
			return
		}
		fields := log.Fields{"chain": algorithm, "transition": reason, "broadcast": broadcast,
			"detected_at": time.Now().UTC().Format(time.RFC3339Nano)}
		if newState != nil {
			fields["quai_parent"], fields["quai_height"] = newState.quaiParentHash.Hex(), newState.quaiHeight
			fields["donor_parent"], fields["donor_height"] = newState.parentHash.Hex(), newState.donorHeight
			fields["template_revision"], fields["signed_time"] = newState.sealHash.Hex(), newState.signedTime
		}
		s.logger.WithFields(fields).Info("mining template transition")
	}

	if newState == nil {
		// Keep prior identity for diagnostics but record unavailability once.
		// Reappearance (even with unchanged parent) must wake workers.
		if lastState != nil && lastState.available {
			lastState.available = false
			logTransition("unavailable", false)
		}
		return false, false, false, false
	}
	*slot = newState
	if lastState == nil || !lastState.available {
		if observed {
			reason := "first_available"
			if lastState != nil {
				reason = "available_again"
			}
			logTransition(reason, true)
			// No wallet or synthetic job needed. Existing authorized workers
			// (including frequency/skip modes) get a fresh guarded job.
			return true, true, true, false
		}
		return false, false, false, false
	}
	newState.heightChangedAt = lastState.heightChangedAt

	if lastState.parentHash != newState.parentHash {
		s.logger.WithFields(log.Fields{"algo": algorithm, "oldHeight": lastState.height, "newHeight": newState.height}).Info("New block detected")
		logTransition("donor_parent", true)
		return true, true, true, false
	}

	quaiHeightChanged := lastState.quaiHeight != newState.quaiHeight
	quaiParentChanged := lastState.quaiParentHash != newState.quaiParentHash
	if quaiHeightChanged || quaiParentChanged {
		now := time.Now()
		clean := now.Sub(lastState.heightChangedAt) < 3*time.Second
		newState.heightChangedAt = now
		quaiParentChangedOnly := quaiParentChanged && !quaiHeightChanged
		s.logger.WithFields(log.Fields{"algo": algorithm, "oldQuaiHeight": lastState.quaiHeight,
			"newQuaiHeight": newState.quaiHeight, "heightChanged": quaiHeightChanged,
			"parentHashChanged": quaiParentChanged, "quaiParentChangedOnly": quaiParentChangedOnly}).Info("Quai chain changed")
		reason := "quai_height"
		if quaiParentChangedOnly {
			reason = "quai_parent"
		}
		logTransition(reason, true)
		return true, clean, false, quaiParentChangedOnly
	}

	if lastState.sealHash != newState.sealHash {
		if algorithm == "kawpow" && time.Since(newState.heightChangedAt) >= 3*time.Second {
			logTransition("same_parent_revision", true)
			return true, false, false, false
		}
		// Preserve the existing ASIC parent-change policy; periodic renewal
		// still supplies newer signed templates on the same parent.
		logTransition("same_parent_revision", false)
	}
	return false, false, false, false
}

// broadcastJob sends a new job to all connected miners for the given algorithm.
// isNewBlock indicates if this is a new block (auxParentHash changed on donor chain).
// quaiParentChangedOnly indicates if only the Quai parent hash changed (reorg at same height), not the height.
//
// ASIC miners (sha256/scrypt) update logic:
//   - isNewBlock=true (auxParentHash changed): ALWAYS send to ALL miners immediately
//   - hasCustomFreq=true: Skip - they receive updates only via forceBroadcastStale timer
//   - hasCustomFreq=false (default): Send on quaiHeight changes
//   - hasCustomFreq=false + parentUpdate=true: Also send on quaiParent changes
//
// Kawpow miners always receive all updates immediately.
// The freq setting only controls the forceBroadcastStale interval (acts as backup/guarantee).
//
// Miners with skip=true receive every other Quai chain change, but always receive new blocks.
func (s *Server) broadcastJob(algorithm string, clean bool, isNewBlock bool, quaiParentChangedOnly bool) {
	trigger := jobTrigger{kind: "template_transition", at: time.Now()}
	// Note: isNewBlock=true means auxParentHash changed (donor chain new block)
	// quaiParentChangedOnly=true means only Quai parent hash changed (not height) - typically a reorg
	s.sessionsMu.RLock()
	var sessions map[*session]struct{}
	switch algorithm {
	case "sha256":
		sessions = s.sessionsSHA
	case "scrypt":
		sessions = s.sessionsScrypt
	case "kawpow":
		sessions = s.sessionsKawpow
	}
	// Copy session list to avoid holding lock during broadcast
	sessionList := make([]*session, 0, len(sessions))
	for sess := range sessions {
		sess.mu.Lock()
		authorized := sess.authorized
		sess.mu.Unlock()
		if authorized {
			sessionList = append(sessionList, sess)
		}
	}
	s.sessionsMu.RUnlock()

	if len(sessionList) == 0 {
		return
	}

	s.logger.WithFields(log.Fields{
		"algo":                  algorithm,
		"miners":                len(sessionList),
		"clean":                 clean,
		"isNewBlock":            isNewBlock,
		"quaiParentChangedOnly": quaiParentChangedOnly,
	}).Info("Broadcasting new job")

	// Broadcast to all sessions via worker pool
	for _, sess := range sessionList {
		sess.mu.Lock()
		customFreq, parentUpdate, skipBlocks, frequency := sess.hasCustomFreq, sess.parentUpdate, sess.skipBlocks, sess.jobFrequency
		user, worker := sess.user, sess.workerName
		sess.mu.Unlock()
		// ASIC miner (sha256/scrypt) update logic:
		// 1. isNewBlock=true (auxParentHash changed): ALWAYS send immediately to ALL miners
		// 2. hasCustomFreq=true: Skip - they receive updates only via forceBroadcastStale timer
		// 3. hasCustomFreq=false: Send based on quaiHeight (default) or quaiParent (if parentUpdate=true)
		if algorithm == "sha256" || algorithm == "scrypt" {
			// AuxParentHash changes (isNewBlock=true) always go to ALL miners immediately
			if !isNewBlock {
				// Miner has explicit frequency - skip (they get updates via forceBroadcastStale)
				if customFreq {
					s.logger.WithFields(log.Fields{
						"sid":                   sess.id,
						"user":                  user,
						"worker":                worker,
						"algo":                  algorithm,
						"freq":                  frequency.Seconds(),
						"quaiParentChangedOnly": quaiParentChangedOnly,
					}).Debug("Skipping update for ASIC miner with custom freq - updates via forceBroadcastStale only")
					continue
				}
				// No custom freq: check if this is a quaiParent-only change
				// Default behavior: only send on quaiHeight changes
				// With parentUpdate=true: also send on quaiParent changes
				if quaiParentChangedOnly && !parentUpdate {
					s.logger.WithFields(log.Fields{
						"sid":    sess.id,
						"user":   user,
						"worker": worker,
						"algo":   algorithm,
					}).Debug("Skipping Quai parent-only update for ASIC miner (parentupdate not enabled)")
					continue
				}
			}
		}

		// Handle skip blocks mode - skip every other Quai chain change,
		// but always send new blocks (donor chain parentHash changes)
		if skipBlocks && !isNewBlock {
			sess.mu.Lock()
			sess.skipBlockCounter++
			counter := sess.skipBlockCounter
			// Skip when counter is EVEN (2, 4, 6...) so first broadcast (counter=1) is SENT
			// Pattern: SEND, SKIP, SEND, SKIP...
			shouldSkip := counter%2 == 0
			sess.mu.Unlock()
			if shouldSkip {
				s.logger.WithFields(log.Fields{
					"sid":     sess.id,
					"user":    user,
					"worker":  worker,
					"counter": counter,
				}).Debug("Skipping Quai chain change for miner (skip=true mode)")
				continue
			}
			s.logger.WithFields(log.Fields{
				"sid":     sess.id,
				"user":    user,
				"worker":  worker,
				"counter": counter,
			}).Debug("Sending Quai chain change to miner (skip=true mode)")
		}
		s.jobPool.submit(sess, clean, trigger)
	}
}

// forceBroadcastLoop runs the force broadcast check every tickerInterval until shutdown
func (s *Server) forceBroadcastLoop(algorithm string) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.WithFields(log.Fields{"error": r, "stack": string(debug.Stack()), "algo": algorithm}).Error("Stratum force broadcast loop panic")
		}
	}()

	defer s.wg.Done()
	ticker := time.NewTicker(forceBroadcastInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.stopped:
			return
		case <-ticker.C:
			s.forceBroadcastStale(algorithm)
		}
	}
}

// forceBroadcastStale checks all sessions for an algorithm and force-broadcasts
// the latest template to any session that hasn't received a job within its configured
// jobFrequency. Each miner can configure their own frequency via username format:
// address.workername.frequency=X (1-10 seconds, supports decimals, default 5s)
// Also handles vardiff timeout: decreases difficulty if no share within 60 seconds.
// Also handles liveness timeout: closes connections with no share within 5 minutes.
func (s *Server) forceBroadcastStale(algorithm string) {
	// Copy session pointers under sessionsMu, then release before per-session locking
	// to avoid blocking registerSession/unregisterSession during the scan
	s.sessionsMu.RLock()
	var sessions map[*session]struct{}
	switch algorithm {
	case "sha256":
		sessions = s.sessionsSHA
	case "scrypt":
		sessions = s.sessionsScrypt
	case "kawpow":
		sessions = s.sessionsKawpow
	}
	sessionsCopy := make([]*session, 0, len(sessions))
	for sess := range sessions {
		sessionsCopy = append(sessionsCopy, sess)
	}
	s.sessionsMu.RUnlock()

	// Now iterate without holding sessionsMu
	staleSessions := make([]*session, 0)
	varDiffTimeoutSessions := make([]*session, 0)
	livenessTimeoutSessions := make([]*session, 0)
	now := time.Now()

	for _, sess := range sessionsCopy {
		sess.mu.Lock()
		if !sess.authorized {
			sess.mu.Unlock()
			continue
		}
		timeSinceLastJob := now.Sub(sess.lastJobSent)
		timeSinceLastShare := now.Sub(sess.lastShareTime)
		threshold := sess.jobFrequency
		// Check for vardiff timeout - use longer timeout after miner is established (30+ shares)
		// Before 30 shares: 60s timeout (miner still ramping up)
		// After 30 shares: 100s timeout (account for variance in established miners)
		varDiffTimeoutThreshold := varDiffInitialTimeout
		if sess.varDiffTotalShares >= varDiffEstablishedSharesCount {
			varDiffTimeoutThreshold = varDiffEstablishedTimeout
		}
		varDiffTimeout := sess.varDiffEnabled && timeSinceLastShare >= varDiffTimeoutThreshold
		// Check for liveness timeout (no share in 10 minutes)
		// Only applies when miner has a liveness target (vardiff or d=X specified)
		// In workshare-only mode, shares could take hours/days - don't timeout
		hasLivenessTarget := sess.varDiffEnabled || sess.minerDifficulty != nil
		livenessExpired := hasLivenessTarget && timeSinceLastShare >= livenessTimeout
		sess.mu.Unlock()
		// Use per-session threshold (configured via username)
		if timeSinceLastJob >= threshold {
			staleSessions = append(staleSessions, sess)
		}
		if varDiffTimeout {
			varDiffTimeoutSessions = append(varDiffTimeoutSessions, sess)
		}
		if livenessExpired {
			livenessTimeoutSessions = append(livenessTimeoutSessions, sess)
		}
	}

	// Close connections that have been idle too long (no shares in 10 minutes)
	for _, sess := range livenessTimeoutSessions {
		user, worker := sess.workerIdentity()
		s.logger.WithFields(log.Fields{
			"sid":    sess.id,
			"user":   user,
			"worker": worker,
			"algo":   algorithm,
		}).Warn("Closing connection due to liveness timeout (no share in 10 minutes)")
		sess.conn.Close() // This will cause handleConn to exit and clean up
	}

	difficultyChanged := make(map[*session]bool)
	// Handle vardiff timeout adjustments (decrease difficulty)
	for _, sess := range varDiffTimeoutSessions {
		sess.mu.Lock()
		// Recalculate timeout threshold (may have changed since first check)
		timeoutThreshold := varDiffInitialTimeout
		if sess.varDiffTotalShares >= varDiffEstablishedSharesCount {
			timeoutThreshold = varDiffEstablishedTimeout
		}
		// Only decrease if still past the timeout (double-check after lock)
		if now.Sub(sess.lastShareTime) >= timeoutThreshold {
			oldDiff := sess.varDiff
			if sess.varDiffTotalShares < 10 {
				sess.varDiff *= varDiffAdjustDown
			}
			// Enforce algorithm-specific minimum
			_, minDiff := getVarDiffDefaults(sess.chain)
			if sess.varDiff < minDiff {
				sess.varDiff = minDiff
			}
			// Reset lastShareTime to prevent repeated decreases every second
			// Also set flag so next share doesn't immediately increase difficulty
			sess.lastShareTime = now
			sess.varDiffTimeoutReset = true
			if sess.varDiff != oldDiff {
				difficultyChanged[sess] = true
				s.logger.WithFields(log.Fields{
					"sid":         sess.id,
					"user":        sess.user,
					"worker":      sess.workerName,
					"oldDiff":     oldDiff,
					"newDiff":     sess.varDiff,
					"reason":      "timeout",
					"timeoutSecs": timeoutThreshold.Seconds(),
				}).Info("vardiff decreased due to timeout")
			}
		}
		sess.mu.Unlock()
	}

	if len(staleSessions) == 0 {
		return
	}

	s.logger.WithFields(log.Fields{
		"algo":   algorithm,
		"miners": len(staleSessions),
	}).Debug("Force broadcasting to stale sessions")

	// Broadcast with clean=true to stale sessions via worker pool
	for _, sess := range staleSessions {
		sess.mu.Lock()
		customFreq := sess.hasCustomFreq
		sess.mu.Unlock()
		// For standalone observed templates, a broadcast is only an enqueue:
		// it can skip this session or fail its guard. Never suppress the
		// per-session periodic fallback merely because another poll fired.
		if _, observed := s.backend.(MiningTemplateObserver); !observed {
			s.templateMu.RLock()
			lastUpdate := s.lastUpdateTime
			s.templateMu.RUnlock()
			if now.Sub(lastUpdate) < 5*time.Second && !customFreq {
				continue
			}
		}
		if difficultyChanged[sess] || customFreq {
			// Explicit session settings need a fresh notification even when registered
			// provider work is unchanged. Construction reuses the cached registration.
			s.jobPool.submitTask(jobTask{sess: sess, clean: true, trigger: jobTrigger{kind: "periodic_renewal", at: now}})
		} else {
			s.jobPool.submit(sess, true, jobTrigger{kind: "periodic_renewal", at: now})
		}
	}
}

func (s *Server) Stop() error {
	// Signal all background goroutines to stop
	close(s.stopped)

	// Close all active connections to terminate handleConn goroutines
	s.connsMu.Lock()
	for c := range s.conns {
		c.Close()
	}
	s.connsMu.Unlock()

	var errs []error
	if s.lnSHA != nil {
		if err := s.lnSHA.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.lnScrypt != nil {
		if err := s.lnScrypt.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.lnKawpow != nil {
		if err := s.lnKawpow.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	// Wait for all goroutines (accept loops, connection handlers, polling loops) to exit
	// This must happen BEFORE closing the job pool to prevent panic on send
	// Use a timeout to avoid blocking shutdown indefinitely
	if !waitWithTimeout(&s.wg, 10*time.Second) {
		s.logger.Warn("Stratum server shutdown timed out waiting for goroutines, forcing stop")
	}

	// Stop the job worker pool (safe now that no goroutines are submitting)
	if s.jobPool != nil {
		s.jobPool.stop()
	}
	if len(errs) > 0 {
		return fmt.Errorf("errors stopping listeners: %v", errs)
	}
	return nil
}

// acceptLoop accepts connections on a listener and assigns them the specified algorithm
func (s *Server) acceptLoop(ln net.Listener, algorithm string) {
	defer func() {
		s.wg.Done()
		if r := recover(); r != nil {
			s.logger.WithFields(log.Fields{"error": r, "stack": string(debug.Stack()), "algo": algorithm}).Error("Stratum accept loop panic")
		}
	}()

	// Wrap listener with PROXY protocol support if enabled
	// This allows the server to sit behind a load balancer (like GCP Network LB)
	// and still see the real client IP via conn.RemoteAddr()
	var listener net.Listener = ln
	if s.config.ProxyProtocol {
		listener = &proxyproto.Listener{
			Listener:          ln,
			ReadHeaderTimeout: 5 * time.Second,
		}
		s.logger.WithField("algo", algorithm).Info("PROXY protocol enabled for listener")
	}

	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}

		// Record connection metrics
		RecordConnectionAccepted()

		// Check connection limit (DDoS protection)
		currentConns := s.activeConns.Add(1)
		if s.maxConnections > 0 && currentConns > int64(s.maxConnections) {
			s.activeConns.Add(-1)
			s.logger.WithFields(log.Fields{
				"algo":        algorithm,
				"current":     currentConns - 1,
				"max":         s.maxConnections,
				"remote_addr": conn.RemoteAddr().String(),
			}).Warn("Connection limit reached, rejecting new connection")
			conn.Close()
			continue
		}

		// Enable TCP keepalive to detect dead connections faster than OS default (2hrs)
		if tcpConn, ok := conn.(*net.TCPConn); ok {
			_ = tcpConn.SetKeepAlive(true)
			_ = tcpConn.SetKeepAlivePeriod(10 * time.Minute) // Probe every 5 min after idle
		}
		s.trackConn(conn, true)
		s.wg.Add(1)
		go func() { defer s.wg.Done(); s.handleConn(conn, algorithm) }()
	}
}

type stratumReq struct {
	ID     interface{}   `json:"id"`
	Method string        `json:"method"`
	Params []interface{} `json:"params"`
}
type stratumResp struct {
	ID     interface{} `json:"id"`
	Result interface{} `json:"result"`
	Error  interface{} `json:"error"`
}

// trackConn adds or removes a connection from the tracking map
func (s *Server) trackConn(c net.Conn, add bool) {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	if add {
		s.conns[c] = struct{}{}
	} else {
		delete(s.conns, c)
	}
}

// Default and bounds for job frequency (force broadcast interval)
const (
	defaultJobFrequency = 5 * time.Second
	minJobFrequency     = 1 * time.Second
	maxJobFrequency     = 20 * time.Second // ASICs can set freq up to 20s to reduce update frequency
)

// Vardiff constants for automatic difficulty adjustment
// When miner doesn't specify d=X, we use vardiff to target ~30s per share for liveness
// Algorithm-specific defaults based on expected hashrates:
// - Kawpow: ~4.3 billion hashes per stratum diff 1
// - SHA256: ~4.3 billion hashes per stratum diff 1 (miners typically at 1+ petahash = 230k diff)
// - Scrypt: ~65k hashes per stratum diff 1 (ASIC miners at high hashrate)
const (
	// Kawpow vardiff (diff1 = ~2^32 hashes)
	varDiffDefaultKawpow               = 50  // Starting difficulty
	varDiffMinKawpow                   = 0.1 // Minimum difficulty
	diffHashesInterpretationThresholdD = 1000000

	// SHA256 vardiff (diff1 = 2^32 hashes)
	// default=230,000 (one petahash), min=2300 (ten terahash)
	varDiffDefaultSHA = 230000.0 // Starting difficulty
	varDiffMinSHA     = 10000.0  // Minimum difficulty
	minShaDiff        = 10000.0  // Minimum difficulty

	// Scrypt vardiff (diff1 = 2^16 hashes)
	varDiffDefaultScrypt = 500000.0 // Starting difficulty
	varDiffMinScrypt     = 200000.0 // Minimum difficulty
	minScryptDiff        = 200000.0 // Minimum difficulty

	// Common vardiff timing constants
	varDiffTargetTime             = 30 * time.Second  // Target time between shares (30 seconds per share)
	varDiffInitialTimeout         = 60 * time.Second  // Decrease diff if no share within this time (before established)
	varDiffEstablishedTimeout     = 100 * time.Second // Decrease diff if no share within this time (after 30+ shares)
	varDiffAdjustDown             = 0.5               // Multiply difficulty by this when shares come too slow
	varDiffMaxShares              = 60                // Maximum shares to keep in buffer for hashrate calculation
	varDiffAdjustEvery            = 30                // Trigger adjustment after this many new shares
	varDiffEstablishedSharesCount = 30                // After this many shares, miner is "established" (use longer timeout)
)

// varDiffShareRecord tracks a single share for vardiff hashrate calculation
type varDiffShareRecord struct {
	timestamp  time.Time
	difficulty float64
}

// getVarDiffDefaults returns (default, min) vardiff values for an algorithm.
// Max vardiff is dynamically capped at workshare difficulty (never set vardiff > workshare diff).
func getVarDiffDefaults(chain string) (defaultDiff, minDiff float64) {
	switch strings.ToLower(chain) {
	case "kawpow":
		return varDiffDefaultKawpow, varDiffMinKawpow
	case "scrypt":
		return varDiffDefaultScrypt, varDiffMinScrypt
	default: // sha256
		return varDiffDefaultSHA, varDiffMinSHA
	}
}

// adjustVarDiff records a share and adjusts vardiff based on hashrate measurement.
// Uses a sliding window of up to 60 shares, adjusting every 30 shares.
// This provides more stable hashrate estimates while still responding to changes.
// workshareStratumDiff is the workshare difficulty in stratum units - vardiff will never exceed this.
// shareDifficulty is the difficulty of this specific share (may vary between shares).
func (s *Server) adjustVarDiff(sess *session, workshareStratumDiff float64, shareDifficulty float64) bool {
	if !sess.varDiffEnabled {
		return false
	}

	sess.mu.Lock()
	now := time.Now()
	oldDiff := sess.varDiff

	// If this is the first share after a timeout reset, just clear the flag and start fresh.
	// The timeout already decreased difficulty, so we start collecting shares at the new difficulty.
	if sess.varDiffTimeoutReset {
		sess.varDiffTimeoutReset = false
		sess.lastShareTime = now
		// Clear share queue to start fresh measurement at new difficulty
		sess.varDiffShares = sess.varDiffShares[:0]
		sess.mu.Unlock()
		s.logger.WithFields(log.Fields{
			"sid":     sess.id,
			"user":    sess.user,
			"worker":  sess.workerName,
			"varDiff": sess.varDiff,
		}).Debug("first share after timeout reset, starting fresh measurement")
		return false
	}

	// Record this share for hashrate calculation
	sess.varDiffShares = append(sess.varDiffShares, varDiffShareRecord{
		timestamp:  now,
		difficulty: shareDifficulty,
	})
	sess.lastShareTime = now
	sess.varDiffTotalShares++

	// Check if we should adjust (every 30 shares)
	if (sess.varDiffTotalShares == 10) || (len(sess.varDiffShares)%varDiffAdjustEvery == 0 && len(sess.varDiffShares) > 0) {
		// Calculate hashrate from share timing and difficulties
		// Hashrate = sum(difficulty * scale) / total_time
		firstShare := sess.varDiffShares[0]
		lastShare := sess.varDiffShares[len(sess.varDiffShares)-1]
		totalTime := lastShare.timestamp.Sub(firstShare.timestamp).Seconds()

		if totalTime > 0 {
			// Sum up all work done (difficulty * scale factor)
			var totalWork float64
			var scale float64
			switch strings.ToLower(sess.chain) {
			case "scrypt":
				scale = 65536 // 2^16
			default:
				scale = 4294967296 // 2^32
			}

			for _, share := range sess.varDiffShares {
				totalWork += share.difficulty * scale
			}

			// Estimated hashrate = total_work / total_time
			estimatedHashrate := totalWork / totalTime

			// Calculate new difficulty to achieve target share time (30 seconds)
			// Expected shares per second at difficulty D = hashrate / (D * scale)
			// Target: 1 share per 30 seconds = 1/30 shares per second
			// So: hashrate / (newDiff * scale) = 1/30
			// newDiff = hashrate * 30 / scale
			targetTime := varDiffTargetTime.Seconds()
			newDiff := estimatedHashrate * targetTime / scale

			// Enforce algorithm-specific minimum
			_, minDiff := getVarDiffDefaults(sess.chain)
			if newDiff < minDiff {
				newDiff = minDiff
			}

			// Cap vardiff at workshare difficulty - never set vardiff > workshare diff
			if workshareStratumDiff > 0 && newDiff > workshareStratumDiff {
				newDiff = workshareStratumDiff
			}

			sess.varDiff = newDiff

			s.logger.WithFields(log.Fields{
				"sid":               sess.id,
				"user":              sess.user,
				"worker":            sess.workerName,
				"oldDiff":           oldDiff,
				"newDiff":           newDiff,
				"estimatedHashrate": estimatedHashrate,
				"totalTime":         totalTime,
				"shareCount":        len(sess.varDiffShares),
				"totalShares":       sess.varDiffTotalShares,
				"workshareDiff":     workshareStratumDiff,
			}).Info("vardiff adjusted based on hashrate measurement")
		}

		// If we've hit max capacity (60), trim to keep last 30 for next window
		if len(sess.varDiffShares) >= varDiffMaxShares {
			sess.varDiffShares = sess.varDiffShares[varDiffAdjustEvery:]
		}
	}

	newDiff := sess.varDiff
	sess.mu.Unlock()

	return newDiff != oldDiff
}

type session struct {
	dashboard               dashboardSession // Protected by Server.sessionsMu.
	dashboardAwaitingNotify bool             // Protected by mu; display-only identity transition fence.
	responseWriter          *responseWriter
	responseSink            *responseRecorder
	activeTimingTask        uint64 // Protected by jobSendMu.
	lastSHAJob              *job   // Last successful SHA notification; protected by jobSendMu, not timing state.
	timing                  notificationTiming
	eventMu                 sync.Mutex // Only protects event enqueue identity, never network I/O.
	eventRevision           string
	id                      uint64 // unique session ID for log correlation
	conn                    net.Conn
	enc                     *json.Encoder
	dec                     *json.Decoder
	encMu                   sync.Mutex // protects enc writes (broadcasts + responses can race)
	authorized              bool
	authCount               int    // number of mining.authorize requests received
	user                    string // payout address
	workerName              string // worker name (from user.workerName format)
	chain                   string // sha256|scrypt
	job                     *job
	kawJob                  *kawpowJob // kawpow-specific job data
	xnonce1                 []byte
	// vardiff state (per-connection)
	difficulty         float64 // workshare stratum difficulty
	lastSentDifficulty float64 // last difficulty actually sent to miner (to avoid redundant set_difficulty)
	prevSentDifficulty float64 // previous difficulty (for accepting in-flight shares after vardiff increase)
	lastSentTarget     string  // last target sent to kawpow miner (to avoid redundant set_target)
	// version rolling state
	versionRolling bool
	versionMask    uint32
	// job tracking
	mu      sync.Mutex // protects job, jobs, jobSeq, jobHistory, difficulty
	jobs    *lru.Cache[string, *job]
	kawJobs *lru.Cache[string, *kawpowJob] // kawpow job tracking
	jobSeq  uint64
	// share de-duplication (per-connection LRU)
	seenShares *lru.Cache[string, struct{}]
	// cleanup
	done      chan struct{}
	jobTicker *time.Ticker
	// last job sent time for stale broadcast detection
	lastJobSent time.Time
	// jobFrequency controls how often force broadcasts are sent to this miner
	// Configured via username: address.workername.frequency=X (1-20 seconds, supports decimals)
	jobFrequency time.Duration
	// hasCustomFreq is true if the miner explicitly set a frequency via password field
	// When true, ASIC miners only receive updates at that frequency (except auxParentHash changes)
	// When false, ASIC miners receive immediate updates on quaiHeight changes (or quaiParent if parentUpdate=true)
	hasCustomFreq bool
	// jobSendMu serializes sendJobAndNotify calls to prevent concurrent job sends
	// This avoids race conditions between post-submit job refresh, forceBroadcastStale, and broadcastJob
	jobSendMu sync.Mutex
	// minerDifficulty is the custom difficulty set by the miner via password field (d=<difficulty>)
	// If set, shares meeting this difficulty are accepted for liveness tracking, but only
	// shares meeting the workshare difficulty are submitted to the node.
	// nil means use workshare difficulty as the minimum.
	minerDifficulty *float64
	// Vardiff state for automatic difficulty adjustment (when minerDifficulty is nil)
	varDiffEnabled      bool                 // true if using automatic vardiff (no d=X specified)
	varDiff             float64              // current vardiff value
	lastShareTime       time.Time            // when last valid share was received (for vardiff timing)
	varDiffTimeoutReset bool                 // true if lastShareTime was reset due to timeout (not a real share)
	varDiffShares       []varDiffShareRecord // queue of last N shares for hashrate calculation (max 60)
	varDiffTotalShares  uint64               // total shares ever received (to determine if "established")
	totalShares         uint64               // total shares submitted by this miner (for stats)
	invalidShares       uint64               // total invalid shares submitted by this miner (for stats)
	staleShares         uint64               // total stale shares submitted by this miner (for stats)
	// Skip blocks mode - only send every other block (for debugging fast block times)
	skipBlocks       bool // true if miner wants to skip every other block
	skipBlockCounter int  // counter to track which blocks to skip
	// parentUpdate enables ASIC miners to receive Quai parent hash updates (reorgs at same height)
	// Kawpow miners always receive these updates. ASICs only receive them if parentupdate=true in password.
	parentUpdate bool
	lock         uint8
}

// sendJSON safely encodes and sends JSON to the miner (thread-safe).
// Uses a 10-second write deadline to prevent goroutine buildup from slow/stalled clients.
func (s *session) sendJSON(v interface{}) error {
	return s.sendResponse(v, nil)
}

func (s *session) sendResponse(v interface{}, trace *responseTrace) error {
	a := trace.lock(s)
	defer s.encMu.Unlock()
	s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	err := s.encodeResponse(v, a)
	s.conn.SetWriteDeadline(time.Time{}) // clear deadline
	return err
}

// sendMiningNotify acquires the encoder before authorization so a queued writer
// cannot hold the authorization lock. Guarded writes have a short upper bound.
func (s *session) sendMiningNotify(v interface{}, dispatch MiningDispatchFunc) error {
	return s.sendMiningNotifyObserved(v, dispatch, nil, nil, nil)
}

// observer is passive and bounded. It runs under encoder serialization, outside
// the guard callback, so completion and the session timing state have one order.
func (s *session) sendMiningNotifyObserved(v interface{}, dispatch MiningDispatchFunc, observer func(bool, time.Time, error), trace *responseTrace, state *notifyWriteState) (err error) {
	if dispatch == nil && observer == nil {
		err := s.sendJSON(v)
		if state != nil {
			state.authorized, state.started, state.err = true, true, err
		}
		return err
	}
	attempt := trace.lock(s)
	defer s.encMu.Unlock()
	if observer != nil {
		observer(true, time.Now(), nil)
		defer func() { observer(false, time.Now(), err) }()
	}
	write := func() error {
		if state != nil {
			state.authorized = true
		}
		deadline := 10 * time.Second
		if dispatch != nil {
			deadline = 250 * time.Millisecond
		}
		if err := s.conn.SetWriteDeadline(time.Now().Add(deadline)); err != nil && dispatch != nil {
			return err
		}
		defer s.conn.SetWriteDeadline(time.Time{})
		var err error
		if frames, ok := v.(guardedMiningNotification); ok {
			if frames.update != nil {
				err = s.enc.Encode(frames.update)
			}
			v = frames.job
		}
		if err == nil {
			err = s.encodeResponse(v, attempt)
		}
		if state != nil {
			state.started, state.err = true, err
		}
		return err
	}
	if dispatch == nil {
		return write()
	}
	if attempt == nil {
		return dispatch(write)
	}
	attempt.GuardStartNS = responseNow()
	err = dispatch(func() error {
		attempt.GuardEnterNS = responseNow()
		defer func() { attempt.GuardExitNS = responseNow() }()
		return write()
	})
	attempt.GuardEndNS = responseNow()
	attempt.finishGuard(err)
	return err
}

func (s *Server) pendingForDispatch(pow types.PowID, p common.Address, extra []byte, lock uint8) (*types.WorkObject, MiningDispatchFunc, error) {
	w, g, _, err := s.pendingForSubmission(pow, p, extra, lock)
	return w, g, err
}

func (s *Server) pendingForAttributedSubmission(
	powID types.PowID, address common.Address, extra []byte, lock uint8,
) (*types.WorkObject, MiningDispatchFunc,
	func(*types.WorkObject) error,
	func(*types.WorkObject, MiningAttribution) error, error) {

	if backend, ok := s.backend.(AttributedRegisteredMiningBackend); ok {
		work, guard, submit, err :=
			backend.GetPendingHeaderForAttributedSubmission(
				powID, address, extra, lock,
			)
		if err == nil && (guard == nil || submit == nil) {
			return nil, nil, nil, nil,
				fmt.Errorf("attributed backend returned missing authority")
		}
		return work, guard, nil, submit, err
	}

	work, guard, submit, err :=
		s.pendingForSubmission(powID, address, extra, lock)
	return work, guard, submit, nil, err
}

func (s *Server) pendingForSubmission(powID types.PowID, address common.Address, extra []byte, lock uint8) (*types.WorkObject, MiningDispatchFunc, func(*types.WorkObject) error, error) {
	if backend, ok := s.backend.(RegisteredMiningBackend); ok {
		work, guard, submit, err := backend.GetPendingHeaderForSubmission(powID, address, extra, lock)
		if err == nil && (guard == nil || submit == nil) {
			return nil, nil, nil, fmt.Errorf("registered backend returned missing authority")
		}
		return work, guard, submit, err
	}
	if backend, ok := s.backend.(GuardedMiningBackend); ok {
		work, dispatch, err := backend.GetPendingHeaderForDispatch(powID, address, extra, lock)
		if err == nil && dispatch == nil {
			return nil, nil, nil, fmt.Errorf("guarded mining backend returned no dispatch guard")
		}
		return work, dispatch, nil, err
	}
	work, err := s.backend.GetPendingHeader(powID, address, extra, lock)
	return work, nil, nil, err
}

type job struct {
	continuation     SHAContinuation
	minerSettings    shaMinerSettings
	notified         atomic.Int64           // Successful write completion, observational only.
	timingSession    uint64                 // Immutable originating session; never authorizes fallback.
	timing           *miningdiag.Event      // Immutable registration observations only.
	pendingSnapshot  miningmetrics.Snapshot // Observed before dropping the full body.
	submit           func(*types.WorkObject) error
	submitAttributed func(*types.WorkObject, MiningAttribution) error
	dispatch         MiningDispatchFunc
	localGuard       MiningDispatchFunc
	issued           *issuedShare
	id               string
	version          uint32
	prevHashLE       string
	nBits            uint32
	nTime            uint32
	merkleBranch     []string
	coinb1           string
	coinb2           string
	// Header-only pending (body is nil) - body is retrieved from pendingBodies cache
	pending *types.WorkObject
	// Key to look up the full block body in Server.pendingBodies cache
	// This enables many-to-one mapping: many miners share one cached body
	bodyCacheKey common.Hash
}

// handleConn handles a stratum connection for a specific algorithm.
// The algorithm is determined by which port the miner connected to.
func (s *Server) handleConn(c net.Conn, algorithm string) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.WithFields(log.Fields{"error": r, "stack": string(debug.Stack()), "algo": algorithm}).Error("Stratum handle connection panic")
		}
	}()

	defer s.trackConn(c, false)
	defer c.Close()
	defer s.activeConns.Add(-1)    // Decrement connection counter on exit
	defer RecordConnectionClosed() // Record connection close for metrics
	// Set a longer initial read deadline - will be extended on each message
	// Use SetReadDeadline (not SetDeadline) to avoid overriding the 10s write deadline in sendJSON
	_ = c.SetReadDeadline(time.Now().Add(livenessTimeout))
	reader := &messageLimitReader{r: c, limit: maxStratumMessageSize}
	dec := json.NewDecoder(bufio.NewReader(reader))
	var timedWriter *responseWriter
	var responseSink *responseRecorder
	var writer io.Writer = c
	if s.config.TimingDiagnostics {
		reader.readTiming = &requestReadTiming{}
		timedWriter = &responseWriter{conn: c}
		writer = timedWriter
		responseSink = s.responseDiagnostics
		if responseSink == nil {
			responseSink = processResponses()
		}
	}
	enc := json.NewEncoder(writer)

	seenShares, _ := lru.New[string, struct{}](seenSharesSize)
	jobsCache, _ := lru.New[string, *job](jobsCacheSize)
	kawJobsCache, _ := lru.New[string, *kawpowJob](jobsCacheSize)

	sess := &session{
		id:             s.sessionIDCounter.Add(1),
		responseSink:   responseSink,
		responseWriter: timedWriter,
		conn:           c,
		enc:            enc,
		dec:            dec,
		chain:          algorithm, // Set algorithm from the port they connected to
		jobs:           jobsCache,
		kawJobs:        kawJobsCache,
		seenShares:     seenShares,
		done:           make(chan struct{}),
		jobFrequency:   defaultJobFrequency, // Default 5 seconds, can be overridden via username
	}

	// Cleanup function for goroutines
	defer func() {
		s.unregisterSession(sess)
		if sess.authorized && sess.user != "" {
			s.stats.WorkerDisconnected(sess.user, sess.workerName, algorithm)
		}
		close(sess.done)
		if sess.jobTicker != nil {
			sess.jobTicker.Stop()
		}
	}()

	var response responseTrace
	var pendingResponse *responseTrace
	defer func() { pendingResponse.finish() }()
	for {
		pendingResponse.finish()
		pendingResponse = nil
		var decodeOffset int64
		if responseSink != nil {
			decodeOffset = dec.InputOffset()
		}
		req, err := decodeStratumRequest(dec, reader)
		receivedAt := time.Now() // Full request decoded, before deadlines, locks or proof work.
		if err != nil {
			if err == io.EOF {
				if sess.authorized {
					s.logger.WithFields(log.Fields{
						"sid":    sess.id,
						"user":   sess.user,
						"worker": sess.workerName,
						"algo":   algorithm,
					}).Debug("Miner disconnected (EOF)")
				}
			}
			if sess.authorized {
				s.logger.WithFields(log.Fields{
					"sid":    sess.id,
					"user":   sess.user,
					"worker": sess.workerName,
					"algo":   algorithm,
					"error":  err.Error(),
				}).Debug("Miner disconnected (read error)")
			}
			return
		}
		// Extend read deadline on each message received
		_ = c.SetReadDeadline(time.Now().Add(livenessTimeout))
		switch req.Method {
		case "mining.subscribe":
			// Response differs by algorithm:
			// - Kawpow: [nil, "00"] - extranonce not used (64-bit header nonce is sufficient)
			// - sha256/scrypt: [[subscriptions], extranonce1, extranonce2_size]
			if sess.chain == "kawpow" {
				// Kawpow doesn't use extranonce - the 64-bit header nonce provides enough search space
				// Random byte for session identification (not used in mining)
				x1 := make([]byte, 1)
				if _, err := crand.Read(x1); err != nil {
					s.logger.WithField("error", err).Error("failed to generate random extranonce1 (kawpow)")
					sess.conn.Close()
					return
				}
				result := []interface{}{
					nil,                    // Session ID (not used for resuming)
					hex.EncodeToString(x1), // extranonce1 - random, for session identification
				}
				if err := sess.sendJSON(stratumResp{ID: req.ID, Result: result, Error: nil}); err != nil {
					s.logger.WithFields(log.Fields{"error": err, "remoteAddr": sess.conn.RemoteAddr().String()}).Error("failed to send mining.subscribe response (kawpow)")
					sess.conn.Close()
					return
				}
			} else {
				// sha256/scrypt use extranonce for coinbase modification
				// Random 4 bytes ensures each session has unique coinbase search space
				x1 := make([]byte, 4)
				if _, err := crand.Read(x1); err != nil {
					s.logger.WithField("error", err).Error("failed to generate random extranonce1")
					sess.conn.Close()
					return
				}
				sess.xnonce1 = x1
				result := []interface{}{
					[]interface{}{
						[]interface{}{"mining.set_difficulty", "1"},
						[]interface{}{"mining.notify", "1"},
					},
					hex.EncodeToString(x1),
					4, // extranonce2_size (4 bytes for wider miner compatibility)
				}
				if err := sess.sendJSON(stratumResp{ID: req.ID, Result: result, Error: nil}); err != nil {
					s.logger.WithFields(log.Fields{"error": err, "remoteAddr": sess.conn.RemoteAddr().String()}).Error("failed to send mining.subscribe response (sha256/scrypt)")
					sess.conn.Close()
					return
				}
			}
		case "mining.extranonce.subscribe":
			if err := sess.sendJSON(stratumResp{ID: req.ID, Result: true, Error: nil}); err != nil {
				s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send mining.extranonce.subscribe response")
			}
		case "mining.configure":
			// BIP 310: params = [extensions_array, params_map]
			// extensions_array: ["version-rolling", "minimum-difficulty", ...]
			// params_map: {"version-rolling.mask": "1fffe000", ...}
			//
			// Always accept version-rolling with a fixed mask.
			// This is simpler and compatible with all miners.
			wantsVersionRolling := false

			// Check if miner requested version-rolling
			if len(req.Params) >= 1 {
				// First param can be either:
				// - array of strings (BIP 310 compliant): ["version-rolling", ...]
				// - array of interfaces (some miners): [["version-rolling", {...}], ...]
				switch extensions := req.Params[0].(type) {
				case []interface{}:
					for _, ext := range extensions {
						if extStr, ok := ext.(string); ok && extStr == "version-rolling" {
							wantsVersionRolling = true
							break
						}
						// Some miners send nested arrays like [["version-rolling", params]]
						if extArr, ok := ext.([]interface{}); ok && len(extArr) > 0 {
							if extStr, ok := extArr[0].(string); ok && extStr == "version-rolling" {
								wantsVersionRolling = true
								break
							}
						}
					}
				}
			}

			// Build response - always indicate support for version-rolling if requested
			resp := map[string]interface{}{}
			if wantsVersionRolling {
				sess.mu.Lock()
				sess.versionRolling = true
				sess.versionMask = 0x1fffe000 // Standard mask (bits 13-28)
				sess.mu.Unlock()
				resp["version-rolling"] = true
				resp["version-rolling.mask"] = fmt.Sprintf("%08x", sess.versionMask)
				resp["version-rolling.min-bit-count"] = 0
				s.logger.WithField("mask", fmt.Sprintf("0x%08x", sess.versionMask)).Info("VERSION-ROLLING enabled")
			}
			if err := sess.sendJSON(stratumResp{ID: req.ID, Result: resp, Error: nil}); err != nil {
				s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send mining.configure response")
			}

			// Send mining.set_version_mask for miners that expect it after configure
			sess.mu.Lock()
			vr := sess.versionRolling
			sess.mu.Unlock()
			if vr {
				note := map[string]interface{}{"id": nil, "method": "mining.set_version_mask", "params": []interface{}{fmt.Sprintf("%08x", sess.versionMask)}}
				if err := sess.sendJSON(note); err != nil {
					s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send mining.set_version_mask")
				}
			}
		case "mining.authorize":
			sess.authCount++
			if sess.authCount > maxAuthorizationsPerSession {
				s.logger.WithFields(log.Fields{"sid": sess.id, "user": sess.user}).Warn("too many mining.authorize requests, closing connection")
				_ = sess.sendJSON(stratumResp{ID: req.ID, Result: false, Error: "too many authorize requests"})
				return
			}
			// Track old worker name to handle re-authorization
			sess.mu.Lock()
			oldUser, oldWorkerName := sess.user, sess.workerName
			wasAuthorized := sess.authorized
			sess.mu.Unlock()

			newUser, newWorkerName := "", ""
			if len(req.Params) >= 1 {
				if u, ok := req.Params[0].(string); ok {
					// Parse username format: address.workername
					// Examples:
					//   0x1234...          -> user=0x1234..., worker=default
					//   0x1234...rig1      -> user=0x1234..., worker=rig1
					newUser, newWorkerName = parseUsername(u)
				}
			}
			// Require an exact nonzero hexadecimal payout in this zone before
			// changing the session. HexToAddress alone can pad or truncate input.
			address := common.HexToAddress(newUser, s.backend.NodeLocation())
			if _, err := address.InternalAddress(); err != nil || !common.IsHexAddress(newUser) || address.Equal(common.Zero) {
				s.logger.WithFields(log.Fields{
					"sid":   sess.id,
					"user":  newUser,
					"error": err,
				}).Warn("invalid miner payout address")
				if err := sess.sendJSON(stratumResp{ID: req.ID, Result: false, Error: "require a nonzero hexadecimal payout address in this zone"}); err != nil {
					s.logger.WithFields(log.Fields{"error": err, "worker": newUser + "." + newWorkerName}).Error("failed to send mining.authorize rejection")
					sess.conn.Close()
					return
				}
				continue
			}
			// Parse password for optional difficulty, frequency, skip, and parentupdate settings
			// Format: d=<difficulty>,frequency=<seconds>,skip=<true|false>,parentupdate=<true|false>
			sess.mu.Lock()
			newDifficulty := sess.minerDifficulty
			newFrequency := time.Duration(0)
			newSkipBlocks, newLock, newParentUpdate := sess.skipBlocks, sess.lock, sess.parentUpdate
			sess.mu.Unlock()
			if len(req.Params) >= 2 {
				if p, ok := req.Params[1].(string); ok {
					var err error
					newDifficulty, newFrequency, newSkipBlocks, newLock, newParentUpdate, err = parsePassword(p)
					if err != nil {
						s.logger.WithFields(log.Fields{
							"sid":   sess.id,
							"user":  newUser,
							"error": err,
						}).Warn("Error parsing password")
						if err := sess.sendJSON(stratumResp{ID: req.ID, Result: false, Error: err.Error()}); err != nil {
							s.logger.WithFields(log.Fields{"error": err, "worker": newUser + "." + newWorkerName}).Error("failed to send mining.authorize rejection")
							sess.conn.Close()
							return
						}
						continue
					}
				}
			}
			// Serialize identity changes with the actual issued-job writer.
			// Poll and renewal can enqueue concurrently, but they must not
			// construct or notify a job across a payout reauthorization.
			sess.jobSendMu.Lock()
			if wasAuthorized && (!strings.EqualFold(oldUser, newUser) || oldWorkerName != newWorkerName) {
				// A new identity must not inherit non-clean SHA continuation.
				sess.lastSHAJob = nil
			}
			sess.mu.Lock()
			sess.user, sess.workerName = newUser, newWorkerName
			sess.minerDifficulty = newDifficulty
			sess.skipBlocks, sess.lock, sess.parentUpdate = newSkipBlocks, newLock, newParentUpdate
			if sess.minerDifficulty != nil && *sess.minerDifficulty < minShaDiff && sess.chain == "sha256" {
				minShaDiff_ := minShaDiff
				sess.minerDifficulty = &minShaDiff_
			}
			if sess.minerDifficulty != nil && *sess.minerDifficulty < minScryptDiff && sess.chain == "scrypt" {
				minScryptDiff_ := minScryptDiff
				sess.minerDifficulty = &minScryptDiff_
			}
			if sess.minerDifficulty != nil && sess.chain == "kawpow" {
				diff := *sess.minerDifficulty
				minKawpowDiff_ := varDiffMinKawpow
				// If *sess.minerDifficulty is greater than million, interpret as number of hashes,
				// otherwise treat is as scaled down value
				if diff > diffHashesInterpretationThresholdD {
					diff = *sess.minerDifficulty / 4294967296
				}
				if diff < varDiffMinKawpow {
					sess.minerDifficulty = &minKawpowDiff_
				}
			}
			if newFrequency > 0 {
				sess.jobFrequency = newFrequency // Password frequency overrides username frequency
				sess.hasCustomFreq = true        // Track that freq was explicitly set
			}
			// Initialize lastShareTime for liveness tracking (all sessions, not just vardiff)
			sess.lastShareTime = time.Now()
			// Initialize vardiff if enabled and miner didn't specify a static difficulty
			// If vardiff is disabled and no d=X, workshare difficulty will be used (handled in sendJobAndNotify)
			if sess.minerDifficulty == nil && s.config.VarDiffEnabled {
				sess.varDiffEnabled = true
				defaultDiff, _ := getVarDiffDefaults(sess.chain)
				sess.varDiff = defaultDiff
				sess.varDiffShares = make([]varDiffShareRecord, 0, varDiffMaxShares)
			}
			// Algorithm is determined by which port the miner connected to (set in handleConn)
			sess.authorized = true
			sess.mu.Unlock()
			// Keep accounting keyed by the old identity until it is disconnected.
			if wasAuthorized && (!strings.EqualFold(oldUser, newUser) || oldWorkerName != newWorkerName) {
				s.stats.WorkerDisconnected(oldUser, oldWorkerName, sess.chain)
			}
			s.registerSession(sess)                                     // Register for broadcasts
			s.stats.WorkerConnected(newUser, newWorkerName, sess.chain) // Track worker in stats
			sess.mu.Lock()
			logFields := log.Fields{
				"sid":          sess.id,
				"user":         sess.user,
				"worker":       sess.workerName,
				"chain":        sess.chain,
				"powID":        powIDFromChain(sess.chain),
				"jobFrequency": sess.jobFrequency.Seconds(),
				"remoteAddr":   sess.conn.RemoteAddr().String(),
			}
			if sess.minerDifficulty != nil {
				logFields["minerDifficulty"] = *sess.minerDifficulty
			} else if sess.varDiffEnabled {
				logFields["varDiff"] = sess.varDiff
				logFields["varDiffEnabled"] = true
			}
			if sess.skipBlocks {
				logFields["skipBlocks"] = true
			}
			if sess.parentUpdate {
				logFields["parentUpdate"] = true
			}
			sess.mu.Unlock()
			s.logger.WithFields(logFields).Info("miner authorized")
			authErr := sess.sendJSON(stratumResp{ID: req.ID, Result: true, Error: nil})
			sess.jobSendMu.Unlock()
			if authErr != nil {
				s.logger.WithFields(log.Fields{"error": authErr, "worker": newUser + "." + newWorkerName}).Error("failed to send mining.authorize success")
				sess.conn.Close()
				return
			}
			// Send a fresh job with miner difficulty based on workshare diff
			if _, managed := s.backend.(MiningRevisionBackend); managed {
				s.jobPool.submit(sess, true)
			} else if err := s.sendJobAndNotify(sess, true); err != nil {
				s.logger.WithField("error", err).Error("makeJob error")
				s.wg.Add(1)
				// Keep trying to send a job every few seconds if it fails
				go func() {
					defer s.wg.Done()
					for i := 0; i < 10; i++ {
						select {
						case <-sess.done:
							return
						case <-time.After(2 * time.Second):
							// Check if job was created successfully (under lock to avoid race)
							sess.mu.Lock()
							hasJob := sess.job != nil || sess.kawJobs.Len() > 0
							sess.mu.Unlock()
							if hasJob {
								return // job was created successfully
							}
							s.logger.WithField("attempt", i+1).Info("retrying makeJob")
							if err := s.sendJobAndNotify(sess, true); err == nil {
								s.logger.Info("makeJob retry successful")
								return
							}
						}
					}
				}()
			}
			// Note: Job updates are now handled by the central template polling loop
			// started in Server.Start(), not per-session tickers
		case "mining.submit":
			if responseSink != nil {
				response = responseTrace{sink: responseSink, event: responseEvent{
					Kind: "submit", Session: sess.id, Algorithm: uint32(powIDFromChain(sess.chain)),
					DecodeNS: miningdiag.MonotonicNS(receivedAt),
				}}
				if first := reader.readTiming.first(decodeOffset, dec.InputOffset()); !first.IsZero() {
					response.event.ReceiptNS = miningdiag.MonotonicNS(first)
				}
				pendingResponse = &response
			}
			if !sess.authorized {
				pendingResponse.markDecision(s.recordEarlyShareRejection(sess, receivedAt, rejectOther, "ingress"), false, "")
				pendingResponse.prepare()
				if err := sess.sendResponse(stratumResp{ID: req.ID, Result: false, Error: "unauthorized worker"}, pendingResponse); err != nil {
					s.logger.WithFields(log.Fields{"error": err, "sid": sess.id}).Debug("failed to send mining.submit unauthorized")
				}
				continue
			}
			// Kawpow uses different submit format: [worker, job_id, nonce, header_hash, mix_hash]
			// sha256/scrypt uses: [worker, job_id, ex2, ntime, nonce, version_bits?]
			if powIDFromChain(sess.chain) == types.Kawpow {
				if len(req.Params) < 5 {
					pendingResponse.markDecision(s.recordEarlyShareRejection(sess, receivedAt, rejectMalformed, "ingress"), false, "")
					pendingResponse.prepare()
					if err := sess.sendResponse(stratumResp{ID: req.ID, Result: false, Error: "bad kawpow params"}, pendingResponse); err != nil {
						s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send mining.submit bad params (kawpow)")
					}
					continue
				}
				// Kawpow params: [worker, job_id, nonce, header_hash, mix_hash]
				jobID, _ := req.Params[1].(string)
				receiptTiming := s.receivedShareTiming(sess, jobID, receivedAt)
				nonceHex, _ := req.Params[2].(string)
				headerHashHex, _ := req.Params[3].(string)
				mixHashHex, _ := req.Params[4].(string)
				// Look up the submitted job by ID - check session cache first, then global cache
				kawJob, ok := sess.kawJobs.Peek(jobID)
				sess.mu.Lock()
				difficulty := sess.difficulty // snapshot for stats
				sess.mu.Unlock()
				if !ok {
					// Fallback to global cache (handles reconnecting miners)
					kawJob, ok = s.globalKawJobs.Peek(jobID)
					if !ok || kawJob.issued != nil {
						sess.mu.Lock()
						sess.staleShares++
						sess.mu.Unlock()
						s.logger.WithFields(log.Fields{"jobID": jobID, "sessionKnown": sess.kawJobs.Len(), "globalKnown": s.globalKawJobs.Len(), "worker": sess.user + "." + sess.workerName}).Error("unknown or stale kawpow jobID")
						s.stats.ShareSubmitted(sess.user, sess.workerName, sess.chain, difficulty, false, true) // stale share
						decision := shareDecision{reason: rejectUnknownJob, stage: "job_lookup", lookup: "failed"}
						s.stats.recordShareDecision(sess.user, sess.workerName, sess.chain, decision)
						pendingResponse.markDecision(s.shareResultTiming(receiptTiming, errors.New("unknown job"), &decision), false, receiptTiming.JobID)
						pendingResponse.prepare()
						if err := sess.sendResponse(stratumResp{ID: req.ID, Result: false, Error: "nojob"}, pendingResponse); err != nil {
							s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send mining.submit stale job (kawpow)")
						}
						continue
					}
					s.logger.WithFields(log.Fields{"jobID": jobID, "worker": sess.user + "." + sess.workerName}).Debug("kawpow job found in global cache (reconnected miner)")
				}

				// Submit kawpow share
				decision := shareDecision{lookup: "passed"}
				shareErr := s.submitKawpowShare(sess, kawJob, nonceHex, headerHashHex, mixHashHex, &decision)
				decision.finish(shareErr)
				s.stats.recordShareDecision(sess.user, sess.workerName, sess.chain, decision)
				pendingResponse.markDecision(s.shareResultTiming(receiptTiming, shareErr, &decision), shareErr == nil, receiptTiming.JobID)
				if err := shareErr; err != nil {
					sess.mu.Lock()
					sess.invalidShares++
					invalidCount := sess.invalidShares
					sess.mu.Unlock()
					s.stats.ShareSubmitted(sess.user, sess.workerName, sess.chain, difficulty, false, false) // invalid share
					s.logger.WithFields(shareGuardFields(log.Fields{
						"sid":           sess.id,
						"worker":        sess.user + "." + sess.workerName,
						"reason":        err.Error(),
						"nonce":         nonceHex,
						"jobID":         jobID,
						"invalidShares": invalidCount,
					}, decision.stage, err)).Warn("invalid share rejected (kawpow)")
					pendingResponse.prepare()
					if err := sess.sendResponse(stratumResp{ID: req.ID, Result: false, Error: err.Error()}, pendingResponse); err != nil {
						s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send mining.submit invalid share (kawpow)")
					}
				} else {
					// Note: valid share is already recorded in submitKawpowShare with difficulty info
					s.logger.WithFields(log.Fields{"addr": sess.user, "nonce": nonceHex, "mixHash": mixHashHex, "sid": sess.id, "jobID": jobID}).Info("kawpow submit accepted")
					// Don't remove job - allow multiple shares per job (different nonces)
					// Duplicate nonces are detected by seenShares LRU in submitKawpowShare
					if err := s.acknowledgeShare(sess, req.ID, shareAuthority(kawJob.localGuard, kawJob.dispatch), true, pendingResponse); err != nil {
						s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Error("failed to send mining.submit accepted (kawpow)")
						sess.conn.Close()
						return
					}
				}
				continue
			}

			// sha256/scrypt submit handling
			if len(req.Params) < 5 {
				pendingResponse.markDecision(s.recordEarlyShareRejection(sess, receivedAt, rejectMalformed, "ingress"), false, "")
				pendingResponse.prepare()
				if err := sess.sendResponse(stratumResp{ID: req.ID, Result: false, Error: "bad params"}, pendingResponse); err != nil {
					s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send mining.submit bad params (sha256/scrypt)")
				}
				continue
			}
			// params: [user, job_id, ex2, ntime, nonce, version_bits (optional)]
			jobID, _ := req.Params[1].(string)
			receiptTiming := s.receivedShareTiming(sess, jobID, receivedAt)
			ex2hex, _ := req.Params[2].(string)
			ntimeHex, _ := req.Params[3].(string)
			nonceHex, _ := req.Params[4].(string)
			var versionBits string
			if len(req.Params) >= 6 {
				versionBits, _ = req.Params[5].(string)
			}

			// Look up the submitted job by ID - check session cache first, then global cache
			sess.mu.Lock()
			difficulty := sess.difficulty // snapshot for stats
			sess.mu.Unlock()
			j, ok := sess.jobs.Peek(jobID)
			if !ok {
				// Fallback to global cache (handles reconnecting miners)
				j, ok = s.globalJobs.Peek(jobID)
				if !ok || j.issued != nil {
					sess.mu.Lock()
					sess.staleShares++
					sess.mu.Unlock()
					s.logger.WithFields(log.Fields{"jobID": jobID, "sessionKnown": sess.jobs.Len(), "globalKnown": s.globalJobs.Len(), "worker": sess.user + "." + sess.workerName}).Error("unknown or stale jobID")
					s.stats.ShareSubmitted(sess.user, sess.workerName, sess.chain, difficulty, false, true) // stale share
					decision := shareDecision{reason: rejectUnknownJob, stage: "job_lookup", lookup: "failed"}
					s.stats.recordShareDecision(sess.user, sess.workerName, sess.chain, decision)
					pendingResponse.markDecision(s.shareResultTiming(receiptTiming, errors.New("unknown job"), &decision), false, receiptTiming.JobID)
					pendingResponse.prepare()
					sess.sendResponse(stratumResp{
						ID:     req.ID,
						Result: false,
						Error:  "stale",
					}, pendingResponse)
					continue
				}
				s.logger.WithFields(log.Fields{"jobID": jobID, "worker": sess.user + "." + sess.workerName}).Debug("job found in global cache (reconnected miner)")
			}
			// apply nonce into AuxPow header and submit as workshare
			// Pass j directly to avoid TOCTOU race where sess.job could be replaced by concurrent sendJobAndNotify
			decision := shareDecision{lookup: "passed"}
			refreshJob, err := s.submitAsWorkShare(sess, j, ex2hex, ntimeHex, nonceHex, versionBits, &decision)
			decision.finish(err)
			s.stats.recordShareDecision(sess.user, sess.workerName, sess.chain, decision)
			pendingResponse.markDecision(s.shareResultTiming(receiptTiming, err, &decision), err == nil, receiptTiming.JobID)
			if err != nil {
				sess.mu.Lock()
				sess.invalidShares++
				invalidCount := sess.invalidShares
				sess.mu.Unlock()
				s.stats.ShareSubmitted(sess.user, sess.workerName, sess.chain, difficulty, false, false) // invalid share
				s.logger.WithFields(shareGuardFields(log.Fields{
					"sid":           sess.id,
					"worker":        sess.user + "." + sess.workerName,
					"chain":         sess.chain,
					"reason":        err.Error(),
					"nonce":         nonceHex,
					"jobID":         jobID,
					"invalidShares": invalidCount,
				}, decision.stage, err)).Warn("invalid share rejected (sha256/scrypt)")
				pendingResponse.prepare()
				if err := sess.sendResponse(stratumResp{ID: req.ID, Result: false, Error: err.Error()}, pendingResponse); err != nil {
					s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send mining.submit invalid share (sha256/scrypt)")
				}
			} else {
				// Note: valid share is already recorded in submitAsWorkShare with difficulty info
				s.logger.WithFields(log.Fields{"addr": sess.user, "chain": sess.chain, "nonce": nonceHex, "sid": sess.id, "jobID": jobID}).Info("submit accepted")
				// Don't remove job - allow multiple shares per job (different nonces)
				// Duplicate nonces are detected by seenShares LRU in submitAsWorkShare
				if err := s.acknowledgeShare(sess, req.ID, shareAuthority(j.localGuard, j.dispatch), refreshJob, pendingResponse); err != nil {
					s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Error("failed to send mining.submit accepted (sha256/scrypt)")
					sess.conn.Close()
					return
				}
			}
		case "eth_submitHashrate":
			// Kawpow miners (e.g., kawpowminer) submit hashrate reports
			// Params: [hashrate_hex (0x-prefixed), worker_id_hex (0x-prefixed)]
			if len(req.Params) >= 2 {
				hashrateHex, _ := req.Params[0].(string)
				workerID, _ := req.Params[1].(string)
				// Parse hashrate from hex (strip 0x prefix if present)
				hashrateHex = strings.TrimPrefix(hashrateHex, "0x")
				hashrate, err := strconv.ParseUint(hashrateHex, 16, 64)
				if err == nil {
					s.logger.WithFields(log.Fields{
						"sid":        sess.id,
						"worker":     sess.user + "." + sess.workerName,
						"hashrate":   hashrate,
						"hashrateHR": formatAlgoHashrate(float64(hashrate), "kawpow"),
						"workerID":   workerID,
					}).Info("eth_submitHashrate received")
				}
			}
			// Always respond with success
			if err := sess.sendJSON(stratumResp{ID: req.ID, Result: true, Error: nil}); err != nil {
				s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send eth_submitHashrate response")
			}
		case "mining.get_transactions":
			// Return empty array - AuxPoW mining has no user transactions in the template
			if err := sess.sendJSON(stratumResp{ID: req.ID, Result: []interface{}{}, Error: nil}); err != nil {
				s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send mining.get_transactions response")
			}
		default:
			s.logger.WithFields(log.Fields{
				"sid":    sess.id,
				"user":   sess.user,
				"worker": sess.workerName,
				"method": req.Method,
			}).Debug("Unknown stratum method")
			if err := sess.sendJSON(stratumResp{ID: req.ID, Result: nil, Error: nil}); err != nil {
				s.logger.WithFields(log.Fields{"error": err, "method": req.Method, "worker": sess.user + "." + sess.workerName}).Debug("failed to send response for unknown method")
			}
		}
	}
}

// workerIdentity snapshots mutable authorization labels for asynchronous
// schedulers. The immutable job remains protected by jobSendMu.
func (sess *session) workerIdentity() (string, string) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.user, sess.workerName
}

// sendJobAndNotify creates a new job, sets miner difficulty using SHA workshare diff,
// and sends set_difficulty followed by mining.notify.
// The clean parameter indicates whether the miner should abandon current work (new block).
// This function is serialized per-session via jobSendMu to prevent race conditions
// between post-submit job refresh, forceBroadcastStale, and broadcastJob.
func (s *Server) sendJobAndNotify(sess *session, clean bool) error {
	_, err := s.sendJobForRevision(sess, clean, "")
	return err
}

// Recheck after waiting for the session writer. The queue check alone cannot
// coalesce tasks already dequeued by concurrent workers. Never hold eventMu
// while constructing work or writing; the backend guard remains authoritative.
func (s *Server) sendJobForRevision(sess *session, clean bool, revision string, taskID ...uint64) (bool, error) {
	waiting := time.Now()
	sess.jobSendMu.Lock()
	defer sess.jobSendMu.Unlock()
	if len(taskID) != 0 {
		sess.activeTimingTask = taskID[0]
	}
	defer func() { sess.activeTimingTask = 0 }()
	e := miningdiag.Event{Kind: miningdiag.ClientJobReady, Task: sess.activeTimingTask, StartedMonotonicNS: miningdiag.MonotonicNS(waiting), DurationNS: time.Since(waiting).Nanoseconds()}
	if revision != "" {
		sess.eventMu.Lock()
		current := sess.eventRevision == revision
		sess.eventMu.Unlock()
		if !current {
			e.Kind = miningdiag.ClientJobSkipped
			s.emitTiming(sess, e)
			return false, nil
		}
	}
	s.emitTiming(sess, e)
	return true, s.sendJobAndNotifyLocked(sess, clean)
}

// Caller owns jobSendMu.
func (s *Server) sendJobAndNotifyLocked(sess *session, clean bool) error {
	started := time.Now()

	// Kawpow uses a different stratum format
	if powIDFromChain(sess.chain) == types.Kawpow {
		s.logger.WithField("chain", sess.chain).Debug("routing to kawpow stratum")
		return s.sendKawpowJob(sess, clean)
	}
	s.logger.WithField("chain", sess.chain).Debug("routing to sha256/scrypt stratum")

	j, err := s.makeJob(sess)
	if err != nil {
		return err
	}
	// Assign a unique job ID and track it (protected by session mutex)
	sess.mu.Lock()
	j.id = s.newJobID()
	sess.job = j
	sess.jobs.Add(j.id, j)
	sess.mu.Unlock()
	// Also add to global cache (backup for reconnecting miners)
	s.globalJobs.Add(j.id, j)
	s.logger.WithFields(log.Fields{"jobID": j.id, "chain": sess.chain}).Info("notify job")

	// Stratum difficulty mapping:
	// - SHA256: stratumDiff = workshareDiff / 2^32 (diff1 = 4294967296 hashes)
	// - Scrypt: stratumDiff = workshareDiff / 2^16 (diff1 = 65536 hashes)
	const (
		sha256Diff1 = 4294967296.0 // 2^32
		scryptDiff1 = 65536.0      // 2^16
	)

	// Calculate workshare stratum difficulty from pending header
	var workshareStratumDiff float64 = minShaDiff
	switch powIDFromChain(sess.chain) {
	case types.SHA_BTC, types.SHA_BCH:
		if j.pending != nil && j.pending.WorkObjectHeader() != nil && j.pending.WorkObjectHeader().ShaDiffAndCount() != nil && j.pending.WorkObjectHeader().ShaDiffAndCount().Difficulty() != nil {
			sd := j.pending.WorkObjectHeader().ShaDiffAndCount().Difficulty()
			diffF, _ := new(big.Float).Quo(new(big.Float).SetInt(sd), big.NewFloat(sha256Diff1)).Float64()
			if diffF > 0 {
				workshareStratumDiff = diffF
			}
			s.logger.WithFields(log.Fields{"sha256Diff": sd.String(), "minerDiff": workshareStratumDiff}).Debug("sendJobAndNotify sha256 diff")
		} else {
			s.logger.WithField("fallback", workshareStratumDiff).Debug("sendJobAndNotify: no sha256 diff available, using fallback")
		}
	case types.Scrypt:
		workshareStratumDiff = minScryptDiff
		if j.pending != nil && j.pending.WorkObjectHeader() != nil && j.pending.WorkObjectHeader().ScryptDiffAndCount() != nil && j.pending.WorkObjectHeader().ScryptDiffAndCount().Difficulty() != nil {
			sd := j.pending.WorkObjectHeader().ScryptDiffAndCount().Difficulty()
			diffF, _ := new(big.Float).Quo(new(big.Float).SetInt(sd), big.NewFloat(scryptDiff1)).Float64()
			if diffF > 0 {
				workshareStratumDiff = diffF
			}
			s.logger.WithFields(log.Fields{"ScryptDiff": sd.String(), "minerDiff": workshareStratumDiff}).Debug("sendJobAndNotify Scrypt diff")
		} else {
			s.logger.WithField("fallback", workshareStratumDiff).Debug("sendJobAndNotify: No Scrypt diff available, using fallback")
		}
	}

	// Lock once for all session field access
	sess.mu.Lock()

	// Store workshare difficulty
	sess.difficulty = workshareStratumDiff

	// Determine miner difficulty - Priority: 1) miner-specified d=X, 2) vardiff, 3) workshare difficulty
	// Vardiff is capped at workshare difficulty - no point making miners work harder than network requires
	minerDiff := workshareStratumDiff
	var diffSource string
	if sess.minerDifficulty != nil && *sess.minerDifficulty > 0 {
		minerDiff = *sess.minerDifficulty
		diffSource = "miner-specified"
	} else if sess.varDiffEnabled {
		minerDiff = sess.varDiff
		// Cap vardiff at workshare difficulty
		if minerDiff > workshareStratumDiff {
			minerDiff = workshareStratumDiff
		}
		diffSource = "vardiff"
	} else {
		diffSource = "workshare"
	}

	// Capture miner interpretation with this job, independently of timing.
	j.minerSettings = shaMinerSettings{minerDiff, string(sess.xnonce1), sess.versionRolling, sess.versionMask}
	if j.issued != nil {
		j.issued.difficulty = minerDiff
		j.issued.worker = sess.user + "." + sess.workerName
		j.issued.target, _ = new(big.Int).SetString(experimentalSHATarget(minerDiff, powIDFromChain(sess.chain)), 16)
	}

	// Check if difficulty changed since last send
	diffChanged := sess.lastSentDifficulty != minerDiff
	guarded := j.issued != nil && j.dispatch != nil
	if diffChanged && !guarded {
		// Save previous difficulty for accepting in-flight shares
		sess.prevSentDifficulty = sess.lastSentDifficulty
		sess.lastSentDifficulty = minerDiff
	}

	sess.mu.Unlock()

	// Only send set_difficulty if the difficulty actually changed
	var update interface{}
	if diffChanged {
		s.logger.WithFields(log.Fields{diffSource: minerDiff, "workshareDiff": workshareStratumDiff}).Debug("Sending set_difficulty")
		diffNote := map[string]interface{}{"id": nil, "method": "mining.set_difficulty", "params": []interface{}{minerDiff}}
		if guarded {
			update = diffNote
		} else if err := sess.sendJSON(diffNote); err != nil {
			s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send mining.set_difficulty (sha256/scrypt)")
			if j.issued != nil {
				sess.conn.Close()
				return err
			}
		}
	}

	// Prepend 4 zero bytes to coinb2 - miner sees this as part of coinb2, but we use it as ex2 padding
	// This allows us to send 4-byte extranonce2 to miners while the node expects 8-byte extranonce2
	coinb2WithPadding := "00000000" + j.coinb2
	params := []interface{}{j.id, j.prevHashLE, j.coinb1, coinb2WithPadding, j.merkleBranch, fmt.Sprintf("%08x", j.version), fmt.Sprintf("%08x", j.nBits), fmt.Sprintf("%08x", j.nTime), clean}

	note := map[string]interface{}{"id": nil, "method": "mining.notify", "params": params}

	dispatch := j.dispatch
	if powIDFromChain(sess.chain) == types.SHA_BCH || powIDFromChain(sess.chain) == types.Scrypt {
		// Select at actual handoff, after encoder and authority lock waits.
		// Never invoke the old dispatch guard inside the new guard.
		clean = true
		params[8] = true
		if dispatch != nil {
			dispatch = func(write func() error) error {
				return j.dispatch(func() error {
					clean = !s.canRetainSHA(sess, sess.lastSHAJob, j, diffChanged)
					params[8] = clean
					return write()
				})
			}
		}
	}
	var notification interface{} = note
	if guarded {
		notification = guardedMiningNotification{update: update, job: note}
	}
	err = s.notifyWithTiming(sess, notification, dispatch, j.id, j.pending, &j.notified, started, j.timing)
	if err != nil {
		if !errors.Is(err, errMiningNotifyNotDispatched) {
			s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Error("failed to send mining.notify (sha256/scrypt)")
			sess.conn.Close()
		}
		return err
	}
	if guarded && diffChanged {
		sess.mu.Lock()
		sess.prevSentDifficulty = sess.lastSentDifficulty
		sess.lastSentDifficulty = minerDiff
		sess.mu.Unlock()
	}

	if powIDFromChain(sess.chain) == types.SHA_BCH || powIDFromChain(sess.chain) == types.Scrypt {
		sess.lastSHAJob = j
	}
	fields := log.Fields{"jobID": j.id, "session": sess.id, "chain": sess.chain,
		"parent": j.pending.ParentHash(common.ZONE_CTX).Hex(), "seal": j.pending.SealHash().Hex(),
		"clean": clean, "notify_completed_at": time.Now().UTC().Format(time.RFC3339Nano),
		"prepare_notify_ms": float64(time.Since(started)) / float64(time.Millisecond),
		"pending_snapshot":  j.pendingSnapshot.JSON(),
	}
	if j.issued != nil {
		addIssuedNotificationObservation(fields, j.pending, j.issued)
	}
	s.logger.WithFields(fields).Info("mining notification sent")
	sess.mu.Lock()
	sess.dashboardAwaitingNotify = false
	sess.lastJobSent = time.Now()
	sess.mu.Unlock()
	return nil
}

// addIssuedNotificationObservation reports the immutable issued inputs; none
// of these log fields are subsequently used to authorize a share.
func addIssuedNotificationObservation(fields log.Fields, work *types.WorkObject, issued *issuedShare) {
	fields["payout"] = issued.payout.Hex()
	fields["issued_difficulty"] = issued.difficulty
	if aux := work.AuxPow(); aux != nil {
		signed := aux.ConvertToTemplate().SignatureTime()
		fields["signed_time"] = signed
		fields["signed_template_age_ms"] = float64(time.Since(time.Unix(int64(signed), 0))) / float64(time.Millisecond)
	}
}

// sendKawpowJob creates and sends a kawpow-specific job to the miner.
// Kawpow stratum notify format: [job_id, header_hash, seed_hash, target, clean, height, bits]
func (s *Server) sendKawpowJob(sess *session, clean bool) error {
	started := time.Now()
	address := common.HexToAddress(sess.user, s.backend.NodeLocation())
	pending, dispatch, submit, submitAttributed, timing, err := s.pendingForTimedSubmission(types.Kawpow, address, []byte(s.config.PoolTag), sess.lock)
	if err != nil || pending == nil || pending.WorkObjectHeader() == nil {
		if err == nil {
			err = fmt.Errorf("no pending header for kawpow")
		}
		s.logger.WithField("error", err).Error("sendKawpowJob error")
		return err
	}
	if !pending.WorkObjectHeader().PrimaryCoinbase().Equal(address) {
		return fmt.Errorf("mining payout mismatch")
	}

	// Get block height from Ravencoin header for epoch calculation
	// IMPORTANT: Must use the kawpow height from the AuxPow header, NOT the Quai block height!
	// ComputePowLight uses ravencoinHeader.Height() to calculate the epoch and DAG,
	// so the stratum must use the same value for VerifyKawpowShare to produce matching results.
	auxPow := pending.WorkObjectHeader().AuxPow()
	if auxPow == nil || auxPow.Header() == nil {
		return fmt.Errorf("no AuxPow header for kawpow")
	}
	height := uint64(auxPow.Header().Height())

	// Calculate epoch and seed hash from height
	epoch := calculateEpoch(height)
	seedHash := calculateSeedHash(epoch)

	// Get nBits and header hash from AuxPow header
	// For kawpow, the header hash is the double SHA256 of the Ravencoin-style header
	// (version, prevHash, merkleRoot, time, bits, height) - excludes nonce and mixhash
	auxPowHeader := pending.WorkObjectHeader().AuxPow().Header()
	if auxPowHeader == nil {
		s.logger.Error("AuxPow header is nil for kawpow job")
		return fmt.Errorf("AuxPow header is nil")
	}
	nBits := auxPowHeader.Bits()
	// SealHash() returns GetKAWPOWHeaderHash() for RavencoinBlockHeader
	// which is the double SHA256 of the 80-byte header input fields
	sealHash := auxPowHeader.SealHash().Reverse()
	headerHash := hex.EncodeToString(sealHash[:])

	// Lock once for all session field access
	sess.mu.Lock()

	// Get kawpow difficulty and convert to target
	// Priority: 1) miner-specified d=X, 2) vardiff (capped at workshare), 3) workshare difficulty
	var targetHex string
	var usedDiff float64
	var diffSource string

	// Calculate workshare difficulty in stratum units for capping vardiff
	// CalculateKawpowShareDiff returns raw difficulty (expected hashes), need to convert to stratum diff
	var workshareStratumDiff float64
	if pending.WorkObjectHeader().KawpowDifficulty() != nil {
		kawpowShareDiffRaw := core.CalculateKawpowShareDiff(pending.WorkObjectHeader())
		// Convert to stratum difficulty: stratumDiff = KawpowDiff1 / (2^256 / rawDiff)
		workShareTarget := new(big.Int).Div(common.Big2e256, kawpowShareDiffRaw)
		if workShareTarget.Sign() > 0 {
			workshareStratumDiff, _ = new(big.Float).Quo(
				new(big.Float).SetInt(KawpowDiff1),
				new(big.Float).SetInt(workShareTarget),
			).Float64()
		}
	}

	if sess.minerDifficulty != nil && *sess.minerDifficulty > 0 {
		usedDiff = *sess.minerDifficulty
		diffSource = "miner-specified"
	} else if sess.varDiffEnabled {
		usedDiff = sess.varDiff
		// Cap vardiff at workshare difficulty - no point making miners work harder than network requires
		if workshareStratumDiff > 0 && usedDiff > workshareStratumDiff {
			usedDiff = workshareStratumDiff
		}
		diffSource = "vardiff"
	}

	if usedDiff > 0 {
		// target = KawpowDiff1 / difficulty
		minerDiffBig := new(big.Float).SetFloat64(usedDiff)
		diff1Float := new(big.Float).SetInt(KawpowDiff1)
		targetFloat := new(big.Float).Quo(diff1Float, minerDiffBig)
		targetInt, _ := targetFloat.Int(nil)
		// Convert to 32-byte hex string, zero-padded
		targetBytes := targetInt.Bytes()
		result := make([]byte, 32)
		copy(result[32-len(targetBytes):], targetBytes)
		targetHex = hex.EncodeToString(result)
		// Store difficulty for stats tracking
		sess.difficulty = usedDiff
	} else if pending.WorkObjectHeader().KawpowDifficulty() != nil {
		kawpowDiff := core.CalculateKawpowShareDiff(pending.WorkObjectHeader())
		targetHex = common.GetTargetInHex(kawpowDiff)
		diffSource = "workshare"
		// Calculate stratum difficulty for stats tracking
		// Same formula as in submitKawpowShare: stratumDiff = KawpowDiff1 / (2^256 / kawpowDiff)
		// Which simplifies to: stratumDiff = KawpowDiff1 * kawpowDiff / 2^256
		workShareTarget := new(big.Int).Div(common.Big2e256, kawpowDiff)
		if workShareTarget.Sign() > 0 {
			sess.difficulty, _ = new(big.Float).Quo(
				new(big.Float).SetInt(KawpowDiff1),
				new(big.Float).SetInt(workShareTarget),
			).Float64()
		}
	} else {
		// Fallback to max target
		targetHex = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
		diffSource = "fallback"
		s.logger.Warn("No kawpow difficulty available, using max target")
	}

	// Create kawpow job and assign ID
	sess.jobSeq++
	jobID := fmt.Sprintf("%x%04x", uint64(time.Now().UnixNano()), sess.jobSeq&0xffff)

	// Compute body cache key (excludes coinbase, so all miners share one body entry)
	woHeaderCopy := types.CopyWorkObjectHeader(pending.WorkObjectHeader())
	woHeaderCopy.SetAuxPow(nil) // Exclude AuxPow for body cache key
	woHeaderCopy.SetPrimaryCoinbase(common.Address{})
	bodyCacheKey := woHeaderCopy.SealHash()

	// Cache the full body if not already cached (many miners will share this entry)
	if _, exists := s.pendingBodies.Peek(bodyCacheKey); !exists {
		s.pendingBodies.Add(bodyCacheKey, types.CopyWorkObject(pending))
	}

	kawJob := &kawpowJob{
		timing:           s.jobTiming(timing),
		timingSession:    sess.id,
		dispatch:         dispatch,
		localGuard:       s.localShareGuard(pending),
		issued:           s.issuedShareForWork(pending),
		submit:           submit,
		submitAttributed: submitAttributed,
		id:               jobID,
		headerHash:       headerHash,
		seedHash:         seedHash,
		target:           targetHex,
		height:           height,
		bits:             nBits,
		// Only copy header, not body - body is retrieved from pendingBodies cache at submission time
		pending:      types.NewWorkObject(types.CopyWorkObjectHeader(pending.WorkObjectHeader()), nil, nil),
		bodyCacheKey: bodyCacheKey,
	}
	if kawJob.issued != nil {
		kawJob.issued.difficulty = sess.difficulty
		kawJob.issued.worker = sess.user + "." + sess.workerName
		kawJob.issued.target, _ = new(big.Int).SetString(targetHex, 16)
	}
	sess.kawJob = kawJob
	sess.kawJobs.Add(jobID, kawJob)

	// Check if target changed since last send
	targetChanged := sess.lastSentTarget != targetHex
	guarded := kawJob.issued != nil && dispatch != nil
	if targetChanged && !guarded {
		sess.lastSentTarget = targetHex
	}

	sess.mu.Unlock()
	// Also add to global cache (backup for reconnecting miners)
	s.globalKawJobs.Add(jobID, kawJob)

	// Log job info
	s.logger.WithFields(log.Fields{"jobID": jobID, "height": height, "epoch": epoch, "diffSource": diffSource}).Info("notify kawpow job")

	// Only send set_target if the target actually changed
	var update interface{}
	if targetChanged {
		s.logger.WithFields(log.Fields{"target": targetHex}).Debug("Sending set_target")
		targetNote := map[string]interface{}{"id": nil, "method": "mining.set_target", "params": []interface{}{targetHex}}
		if guarded {
			update = targetNote
		} else if err := sess.sendJSON(targetNote); err != nil {
			s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send mining.set_target (kawpow)")
			if kawJob.issued != nil {
				sess.conn.Close()
				return err
			}
		}
	}

	// Kawpow mining.notify format: [job_id, header_hash, seed_hash, target, clean, height, bits]
	// Note: height is sent as integer (not hex), bits as hex string
	params := []interface{}{
		jobID,
		headerHash,
		seedHash,
		targetHex,
		clean,  // clean_jobs - true when new block, false for same-block updates
		height, // Block height as integer (miner uses .asInt64())
		fmt.Sprintf("%08x", nBits),
	}

	note := map[string]interface{}{"id": nil, "method": "mining.notify", "params": params}
	var notification interface{} = note
	if guarded {
		notification = guardedMiningNotification{update: update, job: note}
	}
	err = s.notifyWithTiming(sess, notification, dispatch, jobID, pending, &kawJob.notified, started, kawJob.timing)
	if err != nil {
		if !errors.Is(err, errMiningNotifyNotDispatched) {
			s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Error("failed to send mining.notify (kawpow)")
			sess.conn.Close()
		}
		return err
	}
	if guarded && targetChanged {
		sess.mu.Lock()
		sess.lastSentTarget = targetHex
		sess.mu.Unlock()
	}

	fields := log.Fields{"jobID": jobID, "session": sess.id, "chain": sess.chain,
		"parent": pending.ParentHash(common.ZONE_CTX).Hex(), "seal": pending.SealHash().Hex(),
		"clean": clean, "notify_completed_at": time.Now().UTC().Format(time.RFC3339Nano),
		"prepare_notify_ms": float64(time.Since(started)) / float64(time.Millisecond),
		"pending_snapshot":  miningmetrics.Capture(pending).JSON(),
	}
	if kawJob.issued != nil {
		addIssuedNotificationObservation(fields, pending, kawJob.issued)
	}
	s.logger.WithFields(fields).Info("mining notification sent")
	sess.mu.Lock()
	sess.dashboardAwaitingNotify = false
	sess.lastJobSent = time.Now()
	sess.mu.Unlock()
	return nil
}

func (s *Server) makeJob(sess *session) (*job, error) {
	powID := powIDFromChain(sess.chain)
	address := common.HexToAddress(sess.user, s.backend.NodeLocation())
	pending, dispatch, submit, submitAttributed, timing, continuation, err := s.pendingForSHAJob(types.PowID(powID), address, []byte(s.config.PoolTag), sess.lock)

	if err != nil || pending == nil || pending.WorkObjectHeader() == nil || pending.WorkObjectHeader().AuxPow() == nil {
		if err == nil {
			err = fmt.Errorf("no pending header")
		}
		s.logger.WithField("error", err).Error("makeJob error")
		return nil, err
	}
	if !pending.WorkObjectHeader().PrimaryCoinbase().Equal(address) {
		return nil, fmt.Errorf("mining payout mismatch")
	}

	aux := pending.WorkObjectHeader().AuxPow()

	// Keep the existing SHA workshare difficulty - don't override with BCH difficulty
	// The workshare system uses its own difficulty separate from the BCH block difficulty
	if pending.WorkObjectHeader().ShaDiffAndCount() != nil {
		currentDiff := pending.WorkObjectHeader().ShaDiffAndCount().Difficulty()
		s.logger.WithField("ShaDiff", currentDiff.String()).Debug("Using existing workshare ShaDiff")
	}

	// Also log existing Scrypt workshare difficulty if present
	if pending.WorkObjectHeader().ScryptDiffAndCount() != nil {
		currentDiff := pending.WorkObjectHeader().ScryptDiffAndCount().Difficulty()
		s.logger.WithField("ScryptDiff", currentDiff.String()).Debug("Using existing workshare ScryptDiff")
	}

	// Merkle branch
	mb := make([]string, len(aux.MerkleBranch()))
	for i, h := range aux.MerkleBranch() {
		mb[i] = hex.EncodeToString(h)
	}
	// header fields
	version := aux.Header().Version()
	prev := aux.Header().PrevBlock()
	nBits := aux.Header().Bits()
	nTime := aux.Header().Timestamp()

	coinb1, coinb2, err := types.ExtractCoinb1AndCoinb2FromAuxPowTx(aux.Transaction())
	if err != nil {
		return nil, err
	}

	// Send fully reversed and word-swapped prevhash to miner (to match validation)
	// prevReversed := fullReverse(prev[:])
	var prevLE [32]byte
	copy(prevLE[:], prev[:])
	prevLESwapped := swapWords32x32(prevLE)

	// Compute body cache key (excludes coinbase, so all miners share one body entry)
	woHeaderCopy := types.CopyWorkObjectHeader(pending.WorkObjectHeader())
	woHeaderCopy.SetAuxPow(nil) // Exclude AuxPow for body cache key
	woHeaderCopy.SetPrimaryCoinbase(common.Address{})
	bodyCacheKey := woHeaderCopy.SealHash()

	// Cache the full body if not already cached (many miners will share this entry)
	if _, exists := s.pendingBodies.Peek(bodyCacheKey); !exists {
		s.pendingBodies.Add(bodyCacheKey, types.CopyWorkObject(pending))
	}

	return &job{
		continuation:     continuation,
		timing:           s.jobTiming(timing),
		timingSession:    sess.id,
		pendingSnapshot:  miningmetrics.Capture(pending),
		dispatch:         dispatch,
		localGuard:       s.localShareGuard(pending),
		issued:           s.issuedShareForWork(pending),
		submit:           submit,
		submitAttributed: submitAttributed,
		id:               "", // assigned in sendJobAndNotify
		version:          uint32(version),
		prevHashLE:       hex.EncodeToString(prevLESwapped[:]),
		nBits:            nBits,
		nTime:            nTime,
		merkleBranch:     mb,
		coinb1:           hex.EncodeToString(coinb1),
		coinb2:           hex.EncodeToString(coinb2),
		// Only copy header, not body - body is retrieved from pendingBodies cache at submission time
		pending:      types.NewWorkObject(types.CopyWorkObjectHeader(pending.WorkObjectHeader()), nil, nil),
		bodyCacheKey: bodyCacheKey,
	}, nil
}

// newJobID returns a globally unique job ID string (4 bytes / 8 hex chars)
func (s *Server) newJobID() string {
	// Use global atomic counter to ensure unique IDs across all sessions
	// This prevents issues where a miner reconnects and submits a share
	// for a job ID from the previous connection
	seq := s.globalJobSeq.Add(1)
	return fmt.Sprintf("%08x", seq)
}

// submitAsWorkShare validates and submits a sha256/scrypt share.
// Returns (refreshJob, error) where refreshJob indicates whether to send a new job after acceptance.
// refreshJob is false for sub-shares (met miner difficulty but not workshare difficulty).
// The job parameter is the looked-up job from the caller, avoiding TOCTOU races with sess.job.
func (s *Server) submitAsWorkShare(sess *session, curJob *job, ex2hex, ntimeHex, nonceHex, versionBits string, traces ...*shareDecision) (bool, error) {
	d := shareTrace(traces)
	if curJob == nil {
		d.fail(rejectUnknownJob)
		return false, fmt.Errorf("no current job")
	}
	guard := shareAuthority(curJob.localGuard, curJob.dispatch)
	issued := curJob.issued
	if issued != nil {
		d.stage = "initial_guard"
		if err := s.checkIssuedShare(sess, curJob.timingSession, &curJob.notified, issued, curJob.localGuard); err != nil {
			d.guardFailure(err)
			return false, fmt.Errorf("stale mining authorization: %w", err)
		}
	} else if guard != nil {
		d.stage = "initial_guard"
		if err := guard(func() error { return nil }); err != nil {
			d.guardFailure(err)
			return false, fmt.Errorf("stale mining authorization: %w", err)
		}
	}

	if guard != nil {
		d.authorization = "passed"
	}
	d.stage = "share_validation"
	powID := powIDFromChain(sess.chain)

	// Snapshot all needed session fields under one lock
	sess.mu.Lock()
	xnonce1 := sess.xnonce1
	versionRolling := sess.versionRolling
	versionMask := sess.versionMask
	minerDifficulty := sess.minerDifficulty
	varDiffEnabled := sess.varDiffEnabled
	varDiff := sess.varDiff
	prevDiff := sess.prevSentDifficulty
	sess.mu.Unlock()
	if issued != nil {
		xnonce1 = []byte(curJob.minerSettings.extranonce)
		versionRolling, versionMask = curJob.minerSettings.rolling, curJob.minerSettings.mask
	}
	if curJob.pending == nil || curJob.pending.WorkObjectHeader() == nil || curJob.pending.WorkObjectHeader().AuxPow() == nil {
		d.fail(rejectOther)
		return false, fmt.Errorf("no pending header for job")
	}
	// Global job entries can be used by another session. Keep their header
	// immutable while this submission fills in the donor proof.
	pending := types.NewWorkObject(types.CopyWorkObjectHeader(curJob.pending.WorkObjectHeader()), nil, nil)

	// Rebuild donor header for SHA chains with updated merkle root and nTime
	templateHeader := pending.AuxPow().Header()

	// Reconstruct coinbase from coinb1 + ex1 + ex2 + coinb2
	ex2, _ := hex.DecodeString(ex2hex)
	if len(ex2) != 4 {
		d.structural = "failed"
		d.fail(rejectMalformed)
		return false, fmt.Errorf("bad extranonce2 length: expected 4, got %d", len(ex2))
	}
	// Pad ex2 to 8 bytes - append 4 zero bytes (these match the padding we prepended to coinb2)
	ex2 = append(ex2, 0, 0, 0, 0)

	// Reconstruct full coinbase: coinb1 + ex1(4) + ex2(8) + coinb2
	coinb1Bytes, _ := hex.DecodeString(curJob.coinb1)
	coinb2Bytes, _ := hex.DecodeString(curJob.coinb2)

	fullCoinb := make([]byte, 0, len(coinb1Bytes)+12+len(coinb2Bytes))
	fullCoinb = append(fullCoinb, coinb1Bytes...)
	fullCoinb = append(fullCoinb, xnonce1...) // use the exact extranonce1 you sent in subscribe
	fullCoinb = append(fullCoinb, ex2...)     // miner's extranonce2
	fullCoinb = append(fullCoinb, coinb2Bytes...)

	merkleRoot := types.CalculateMerkleRoot(powID, fullCoinb, pending.AuxPow().MerkleBranch())

	ntime, err := strconv.ParseUint(ntimeHex, 16, 32)
	if err != nil {
		d.structural = "failed"
		d.fail(rejectMalformed)
		return false, fmt.Errorf("invalid ntime: %v", err)
	}

	// Parse nonce from hex string
	nonce, err := strconv.ParseUint(nonceHex, 16, 32)
	if err != nil {
		d.structural = "failed"
		d.fail(rejectMalformed)
		return false, fmt.Errorf("invalid nonce: %v", err)
	}

	// Parse version bits (if provided)
	var finalVersion uint32
	if versionRolling && versionBits != "" {
		vb, _ := strconv.ParseUint(versionBits, 16, 32)
		finalVersion = (uint32(curJob.version) & ^versionMask) | (uint32(vb) & versionMask)
	} else {
		finalVersion = uint32(curJob.version)
	}

	templateHeader = types.NewBlockHeader(
		types.PowID(powID),
		int32(finalVersion),
		templateHeader.PrevBlock(),
		merkleRoot,
		uint32(ntime),
		templateHeader.Bits(),
		uint32(nonce),
		0,
	)

	d.structural = "passed"
	hashBytes := s.proofs.VerifyAuxPoW(templateHeader).Bytes()
	d.proof = "hash_computed"
	var qualified *types.WorkObject
	var qualifiedDifficulty float64
	finalize := func(notify func(interface{}) error) (bool, error) {
		powHashBigInt := new(big.Int).SetBytes(hashBytes)

		// Get workshare target
		var workShareTarget *big.Int
		switch pending.AuxPow().PowID() {
		case types.Scrypt:
			workShareTarget = new(big.Int).Div(common.Big2e256, pending.WorkObjectHeader().ScryptDiffAndCount().Difficulty())
		default:
			workShareTarget = new(big.Int).Div(common.Big2e256, pending.WorkObjectHeader().ShaDiffAndCount().Difficulty())
		}
		if workShareTarget == nil {
			d.fail(rejectOther)
			return false, fmt.Errorf("missing workshare difficulty")
		}

		// Calculate achieved difficulty
		var achievedDiff *big.Int
		if powHashBigInt.Sign() > 0 {
			achievedDiff = new(big.Int).Div(common.Big2e256, powHashBigInt)
		}

		if pending.WorkObjectHeader().AuxPow() == nil {
			d.fail(rejectOther)
			return false, fmt.Errorf("work object missing auxpow")
		}

		pending.WorkObjectHeader().AuxPow().SetHeader(templateHeader)
		pending.WorkObjectHeader().AuxPow().SetTransaction(fullCoinb)

		// Check if share meets workshare target (hash must be <= target)
		meetsWorkshareTarget := powHashBigInt.Cmp(workShareTarget) <= 0

		// Calculate stratum difficulties for comparison
		var diff1 float64
		var workshareRawDiff *big.Int
		switch powID {
		case types.Scrypt:
			diff1 = 65536.0 // 2^16
			if pending.WorkObjectHeader().ScryptDiffAndCount() != nil {
				workshareRawDiff = pending.WorkObjectHeader().ScryptDiffAndCount().Difficulty()
			}
		default:
			diff1 = 4294967296.0 // 2^32 for SHA
			if pending.WorkObjectHeader().ShaDiffAndCount() != nil {
				workshareRawDiff = pending.WorkObjectHeader().ShaDiffAndCount().Difficulty()
			}
		}

		var workshareStratumDiff float64
		if workshareRawDiff != nil {
			workshareStratumDiff, _ = new(big.Float).Quo(
				new(big.Float).SetInt(workshareRawDiff),
				new(big.Float).SetFloat64(diff1),
			).Float64()
		}

		var achievedStratumDiff float64
		if achievedDiff != nil {
			if achievedDiff.BitLen() > 63 {
				achievedStratumDiff, _ = new(big.Float).Quo(
					new(big.Float).SetInt(achievedDiff),
					new(big.Float).SetFloat64(diff1),
				).Float64()
			} else {
				achievedStratumDiff = float64(achievedDiff.Uint64()) / diff1
			}
		}

		if issued != nil && powHashBigInt.Cmp(issued.target) > 0 {
			d.difficulty = "failed"
			d.fail(rejectDifficulty)
			return false, fmt.Errorf("retained proof does not meet its issued target")
		}

		// Count each proof once, including shares used only for liveness.
		// Note: seenShares LRU is thread-safe, no lock needed
		shareKey := hex.EncodeToString(hashBytes)
		if _, seen := sess.seenShares.Peek(shareKey); seen {
			d.fail(rejectDuplicate)
			return false, fmt.Errorf("duplicate share")
		}
		sess.seenShares.Add(shareKey, struct{}{})

		// Determine liveness target - Priority: 1) miner-specified d=X, 2) vardiff, 3) workshare only
		var livenessTarget float64
		var usingVarDiff bool
		if minerDifficulty != nil {
			livenessTarget = *minerDifficulty
		} else if varDiffEnabled {
			livenessTarget = varDiff
			usingVarDiff = true
		}

		if issued != nil {
			livenessTarget = issued.difficulty
		}
		if livenessTarget > 0 && achievedDiff != nil {
			// Check if share meets liveness difficulty (current OR previous for in-flight shares)
			meetsCurrentDiff := issued != nil || achievedStratumDiff >= livenessTarget
			meetsPrevDiff := prevDiff > 0 && achievedStratumDiff >= prevDiff
			if !meetsCurrentDiff && !meetsPrevDiff {
				s.logger.WithFields(log.Fields{
					"achievedDiff": achievedStratumDiff,
					"targetDiff":   livenessTarget,
					"prevDiff":     prevDiff,
					"vardiff":      usingVarDiff,
				}).Debug("share did not meet liveness difficulty")
				d.difficulty = "failed"
				d.fail(rejectDifficulty)
				return false, fmt.Errorf("share difficulty %.4f below target %.4f", achievedStratumDiff, livenessTarget)
			}

			d.difficulty = "passed"
			// Determine which difficulty this share actually met for proper recording
			// If share met current diff, use varDiff; if only met prevDiff, use prevDiff
			shareDiff := varDiff
			if issued != nil {
				shareDiff = issued.difficulty
			}
			if usingVarDiff && !meetsCurrentDiff {
				shareDiff = prevDiff
			}

			// Share meets liveness difficulty - update lastShareTime for liveness tracking
			// For vardiff, adjustVarDiff also updates lastShareTime internally
			// Pass shareDiff (the difficulty the share actually met) not achievedStratumDiff
			if usingVarDiff && s.adjustVarDiff(sess, workshareStratumDiff, shareDiff) {
				sess.mu.Lock()
				newDiff := sess.varDiff
				// Save previous difficulty for accepting in-flight shares
				sess.prevSentDifficulty = sess.lastSentDifficulty
				sess.lastSentDifficulty = newDiff
				sess.mu.Unlock()
				diffNote := map[string]interface{}{"id": nil, "method": "mining.set_difficulty", "params": []interface{}{newDiff}}
				if err := notify(diffNote); err != nil {
					s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send vardiff mining.set_difficulty (sha256/scrypt)")
				}
			} else if !usingVarDiff {
				// For non-vardiff sessions, update lastShareTime explicitly for liveness tracking
				sess.mu.Lock()
				sess.lastShareTime = time.Now()
				sess.mu.Unlock()
			}

			// If it doesn't meet workshare target, accept for liveness but don't submit
			if !meetsWorkshareTarget {
				s.logger.WithFields(log.Fields{
					"sid":          sess.id,
					"powID":        powID,
					"achievedDiff": achievedStratumDiff,
					"targetDiff":   livenessTarget,
					"vardiff":      usingVarDiff,
					"workerName":   sess.workerName,
				}).Debug("share accepted for liveness (below workshare difficulty)")

				// Record the share for hashrate calculation even though it won't be submitted to network
				var algoName string
				switch powID {
				case types.Scrypt:
					algoName = "scrypt"
				case types.Kawpow:
					algoName = "kawpow"
				default:
					algoName = "sha256"
				}
				// Use stratum difficulty values (already computed above) instead of raw difficulty
				// Raw difficulty can exceed float64 precision (> 2^53)
				poolDiff := float64(1)
				if sess.minerDifficulty != nil {
					poolDiff = *sess.minerDifficulty
				} else if usingVarDiff {
					poolDiff = shareDiff // Use the difficulty the share actually met
				}
				if issued != nil {
					poolDiff = issued.difficulty
				}
				sess.mu.Lock()
				sess.totalShares++
				sess.mu.Unlock()
				s.stats.ShareSubmittedWithDiff(sess.user, sess.workerName, algoName, sess.totalShares, sess.invalidShares, sess.staleShares, poolDiff, achievedStratumDiff, workshareStratumDiff, true, false)

				return false, nil // Accept share but don't submit to node
			}
		}

		s.logger.WithFields(log.Fields{"sid": sess.id, "powID": pending.AuxPow().PowID(), "achievedDiff": achievedStratumDiff, "workshareDiff": workshareStratumDiff}).Info("submitting workshare to node")

		// Get algorithm name for stats
		var algoName string
		switch pending.AuxPow().PowID() {
		case types.Scrypt:
			algoName = "scrypt"
		case types.Kawpow:
			algoName = "kawpow"
		default:
			algoName = "sha256"
		}

		// Use stratum difficulty values (already computed above) instead of raw difficulty
		// Raw difficulty can exceed float64 precision (> 2^53)

		// Use the effective pool difficulty for stats
		// Priority: minerDifficulty (if set) > varDiff (if enabled) > session difficulty
		sess.mu.Lock()
		effectiveDiff := sess.difficulty
		if sess.minerDifficulty != nil {
			effectiveDiff = *sess.minerDifficulty
		} else if varDiffEnabled {
			effectiveDiff = varDiff
		}
		sess.mu.Unlock()

		// Update lastShareTime for workshare-only mode (livenessTarget was 0)
		// In liveness mode, lastShareTime was already updated above
		if livenessTarget == 0 {
			sess.mu.Lock()
			sess.lastShareTime = time.Now()
			sess.mu.Unlock()
		}

		// The standalone publisher independently verifies the solved header.
		// Local issued credit never depends on its body cache or publication.
		if issued != nil {
			sess.mu.Lock()
			sess.totalShares++
			total, invalid, stale := sess.totalShares, sess.invalidShares, sess.staleShares
			sess.mu.Unlock()
			s.stats.ShareSubmittedWithDiff(sess.user, sess.workerName, algoName, total, invalid, stale, issued.difficulty, achievedStratumDiff, workshareStratumDiff, true, false)
			qualified = pending
			qualifiedDifficulty = achievedStratumDiff
			return true, nil
		}

		// Reconstruct full WorkObject from header + cached body
		cachedBody, ok := s.pendingBodies.Peek(curJob.bodyCacheKey)
		if !ok {
			s.logger.WithField("bodyCacheKey", curJob.bodyCacheKey.Hex()).Error("pending body not found in cache")
			d.fail(rejectOther)
			return false, fmt.Errorf("pending body not found in cache")
		}
		// Create full WorkObject: job's header (with updated AuxPow) + cached body
		fullPending := types.NewWorkObject(pending.WorkObjectHeader(), cachedBody.Body(), nil)

		if curJob.submitAttributed != nil {
			d.stage = "native_enqueue"
			d.nativeQualification = "unknown"
			d.nativeSubmission = "unknown"
			attribution := MiningAttribution{
				Worker:    sess.user + "." + sess.workerName,
				Algorithm: powIDFromChain(sess.chain),
				JobID:     curJob.id,
			}
			if err := curJob.submitAttributed(fullPending, attribution); err != nil {
				d.enqueueFailure(err)
				return false, err
			}
			sess.mu.Lock()
			sess.totalShares++
			total, invalid, stale := sess.totalShares, sess.invalidShares, sess.staleShares
			sess.mu.Unlock()
			s.stats.ShareSubmittedWithDiff(sess.user, sess.workerName, algoName, total, invalid, stale, effectiveDiff, achievedStratumDiff, workshareStratumDiff, true, false)
			s.logger.WithFields(log.Fields{"worker": attribution.Worker, "algorithm": sess.chain, "jobID": curJob.id}).Info("qualifying candidate queued locally; upstream/network acceptance UNCONFIRMED")
			return true, nil
		}

		if curJob.submit != nil {
			d.stage = "native_enqueue"
			d.nativeQualification = "unknown"
			d.nativeSubmission = "unknown"
			if err := curJob.submit(fullPending); err != nil {
				return false, err
			}
			sess.mu.Lock()
			sess.totalShares++
			total, invalid, stale := sess.totalShares, sess.invalidShares, sess.staleShares
			sess.mu.Unlock()
			s.stats.ShareSubmittedWithDiff(sess.user, sess.workerName, algoName, total, invalid, stale, effectiveDiff, achievedStratumDiff, workshareStratumDiff, true, false)
			s.logger.Info("qualifying candidate queued locally; upstream/network acceptance UNCONFIRMED")
			return true, nil
		}
		sess.mu.Lock()
		sess.totalShares++
		sess.mu.Unlock()
		s.logger.WithFields(log.Fields{"sid": sess.id, "user": sess.user, "quai height": fullPending.NumberU64(common.ZONE_CTX), "totalShares": sess.totalShares, "invalidShares": sess.invalidShares, "powID": pending.AuxPow().PowID(), "achievedDiff": achievedDiff.String(), "hashBytes": hex.EncodeToString(hashBytes), "workshareHash": fullPending.Hash().Hex()}).Info("workshare received - submitting to network")
		// Record the block discovery for pool stats
		workerKey := sess.user
		if sess.workerName != "" {
			workerKey = sess.user + "." + sess.workerName
		}
		err = s.backend.ReceiveMinedHeader(fullPending)
		if err != nil {
			return false, fmt.Errorf("failed to receive mined header: %v", err)
		}
		s.stats.BlockDiscovered(
			pending.NumberU64(common.ZONE_CTX),
			pending.Hash().Hex(),
			workerKey,
			algoName,
			achievedDiff.String(),
		)
		// Record workshare found for Prometheus metrics
		RecordWorkshareFound(algoName)
		RecordWorkerWorkshare(sess.user, sess.workerName, algoName)
		// Record the share with difficulty info for solo mining luck tracking
		s.stats.ShareSubmittedWithDiff(sess.user, sess.workerName, algoName, sess.totalShares, sess.invalidShares, sess.staleShares, effectiveDiff, achievedStratumDiff, workshareStratumDiff, true, false)
		return true, nil
	}
	var refresh bool
	d.stage = "finalize_guard"
	entered := false
	err = s.withShareAuthorization(sess, guard, func(notify func(interface{}) error) error {
		entered = true
		d.stage = "share_validation"
		if guard != nil {
			d.authorization = "passed"
		}
		var finalizeErr error
		refresh, finalizeErr = finalize(notify)
		return finalizeErr
	})
	if err != nil && !entered {
		d.guardFailure(err)
	}
	if err == nil && qualified != nil && (curJob.submit != nil || curJob.submitAttributed != nil) {
		var submitErr error
		if curJob.submitAttributed != nil {
			submitErr = curJob.submitAttributed(qualified, MiningAttribution{
				WorkerKey:  workerAccountingKey(sess.user, sess.workerName, sess.chain),
				WorkerName: sess.workerName, Worker: sess.workerName,
				Algorithm: powIDFromChain(sess.chain), JobID: curJob.id,
				ProofDifficulty: qualifiedDifficulty,
			})
		} else {
			submitErr = curJob.submit(qualified)
		}
		if submitErr != nil {
			s.logger.WithFields(log.Fields{"jobID": curJob.id, "chain": sess.chain, "error": submitErr}).Warn("credited issued workshare not queued for publication")
		}
	}
	return refresh, err
}

// submitKawpowShare handles kawpow share submissions
// Kawpow submit params: [worker, job_id, nonce, header_hash, mix_hash]
// Note: headerHashHex from miner is validated against kawJob.headerHash but the job's hash is used for computation
func (s *Server) submitKawpowShare(sess *session, kawJob *kawpowJob, nonceHex, _ /* headerHashHex */, mixHashHex string, traces ...*shareDecision) error {
	d := shareTrace(traces)
	if kawJob == nil || kawJob.pending == nil {
		d.fail(rejectUnknownJob)
		return fmt.Errorf("no kawpow job")
	}
	guard := shareAuthority(kawJob.localGuard, kawJob.dispatch)
	issued := kawJob.issued
	if issued != nil {
		d.stage = "initial_guard"
		if err := s.checkIssuedShare(sess, kawJob.timingSession, &kawJob.notified, issued, kawJob.localGuard); err != nil {
			d.guardFailure(err)
			return fmt.Errorf("stale mining authorization: %w", err)
		}
	} else if guard != nil {
		d.stage = "initial_guard"
		if err := guard(func() error { return nil }); err != nil {
			d.guardFailure(err)
			return fmt.Errorf("stale mining authorization: %w", err)
		}
	}

	if guard != nil {
		d.authorization = "passed"
	}
	d.stage = "share_validation"
	pending, err := copyKawpowJobPending(kawJob)
	if err != nil {
		return err
	}

	// Snapshot needed session fields under one lock
	sess.mu.Lock()
	minerDifficulty := sess.minerDifficulty
	varDiffEnabled := sess.varDiffEnabled
	varDiff := sess.varDiff
	prevDiff := sess.prevSentDifficulty
	sessionDifficulty := sess.difficulty
	sess.mu.Unlock()

	// Parse nonce (8 bytes for kawpow)
	nonceHex = strings.TrimPrefix(nonceHex, "0x")
	nonce, err := strconv.ParseUint(nonceHex, 16, 64)
	if err != nil {
		d.structural = "failed"
		d.fail(rejectMalformed)
		return fmt.Errorf("invalid nonce: %v", err)
	}

	// Parse mix hash (32 bytes)
	mixHashHex = strings.TrimPrefix(mixHashHex, "0x")
	mixHashBytes, err := hex.DecodeString(mixHashHex)
	if err != nil || len(mixHashBytes) != 32 {
		d.structural = "failed"
		d.fail(rejectMalformed)
		return fmt.Errorf("invalid mix hash: length=%d", len(mixHashBytes))
	}

	// Parse header hash from job (this is the seal hash used for kawpow input)
	headerHashBytes, err := hex.DecodeString(kawJob.headerHash)
	if err != nil || len(headerHashBytes) != 32 {
		d.fail(rejectOther)
		return fmt.Errorf("invalid header hash in job: %v", err)
	}
	kawpowHeaderHash := common.BytesToHash(headerHashBytes)

	// Get block height for epoch calculation
	blockNumber := kawJob.height

	// Compute Kawpow hash using the engine's VerifyKawpowShare
	d.structural = "passed"
	calculatedMixHash, powHash, err := s.proofs.VerifyKawpowShare(kawpowHeaderHash, nonce, blockNumber)
	if err != nil {
		d.proof = "unknown"
		d.fail(rejectOther)
		return fmt.Errorf("failed to compute kawpow hash: %v", err)
	}

	d.proof = "hash_computed"
	var qualified *types.WorkObject
	var qualifiedDifficulty float64
	d.stage = "finalize_guard"
	entered := false
	err = s.withShareAuthorization(sess, guard, func(notify func(interface{}) error) error {
		entered = true
		d.stage = "share_validation"
		if guard != nil {
			d.authorization = "passed"
		}
		// Miner submits mixhash in big-endian, but VerifyKawpowShare returns little-endian
		mixHashLE := make([]byte, 32)
		for i := 0; i < 32; i++ {
			mixHashLE[i] = mixHashBytes[31-i]
		}
		submittedMixHash := common.BytesToHash(mixHashLE)

		// Verify the mix hash matches
		if !bytes.Equal(calculatedMixHash.Bytes(), submittedMixHash.Bytes()) {
			s.logger.WithFields(log.Fields{
				"calculated": hex.EncodeToString(calculatedMixHash.Bytes()),
				"submitted":  hex.EncodeToString(submittedMixHash.Bytes()),
			}).Error("kawpow mixhash mismatch")
			d.proof = "failed"
			d.fail(rejectInvalidProof)
			return fmt.Errorf("mixhash mismatch: calculated %x, submitted %x",
				calculatedMixHash.Bytes(), submittedMixHash.Bytes())
		}

		d.proof = "passed"
		// Get workshare target from the pending header
		kawpowShareDiff := core.CalculateKawpowShareDiff(pending.WorkObjectHeader())
		workShareTarget := new(big.Int).Div(common.Big2e256, kawpowShareDiff)
		powHashInt := new(big.Int).SetBytes(powHash.Bytes())

		// Check if share meets workshare target (hash must be <= target)
		meetsWorkshareTarget := powHashInt.Cmp(workShareTarget) <= 0

		// Calculate stratum difficulties
		achievedStratumDiff, _ := new(big.Float).Quo(
			new(big.Float).SetInt(KawpowDiff1),
			new(big.Float).SetInt(powHashInt),
		).Float64()

		workshareStratumDiff, _ := new(big.Float).Quo(
			new(big.Float).SetInt(KawpowDiff1),
			new(big.Float).SetInt(workShareTarget),
		).Float64()

		if issued != nil && powHashInt.Cmp(issued.target) > 0 {
			d.difficulty = "failed"
			d.fail(rejectDifficulty)
			return fmt.Errorf("retained proof does not meet its issued target")
		}

		// Count each proof once, including shares used only for liveness.
		// Note: seenShares LRU is thread-safe, no lock needed
		shareKey := hex.EncodeToString(powHash.Bytes())
		if _, seen := sess.seenShares.Peek(shareKey); seen {
			d.fail(rejectDuplicate)
			return fmt.Errorf("duplicate share")
		}
		sess.seenShares.Add(shareKey, struct{}{})

		// Determine liveness target - Priority: 1) miner-specified d=X, 2) vardiff, 3) workshare only
		var livenessTarget float64
		var usingVarDiff bool
		if minerDifficulty != nil {
			livenessTarget = *minerDifficulty
		} else if varDiffEnabled {
			livenessTarget = varDiff
			usingVarDiff = true
		}

		if issued != nil {
			livenessTarget = issued.difficulty
		}
		if livenessTarget > 0 {
			// Check if share meets liveness difficulty (current OR previous for in-flight shares)
			meetsCurrentDiff := issued != nil || achievedStratumDiff >= livenessTarget
			meetsPrevDiff := prevDiff > 0 && achievedStratumDiff >= prevDiff
			if !meetsCurrentDiff && !meetsPrevDiff {
				s.logger.WithFields(log.Fields{
					"achievedDiff": achievedStratumDiff,
					"targetDiff":   livenessTarget,
					"prevDiff":     prevDiff,
					"vardiff":      usingVarDiff,
				}).Debug("share did not meet liveness difficulty")
				d.difficulty = "failed"
				d.fail(rejectDifficulty)
				return fmt.Errorf("share difficulty %.4f below target %.4f", achievedStratumDiff, livenessTarget)
			}

			d.difficulty = "passed"
			// Determine which difficulty this share actually met for proper recording
			// If share met current diff, use varDiff; if only met prevDiff, use prevDiff
			shareDiff := varDiff
			if issued != nil {
				shareDiff = issued.difficulty
			}
			if usingVarDiff && !meetsCurrentDiff {
				shareDiff = prevDiff
			}

			// Share meets liveness difficulty - update lastShareTime for liveness tracking
			// For vardiff, adjustVarDiff also updates lastShareTime internally
			// Pass shareDiff (the difficulty the share actually met) not achievedStratumDiff
			if usingVarDiff && s.adjustVarDiff(sess, workshareStratumDiff, shareDiff) {
				sess.mu.Lock()
				newDiff := sess.varDiff
				// Save previous difficulty for accepting in-flight shares
				sess.prevSentDifficulty = sess.lastSentDifficulty
				sess.lastSentDifficulty = newDiff
				// For kawpow, convert difficulty to target: target = KawpowDiff1 / difficulty
				minerDiffBig := new(big.Float).SetFloat64(newDiff)
				diff1Float := new(big.Float).SetInt(KawpowDiff1)
				targetFloat := new(big.Float).Quo(diff1Float, minerDiffBig)
				targetInt, _ := targetFloat.Int(nil)
				targetBytes := targetInt.Bytes()
				result := make([]byte, 32)
				copy(result[32-len(targetBytes):], targetBytes)
				targetHex := hex.EncodeToString(result)
				sess.lastSentTarget = targetHex // Track that we're sending this target
				sess.mu.Unlock()
				targetNote := map[string]interface{}{"id": nil, "method": "mining.set_target", "params": []interface{}{targetHex}}
				if err := notify(targetNote); err != nil {
					s.logger.WithFields(log.Fields{"error": err, "worker": sess.user + "." + sess.workerName}).Debug("failed to send vardiff mining.set_target (kawpow)")
				}
			} else if !usingVarDiff {
				// For non-vardiff sessions, update lastShareTime explicitly for liveness tracking
				sess.mu.Lock()
				sess.lastShareTime = time.Now()
				sess.mu.Unlock()
			}

			// If it doesn't meet workshare target, accept for liveness but don't submit
			if !meetsWorkshareTarget {
				s.logger.WithFields(log.Fields{
					"sid":           sess.id,
					"powID":         types.Kawpow,
					"height":        kawJob.height,
					"achievedDiff":  achievedStratumDiff,
					"targetDiff":    livenessTarget,
					"workshareDiff": kawpowShareDiff.String(),
					"vardiff":       usingVarDiff,
				}).Debug("share accepted for liveness (below workshare difficulty)")

				// Record share for hashrate calculation even though it won't be submitted
				// Use stratum difficulty values (already computed above) instead of raw difficulty
				// Raw difficulty can exceed float64 precision (> 2^53)
				poolDiff := float64(1)
				if minerDifficulty != nil {
					poolDiff = *minerDifficulty
				} else if usingVarDiff {
					poolDiff = shareDiff // Use the difficulty the share actually met
				}
				if issued != nil {
					poolDiff = issued.difficulty
				}
				sess.mu.Lock()
				sess.totalShares++
				sess.mu.Unlock()
				s.stats.ShareSubmittedWithDiff(sess.user, sess.workerName, "kawpow", sess.totalShares, sess.invalidShares, sess.staleShares, poolDiff, achievedStratumDiff, workshareStratumDiff, true, false)

				return nil
			}
		} else if !meetsWorkshareTarget {
			s.logger.WithFields(log.Fields{
				"powHash": hex.EncodeToString(powHash.Bytes()),
				"target":  workShareTarget.String(),
			}).Debug("share did not meet workshare target")
			return fmt.Errorf("share did not meet target")
		}

		// Set the nonce and mix hash on the AuxPow's Ravencoin header for submission.
		// The kawpow validation path (ComputePowLight/ComputePowHash) reads from:
		// - header.AuxPow().Header().Nonce64()
		// - header.AuxPow().Header().MixHash()
		// See consensus/kawpow/kawpow.go:549-557 and :491
		auxPowHeader := pending.WorkObjectHeader().AuxPow().Header()
		if auxPowHeader == nil {
			return fmt.Errorf("AuxPow header is nil")
		}

		// Set nonce on Ravencoin header
		auxPowHeader.SetNonce64(nonce)

		// Set mixHash on Ravencoin header
		// Miner submits mixhash in big-endian, but RavencoinBlockHeader stores it in little-endian
		// (same as what kawpowLight returns).
		// Note: mixHashLE was already computed above for verification, reuse it here
		auxPowHeader.SetMixHash(common.BytesToHash(mixHashLE))

		// Use stratum difficulty values (already computed above) instead of raw difficulty
		// Raw difficulty can exceed float64 precision (> 2^53)

		// Use the effective pool difficulty for stats
		// Priority: minerDifficulty (if set) > varDiff (if enabled) > session difficulty
		effectiveDiff := sessionDifficulty
		if minerDifficulty != nil {
			effectiveDiff = *minerDifficulty
		} else if varDiffEnabled {
			effectiveDiff = varDiff
		}

		// Update lastShareTime for workshare-only mode (livenessTarget was 0)
		// In liveness mode, lastShareTime was already updated above
		if livenessTarget == 0 {
			sess.mu.Lock()
			sess.lastShareTime = time.Now()
			sess.mu.Unlock()
		}

		s.logger.WithFields(log.Fields{
			"sid":           sess.id,
			"powID":         types.Kawpow,
			"height":        kawJob.height,
			"achievedDiff":  achievedStratumDiff,
			"workshareDiff": workshareStratumDiff,
		}).Info("submitting kawpow workshare to node")

		// The standalone publisher independently verifies the solved header.
		// Local issued credit never depends on its body cache or publication.
		if issued != nil {
			sess.mu.Lock()
			sess.totalShares++
			total, invalid, stale := sess.totalShares, sess.invalidShares, sess.staleShares
			sess.mu.Unlock()
			s.stats.ShareSubmittedWithDiff(sess.user, sess.workerName, "kawpow", total, invalid, stale, issued.difficulty, achievedStratumDiff, workshareStratumDiff, true, false)
			qualified = pending
			qualifiedDifficulty = achievedStratumDiff
			return nil
		}

		// Reconstruct full WorkObject from header + cached body
		cachedBody, ok := s.pendingBodies.Peek(kawJob.bodyCacheKey)
		if !ok {
			s.logger.WithField("bodyCacheKey", kawJob.bodyCacheKey.Hex()).Error("pending body not found in cache")
			return fmt.Errorf("pending body not found in cache")
		}
		// Create full WorkObject: job's header (with updated nonce/mixhash) + cached body
		fullPending := types.NewWorkObject(pending.WorkObjectHeader(), cachedBody.Body(), nil)

		if kawJob.submitAttributed != nil {
			d.stage = "native_enqueue"
			d.nativeQualification = "unknown"
			d.nativeSubmission = "unknown"
			attribution := MiningAttribution{
				Worker:    sess.user + "." + sess.workerName,
				Algorithm: types.Kawpow,
				JobID:     kawJob.id,
			}
			if err := kawJob.submitAttributed(fullPending, attribution); err != nil {
				d.enqueueFailure(err)
				return err
			}
			sess.mu.Lock()
			sess.totalShares++
			total, invalid, stale := sess.totalShares, sess.invalidShares, sess.staleShares
			sess.mu.Unlock()
			s.stats.ShareSubmittedWithDiff(sess.user, sess.workerName, "kawpow", total, invalid, stale, effectiveDiff, achievedStratumDiff, workshareStratumDiff, true, false)
			s.logger.WithFields(log.Fields{"worker": attribution.Worker, "algorithm": "kawpow", "jobID": kawJob.id}).Info("qualifying KawPoW candidate queued locally; upstream/network acceptance UNCONFIRMED")
			return nil
		}

		if kawJob.submit != nil {
			d.stage = "native_enqueue"
			d.nativeQualification = "unknown"
			d.nativeSubmission = "unknown"
			if err := kawJob.submit(fullPending); err != nil {
				return err
			}
			sess.mu.Lock()
			sess.totalShares++
			total, invalid, stale := sess.totalShares, sess.invalidShares, sess.staleShares
			sess.mu.Unlock()
			s.stats.ShareSubmittedWithDiff(sess.user, sess.workerName, "kawpow", total, invalid, stale, effectiveDiff, achievedStratumDiff, workshareStratumDiff, true, false)
			s.logger.Info("qualifying KawPoW candidate queued locally; upstream/network acceptance UNCONFIRMED")
			return nil
		}
		err = s.backend.ReceiveMinedHeader(fullPending)
		if err != nil {
			s.logger.WithFields(log.Fields{"sid": sess.id, "powID": types.Kawpow, "height": kawJob.height, "worker": sess.user + "." + sess.workerName, "error": err}).Error("kawpow workshare rejected by node")
		} else {
			s.logger.WithFields(log.Fields{"sid": sess.id, "powID": types.Kawpow, "height": kawJob.height, "worker": sess.user + "." + sess.workerName, "hash": fullPending.Hash().Hex()}).Info("kawpow workshare accepted by node")
			// Record the block discovery for pool stats
			workerKey := sess.user
			if sess.workerName != "" {
				workerKey = sess.user + "." + sess.workerName
			}
			s.stats.BlockDiscovered(
				pending.NumberU64(common.ZONE_CTX),
				pending.Hash().Hex(),
				workerKey,
				"kawpow",
				fmt.Sprintf("%.2f", achievedStratumDiff),
			)
			// Record workshare found for Prometheus metrics
			RecordWorkshareFound("kawpow")
			RecordWorkerWorkshare(sess.user, sess.workerName, "kawpow")
			sess.mu.Lock()
			sess.totalShares++
			sess.mu.Unlock()
			// Record the share with difficulty info
			s.stats.ShareSubmittedWithDiff(sess.user, sess.workerName, "kawpow", sess.totalShares, sess.invalidShares, sess.staleShares, effectiveDiff, achievedStratumDiff, workshareStratumDiff, true, false)
		}
		return err
	})
	if err != nil && !entered {
		d.guardFailure(err)
	}
	if err == nil && qualified != nil && (kawJob.submit != nil || kawJob.submitAttributed != nil) {
		var submitErr error
		if kawJob.submitAttributed != nil {
			submitErr = kawJob.submitAttributed(qualified, MiningAttribution{
				WorkerKey:  workerAccountingKey(sess.user, sess.workerName, sess.chain),
				WorkerName: sess.workerName, Worker: sess.workerName,
				Algorithm: powIDFromChain(sess.chain), JobID: kawJob.id,
				ProofDifficulty: qualifiedDifficulty,
			})
		} else {
			submitErr = kawJob.submit(qualified)
		}
		if submitErr != nil {
			s.logger.WithFields(log.Fields{"jobID": kawJob.id, "chain": sess.chain, "error": submitErr}).Warn("credited issued workshare not queued for publication")
		}
	}
	return err
}

// copyKawpowJobPending gives each submission its own AuxPow header. The job is
// shared by the session and global caches, so miners must not mutate it.
func copyKawpowJobPending(kawJob *kawpowJob) (*types.WorkObject, error) {
	if kawJob == nil || kawJob.pending == nil {
		return nil, fmt.Errorf("no kawpow job")
	}
	pending, ok := kawJob.pending.(*types.WorkObject)
	if !ok || pending == nil || pending.WorkObjectHeader() == nil {
		return nil, fmt.Errorf("invalid kawpow pending work")
	}
	return types.NewWorkObject(types.CopyWorkObjectHeader(pending.WorkObjectHeader()), nil, nil), nil
}

// swapWords32x32 swaps byte order within each 4-byte word of a 32-byte array.
func swapWords32x32(in [32]byte) [32]byte {
	var out [32]byte
	for off := 0; off < 32; off += 4 {
		out[off+0] = in[off+3]
		out[off+1] = in[off+2]
		out[off+2] = in[off+1]
		out[off+3] = in[off+0]
	}
	return out
}

// fullReverse reverses the entire byte slice.
func fullReverse(b []byte) []byte {
	out := make([]byte, len(b))
	for i := range b {
		out[i] = b[len(b)-1-i]
	}
	return out
}

func powIDFromChain(chain string) types.PowID {
	switch strings.ToLower(chain) {
	case "sha256":
		return types.SHA_BCH
	case "scrypt":
		return types.Scrypt
	case "kawpow":
		return types.Kawpow
	default:
		return types.SHA_BTC
	}
}

// parseUsername parses the stratum username format: address.workername
// Returns the address and worker name.
// Examples:
//   - "0x1234..." -> ("0x1234...", "default")
//   - "0x1234...rig1" -> ("0x1234...", "rig1")
func parseUsername(u string) (address string, workerName string) {
	workerName = "default"

	// Split by dots - format: address.workername
	parts := strings.Split(u, ".")

	if len(parts) == 0 {
		return u, workerName
	}

	// First part is always the address
	address = parts[0]

	// Second part (if present) is the worker name
	if len(parts) > 1 && parts[1] != "" {
		workerName = parts[1]
	}

	return address, workerName
}

// parsePassword parses the stratum password field for optional parameters.
// Supports: d=<difficulty>, frequency=<seconds> (or freq=<seconds>), skip=<true|false>, parentupdate=<true|false>
// Parts are separated by ',' character (to allow decimal values).
// Examples:
//   - "x" or "" -> nil, 0, false, false (use defaults)
//   - "d=0.1" -> difficulty=0.1, frequency=0, skip=false, parentupdate=false
//   - "frequency=2.5" or "freq=2.5" -> difficulty=nil, frequency=2.5s, skip=false, parentupdate=false
//   - "d=0.1,freq=2,skip=true" -> difficulty=0.1, frequency=2s, skip=true, parentupdate=false
//   - "d=0.1_freq=2_parentupdate=true" -> same (underscore also accepted as separator)
func parsePassword(password string) (*float64, time.Duration, bool, uint8, bool, error) {
	if password == "" || password == "x" {
		return nil, 0, false, 0, false, nil
	}

	var difficulty *float64
	var frequency time.Duration
	var skipBlocks bool
	var lock uint8
	var parentUpdate bool

	// Normalize separators: allow both ',' and '_' as parameter separators
	normalized := strings.ReplaceAll(password, "_", ",")
	parts := strings.Split(normalized, ",")
	for _, part := range parts {
		// Check for d=<difficulty> format
		if diffStr, ok := strings.CutPrefix(part, "d="); ok {
			if diff, err := strconv.ParseFloat(diffStr, 64); err == nil && diff > 0 {
				difficulty = &diff
			}
			continue
		}
		// Check for frequency=<seconds> or freq=<seconds> format
		freqStr, isFreq := strings.CutPrefix(part, "frequency=")
		if !isFreq {
			freqStr, isFreq = strings.CutPrefix(part, "freq=")
		}
		if isFreq {
			if freq, err := strconv.ParseFloat(freqStr, 64); err == nil && freq >= 1 {
				freqDuration := time.Duration(freq * float64(time.Second))
				// Clamp to bounds (minJobFrequency and maxJobFrequency)
				if freqDuration < minJobFrequency {
					freqDuration = minJobFrequency
				} else if freqDuration > maxJobFrequency {
					freqDuration = maxJobFrequency
				}
				frequency = freqDuration
			}
			continue
		}
		// Check for skip=<true|false> format
		if skipStr, ok := strings.CutPrefix(part, "skip="); ok {
			skipBlocks = skipStr == "true" || skipStr == "1"
			continue
		}
		if lockStr, ok := strings.CutPrefix(part, "lock="); ok {
			lockUint64, err := strconv.ParseUint(lockStr, 10, 64)
			if err == nil && lockUint64 <= 3 {
				lock = uint8(lockUint64)
			}
			if err != nil || lockUint64 > 3 {
				return nil, 0, false, 0, false, errors.New("invalid lock value")
			}
			continue
		}
		// Check for parentupdate=<true|false> format (for ASIC miners to receive Quai parent hash updates)
		if parentStr, ok := strings.CutPrefix(part, "parentupdate="); ok {
			parentUpdate = parentStr == "true" || parentStr == "1"
			continue
		}
	}

	return difficulty, frequency, skipBlocks, lock, parentUpdate, nil
}

// errStratumMessageTooLarge is returned when a miner sends more than
// maxStratumMessageSize bytes without completing a JSON message.
var errStratumMessageTooLarge = errors.New("stratum message too large")

// messageLimitReader limits the number of bytes that can be read between two
// calls to reset. The connection reader calls reset after each complete
// message, so one message cannot make the JSON decoder buffer without limit.
type messageLimitReader struct {
	r          io.Reader
	limit      int
	n          int
	readTiming *requestReadTiming
}

func (l *messageLimitReader) Read(p []byte) (int, error) {
	if l.n >= l.limit {
		return 0, errStratumMessageTooLarge
	}
	if len(p) > l.limit-l.n {
		p = p[:l.limit-l.n]
	}
	n, err := l.r.Read(p)
	if l.readTiming != nil && n > 0 {
		l.readTiming.add(p[:n], time.Now())
	}
	l.n += n
	return n, err
}

func (l *messageLimitReader) reset() { l.n = 0 }

func decodeStratumRequest(dec *json.Decoder, reader *messageLimitReader) (stratumReq, error) {
	var req stratumReq
	start := dec.InputOffset()
	if err := dec.Decode(&req); err != nil {
		return req, err
	}
	// The decoder may have read bytes from this message while decoding the
	// previous one. Check consumed bytes as well as bytes read from the socket.
	if dec.InputOffset()-start > maxStratumMessageSize {
		return req, errStratumMessageTooLarge
	}
	reader.reset()
	return req, nil
}
