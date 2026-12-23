// quai-public-miner uses stock Colosseum peers. Workshare publication is
// disabled unless a publication mode is explicitly enabled.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"regexp"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/internal/dashboard"
	"github.com/dominant-strategies/go-quai/internal/stockpilot"
	quailog "github.com/dominant-strategies/go-quai/log"
	"github.com/dominant-strategies/go-quai/p2p/node/pubsubManager"
	"github.com/dominant-strategies/go-quai/params"
	"github.com/dominant-strategies/go-quai/stratum"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/libp2p/go-libp2p"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
)

var (
	zone        = common.Location{0, 0}
	genesis     = common.HexToHash("0xff2b72d3bedb87748bb1b3bb810fd6ed808c82e8e09eae69d13fdc44c440c2e7")
	hashText    = regexp.MustCompile(`^0x[0-9a-fA-F]{64}$`)
	addressText = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)
)

const version = "v0.1.0-beta.5"

type miningBackend struct {
	dashboard     *atomic.Pointer[liveFrontier]
	mu            sync.RWMutex
	now           func() time.Time
	window        *core.PublicMiningWindow
	ready         bool
	timing        *frontierTiming
	frontierPhase atomic.Uint32 // Observational only.
	settlement    chan struct{} // Closed when the current local fence settles or mining stops.
	localSettled  bool          // Resolved selection installed while checkpoint persistence is pending.
	templates     map[types.PowID]*types.AuxTemplate
	prepared      *lru.Cache[common.Hash, []byte]
	pilot         *stockpilot.Pilot
}

func (*miningBackend) NodeLocation() common.Location { return zone }

// ObserveMiningTemplate supplies scheduling observations only, under the
// same frontier read fence used for job construction. No payout, seal, or
// submission authority is created.
func (b *miningBackend) ObserveMiningTemplate(pow types.PowID) (stratum.MiningTemplateObservation, bool) {
	b.lockRead()
	defer b.mu.RUnlock()
	if !b.ready {
		return stratum.MiningTemplateObservation{}, false
	}
	switch pow {
	case types.SHA_BCH, types.Scrypt, types.Kawpow:
	default:
		return stratum.MiningTemplateObservation{}, false
	}
	now := b.now()
	template := b.templates[pow]
	if !core.PublicAuxTemplateFresh(template, now) || template.PowID() != pow {
		return stratum.MiningTemplateObservation{}, false
	}
	if pow == types.Scrypt && len(template.AuxPow2()) != common.HashLength {
		return stratum.MiningTemplateObservation{}, false
	}
	history := b.window.Headers()
	if len(history) < core.PublicMiningBootstrapDepth+2 {
		return stratum.MiningTemplateObservation{}, false
	}
	head := history[len(history)-1]
	if !core.PublicMiningHeadFresh(head, now) {
		return stratum.MiningTemplateObservation{}, false
	}
	// The full job builder still checks fork/lockup, difficulty, payout,
	// proof binding and the selected ancestry before dispatch.
	revision := common.Hash(template.Hash())
	if revision == (common.Hash{}) {
		return stratum.MiningTemplateObservation{}, false
	}
	return stratum.MiningTemplateObservation{
		DonorParent: common.Hash(template.PrevHash()), DonorHeight: template.Height(),
		QuaiParent: head.Hash(), QuaiHeight: head.NumberU64(common.ZONE_CTX) + 1,
		Revision: revision, SignedTime: template.SignatureTime(),
	}, true
}

func (b *miningBackend) GetPendingHeader(pow types.PowID, payout common.Address, extra []byte, lock uint8) (*types.WorkObject, error) {
	work, _, _, err := b.GetPendingHeaderForSubmission(pow, payout, extra, lock)
	return work, err
}

func (b *miningBackend) GetPendingHeaderForSubmission(pow types.PowID, address common.Address, extra []byte, lock uint8) (*types.WorkObject, stratum.MiningDispatchFunc, func(*types.WorkObject) error, error) {
	work, guard, submit, err := b.GetPendingHeaderForAttributedSubmission(pow, address, extra, lock)
	if err != nil {
		return nil, nil, nil, err
	}
	return work, guard, func(solved *types.WorkObject) error { return submit(solved, stratum.MiningAttribution{}) }, nil
}

func (b *miningBackend) GetPendingHeaderForAttributedSubmission(pow types.PowID, payout common.Address, extra []byte, lock uint8) (*types.WorkObject, stratum.MiningDispatchFunc, func(*types.WorkObject, stratum.MiningAttribution) error, error) {
	b.lockRead()
	defer b.mu.RUnlock()
	if !b.ready {
		return nil, nil, nil, errors.New("unresolved public branch")
	}
	template := b.templates[pow]
	work, err := b.window.BuildWork(template, payout, lock, extra, b.now())
	if err != nil {
		return nil, nil, nil, err
	}
	parent, seal := work.WorkObjectHeader().ParentHash(), work.SealHash()
	signedTime := time.Unix(int64(template.SignatureTime()), 0)
	guard := b.issuedJobGuard(parent, work.NumberU64(common.ZONE_CTX)-1, signedTime, false)
	submit := func(solved *types.WorkObject, attribution stratum.MiningAttribution) error {
		if solved == nil || solved.WorkObjectHeader() == nil || !solved.PrimaryCoinbase().Equal(payout) || solved.SealHash() != seal || solved.AuxPow() == nil || solved.AuxPow().PowID() != pow ||
			solved.AuxPow().ConvertToTemplate().SignatureTime() != uint32(signedTime.Unix()) {
			return errors.New("qualified solution does not bind to the exact issued seal and donor time")
		}
		return b.receiveAttributed(solved, attribution)
	}
	return work, guard, submit, nil
}

// publicSHAContinuation retains only the identity of verified issued work.
type publicSHAContinuation struct {
	backend    *miningBackend
	parent     common.Hash
	lane       types.PowID
	signedTime time.Time
}

func (b *miningBackend) SHAContinuationForWork(work *types.WorkObject) stratum.SHAContinuation {
	if work == nil || work.WorkObjectHeader() == nil || work.AuxPow() == nil {
		return nil
	}
	aux := work.AuxPow()
	lane := aux.PowID()
	if lane != types.SHA_BCH && lane != types.Scrypt {
		return nil
	}
	return publicSHAContinuation{
		backend: b, parent: work.ParentHash(common.ZONE_CTX), lane: lane,
		signedTime: time.Unix(int64(aux.ConvertToTemplate().SignatureTime()), 0),
	}
}

// Called inside the new notification's dispatch guard. That guard already
// holds backend.mu and checks the new job's verified ancestry and freshness.
func (next publicSHAContinuation) CanRetain(previous stratum.SHAContinuation) bool {
	old, ok := previous.(publicSHAContinuation)
	if !ok || next.backend == nil || old.backend != next.backend || old.lane != next.lane || old.parent != next.parent {
		return false
	}
	head := next.backend.window.Head()
	return head != nil && head.Hash() == next.parent && issuedTemplateFresh(old.signedTime, next.backend.now())
}

func issuedTemplateFresh(signedTime, now time.Time) bool {
	return !now.Before(signedTime) && now.Sub(signedTime) <= time.Duration(params.AuxTemplateLivenessTime)*time.Second
}

// IssuedShareCheck bounds proof entry using the original template only.
// The local guard checks the independently verified retained ancestry at credit.
func (b *miningBackend) IssuedShareCheck(work *types.WorkObject) func() error {
	if work == nil || work.AuxPow() == nil {
		return nil
	}
	signedTime := time.Unix(int64(work.AuxPow().ConvertToTemplate().SignatureTime()), 0)
	return func() error {
		if !issuedTemplateFresh(signedTime, b.now()) {
			return b.guardRefusal("issued signed template is outside its freshness window", "template_freshness")
		}
		return nil
	}
}

// LocalShareGuard captures only immutable proof inputs from the issued job.
func (b *miningBackend) LocalShareGuard(work *types.WorkObject) stratum.MiningDispatchFunc {
	if work == nil || work.AuxPow() == nil {
		return func(func() error) error { return errors.New("missing issued proof inputs") }
	}
	template := work.AuxPow().ConvertToTemplate()
	return b.issuedJobGuard(work.ParentHash(common.ZONE_CTX), work.NumberU64(common.ZONE_CTX)-1, time.Unix(int64(template.SignatureTime()), 0), true)
}

func (b *miningBackend) issuedJobGuard(parent common.Hash, parentHeight uint64, signedTime time.Time, local bool) stratum.MiningDispatchFunc {
	return func(f func() error) error {
		b.lockRead()
		defer b.mu.RUnlock()
		now := b.now()
		if !b.ready && !(local && b.localSettled) {
			phase := frontierPhase(b.frontierPhase.Load())
			refusal := b.guardRefusal("selected mining frontier is fenced", phase.String())
			if local && (phase == frontierVerifying || phase == frontierInstalling) {
				refusal.settlement = b.settlement
			}
			return refusal
		}
		if !issuedTemplateFresh(signedTime, now) {
			return b.guardRefusal("issued signed template is outside its freshness window", "template_freshness")
		}
		if !b.window.MiningAncestor(parent, now) {
			return b.guardRefusal("issued parent is outside fresh verified mining ancestry", b.ancestryPredicate(parent, parentHeight, now))
		}
		return f()
	}
}

func (b *miningBackend) ReceiveMinedHeader(work *types.WorkObject) error {
	return b.receiveAttributed(work, stratum.MiningAttribution{})
}
func (b *miningBackend) receiveAttributed(work *types.WorkObject, attribution stratum.MiningAttribution) error {
	class, wire, err := b.window.WorkshareWire(work)
	if err != nil {
		return err
	}
	switch class {
	case types.Block:
		if exists, _ := b.prepared.ContainsOrAdd(work.WorkObjectHeader().PowIdentity(), nil); exists {
			return errors.New("duplicate full-block-class proof")
		}
		if b.pilot != nil {
			b.pilot.BlockClass(work.AuxPow().PowID())
		}
		log.Printf("full-block-class proof recorded locally hash=%s no block state or publication", work.Hash())
		return nil
	case types.Valid:
		key := work.WorkObjectHeader().PowIdentity()
		if exists, _ := b.prepared.ContainsOrAdd(key, nil); exists {
			return errors.New("duplicate ordinary workshare proof")
		}
		topic, _ := pubsubManager.NewTopic(genesis, zone, &types.WorkObjectShareView{})
		log.Printf("ordinary workshare qualified topic=%s hash=%s proof=%s bytes=%d",
			topic, work.Hash(), key, len(wire))
		if b.pilot != nil {
			candidate := stockpilot.Candidate{Lane: work.AuxPow().PowID(), Identity: key, Wire: wire}
			if b.dashboard != nil {
				candidate.Observer = stockpilot.Attribution{WorkerKey: attribution.WorkerKey,
					WorkerName: attribution.WorkerName, Difficulty: attribution.ProofDifficulty, Hash: work.Hash(), Payout: work.PrimaryCoinbase().Bytes20()}
			}
			if b.pilot.Enabled() {
				candidate.Work = types.NewWorkObject(types.CopyWorkObjectHeader(work.WorkObjectHeader()), nil, nil)
			}
			b.pilot.Offer(candidate)
		}
		return nil
	default:
		return errors.New("stock proof classification refused qualified work")
	}
}

func (b *miningBackend) remember(template *types.AuxTemplate) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if old := b.templates[template.PowID()]; old == nil || old.SignatureTime() < template.SignatureTime() {
		b.templates[template.PowID()] = template
		if old == nil {
			log.Printf("fresh signed template lane=%s", template.PowID())
		}
	}
}

type frontierPhase uint32

const (
	frontierInactive frontierPhase = iota
	frontierUnresolved
	frontierUnresolvedCompetition
	frontierVerifying
	frontierInstalling
	frontierPersisting
	frontierStale
	frontierStartup
	frontierFreshBootstrap
)

func (p frontierPhase) String() string {
	return [...]string{"frontier_inactive", "unresolved_observations", "unresolved_competing_observation", "frontier_verification", "frontier_installation", "checkpoint_persistence", "stale_selected_head", "startup", "fresh_bootstrap"}[p]
}

type miningGuardRefusal struct {
	message, predicate string
	fenceSeq           uint64
	fenceAge           time.Duration
	settlement         <-chan struct{}
}

func (e miningGuardRefusal) Error() string                             { return e.message }
func (e miningGuardRefusal) MiningGuardPredicate() string              { return e.predicate }
func (e miningGuardRefusal) MiningGuardFence() (uint64, time.Duration) { return e.fenceSeq, e.fenceAge }

func (e miningGuardRefusal) MiningShareSettlement() <-chan struct{} { return e.settlement }

func (b *miningBackend) guardRefusal(message, predicate string) miningGuardRefusal {
	seq, age := b.timing.localFence()
	return miningGuardRefusal{message: message, predicate: predicate, fenceSeq: seq, fenceAge: age}
}

func (b *miningBackend) ObserveMiningNotify(outcome stratum.MiningNotifyOutcome) {
	b.timing.notify(outcome)
}

func (b *miningBackend) lockRead() {
	start := b.timing.start()
	b.mu.RLock()
	b.timing.finish(timingBackendReadWait, start)
}

func (b *miningBackend) lockFrontier() {
	start := b.timing.start()
	b.mu.Lock()
	b.timing.finish(timingBackendWriteWait, start)
}

// The original ancestry predicate has already failed. Inspect the same bounded
// suffix for diagnosis under backend.mu, which fences concurrent installation.
func (b *miningBackend) ancestryPredicate(parent common.Hash, height uint64, now time.Time) string {
	history := b.window.Headers()
	if len(history) < core.PublicMiningBootstrapDepth+2 {
		return "missing_ancestry"
	}
	if !core.PublicMiningHeadFresh(history[len(history)-1], now) {
		return "stale_selected_head"
	}
	for _, h := range history {
		if h.NumberU64(common.ZONE_CTX) == height {
			if h.Hash() != parent {
				return "parent_displaced"
			}
			return "parent_outside_inclusion_depth"
		}
	}
	return "missing_ancestry"
}

func (b *miningBackend) setReady(ready bool) {
	b.setFrontierReady(ready, frontierInactive)
}

func (b *miningBackend) setFrontierReady(ready bool, phase frontierPhase) {
	b.lockFrontier()
	defer b.mu.Unlock()
	switch {
	case ready || phase == frontierStale || phase == frontierInactive:
		b.endSettlementLocked()
	case b.ready || b.localSettled:
		b.settlement = make(chan struct{})
	}
	b.ready = ready
	b.localSettled = false
	b.frontierPhase.Store(uint32(phase))
	b.timing.transition(b.ready, b.localSettled)
}

func (b *miningBackend) endSettlementLocked() {
	if b.settlement != nil {
		close(b.settlement)
		b.settlement = nil
	}
}

func main() {
	if err := awaitManagedStart(); err != nil {
		log.Fatal(err)
	}
	// The standalone miner's foreground or managed supervisor owns log retention.
	quailog.Global.SetOutput(os.Stderr)
	if handled, err := dispatchLauncher(os.Args[1:]); handled {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "help" {
		os.Args[1] = "-help"
	}
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Quai Public Miner "+version)
		fmt.Fprintln(flag.CommandLine.Output(), "Managed Linux commands: start [--foreground] [manual anchor flags], stop, status, logs [--follow], dashboard")
		fmt.Fprintln(flag.CommandLine.Output(), "Raw foreground/discovery flags:")
		flag.PrintDefaults()
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	started := time.Now()
	checkpoint := flag.String("checkpoint-dir", "", "existing private directory for bounded verified-window evidence")
	autoAnchor := flag.Bool("auto-anchor", false, "select a fresh independently verified compatible network anchor (bounded trust; no external checkpoint)")
	height := flag.Uint64("prime-knot-zone-height", 0, "Zone height of the explicitly reviewed Prime coincidence")
	hash := flag.String("prime-knot-hash", "", "exact reviewed recent Prime coincidence hash")
	address := flag.String("payout", "", "deprecated legacy Zone 0,0 payout address (optional, not used; worker usernames determine payouts)")
	sha := flag.String("sha", "", "SHA-BCH Stratum host:port")
	scrypt := flag.String("scrypt", "", "Scrypt Stratum host:port")
	kawpow := flag.String("kawpow", "", "KawPoW Stratum host:port")
	enablePublication := flag.Bool("publish-stock-workshares", false, "explicitly enable stock worksharev2 publication")
	sustained := flag.Bool("sustained-publication", false, "publish eligible workshares without pilot lane limits (requires explicit publication enablement)")
	shaBudget := flag.Int("publish-sha-budget", 0, "maximum SHA-BCH publication attempts for this process")
	scryptBudget := flag.Int("publish-scrypt-budget", 0, "maximum Scrypt publication attempts for this process")
	kawpowBudget := flag.Int("publish-kawpow-budget", 0, "maximum KawPoW publication attempts for this process")
	apiAddr := flag.String("stratum-api", "", "read-only standalone telemetry API on explicit loopback IP:port (empty disables)")
	dashboardAddr := flag.String("dashboard", "127.0.0.1:8090", "local dashboard IP:port (empty disables)")
	identityFile := flag.String("identity-file", "", "private libp2p identity file (empty uses an ephemeral identity)")
	discoveryDir := flag.String("discover-anchor", "", "propose a recent Prime coincidence in an empty private directory, then exit")
	showVersion := flag.Bool("version", false, "print the client version")
	peerFlags := registerPeerConfigFlags(flag.CommandLine)
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return nil
	}
	checkpointState := *checkpoint
	if checkpointState != "" && *discoveryDir == "" {
		owner, ownedPath, err := ownCheckpointDirectory(checkpointState)
		if err != nil {
			return err
		}
		defer owner.Close()
		checkpointState = ownedPath
	}
	peerConfig, err := peerFlags.prepare(checkpointState, *discoveryDir, *identityFile, time.Now())
	if err != nil {
		return err
	}
	if peerConfig.cacheWarning != nil {
		log.Printf("public peer cache ignored: %v", peerConfig.cacheWarning)
	}
	if peerConfig.cacheFile != "" || len(peerConfig.bootstrap) != 0 {
		log.Printf("public peer configuration validated: configured=%d retained=%d; hints confer no trust; released Colosseum seeds unchanged",
			len(peerConfig.bootstrap), len(peerConfig.retained))
	}
	if *discoveryDir != "" {
		if *autoAnchor {
			return errors.New("read-only discovery and automatic mining startup are mutually exclusive")
		}
		if *enablePublication || *sustained || *shaBudget != 0 || *scryptBudget != 0 || *kawpowBudget != 0 {
			return errors.New("anchor discovery is read-only")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return discoverAnchor(ctx, *discoveryDir, peerConfig)
	}
	pilot, err := stockpilot.New(map[types.PowID]int{
		types.SHA_BCH: *shaBudget, types.Scrypt: *scryptBudget, types.Kawpow: *kawpowBudget,
	})
	if err != nil {
		return err
	}
	if *sustained {
		if !*enablePublication || pilot.Enabled() {
			return errors.New("sustained publication requires explicit enablement and no pilot lane budgets")
		}
		pilot = stockpilot.NewSustained()
	} else if *enablePublication != pilot.Enabled() {
		return errors.New("public pilot requires explicit enablement and at least one positive lane budget")
	}
	if *autoAnchor && (*height != 0 || *hash != "") {
		return errors.New("automatic and explicit manual anchor modes are mutually exclusive")
	}
	if !*autoAnchor && (*height < 16 || *height > 1<<53 || !hashText.MatchString(*hash)) {
		return errors.New("require reviewed -prime-knot-zone-height, -prime-knot-hash")
	}
	var floor uint64
	if *autoAnchor {
		if err := checkAutomaticRecovery(checkpointState); err != nil {
			return err
		}
		floor, err = automaticFloor(checkpointState)
		if err != nil {
			return err
		}
	}
	if *address != "" {
		payout := common.HexToAddress(*address, zone)
		if _, err := payout.InternalAddress(); err != nil || payout.Equal(common.Zero) || !addressText.MatchString(*address) {
			return errors.New("invalid legacy Zone 0,0 payout")
		}
	}
	if *sha == "" && *scrypt == "" && *kawpow == "" {
		return errors.New("require at least one explicit Stratum listener")
	}
	for _, endpoint := range []string{*sha, *scrypt, *kawpow} {
		if endpoint == "" {
			continue
		}
		host, _, err := net.SplitHostPort(endpoint)
		ip := net.ParseIP(host)
		if err != nil || ip == nil || !(ip.IsLoopback() || ip.IsPrivate()) {
			return fmt.Errorf("listener %q must use an explicit loopback or private interface address", endpoint)
		}
	}
	for _, endpoint := range []string{*dashboardAddr, *apiAddr} {
		if endpoint == "" {
			continue
		}
		host, _, err := net.SplitHostPort(endpoint)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return fmt.Errorf("management listener %q must use explicit loopback IP", endpoint)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancelPublic := context.WithCancel(ctx)
	defer cancelPublic()
	window := core.NewPublicMiningWindow()
	workshares, _ := lru.New[common.Hash, []byte](16)
	backend := &miningBackend{now: time.Now, window: window, templates: make(map[types.PowID]*types.AuxTemplate), prepared: workshares, pilot: pilot, timing: &frontierTiming{}}
	var options []libp2p.Option
	if *identityFile != "" {
		key, err := loadPeerIdentity(*identityFile)
		if err != nil {
			return fmt.Errorf("load public peer identity: %w", err)
		}
		options = append(options, libp2p.Identity(key))
	}
	public, err := openPublicPeers(ctx, peerConfig, options...)
	if err != nil {
		return err
	}
	defer public.close()
	go public.readTemplates(ctx, backend)
	anchor := common.HexToHash(*hash)
	frontier := newPublicFrontier(window)
	runtime := &frontierRuntime{public: public, backend: backend, window: window, frontier: frontier,
		anchor: anchor, height: *height, floor: floor, checkpointDir: checkpointState}
	defer runtime.close()
	bootstrap, stopBootstrap := context.WithTimeout(ctx, 75*time.Second)
	var knot *types.WorkObject
	if *autoAnchor {
		knot, err = automaticKnot(bootstrap, public, window, frontier, floor)
		if err == nil {
			anchor, *height = knot.Hash(), knot.NumberU64(common.ZONE_CTX)
		}
	} else {
		knot, err = public.reviewedKnot(bootstrap, *height, anchor)
		if err == nil {
			err = frontier.bootstrap(bootstrap, knot, public.frontierFetch)
		}
	}
	stopBootstrap()
	if err != nil {
		var review *reviewedFrontierError
		if *autoAnchor && (errors.As(err, &review) || hardFrontierLimit(err) || errors.Is(err, errFrontierDepth)) {
			err = errors.Join(err, recordReviewRequired(checkpointState))
		}
		return err
	}
	if err := frontier.selectWindow(window); err != nil {
		return err
	}
	runtime.anchor, runtime.height = anchor, *height
	if *autoAnchor {
		if err := runtime.checkpoint(); err != nil {
			return fmt.Errorf("persist automatic verified startup checkpoint: %w", err)
		}
	}
	if *dashboardAddr != "" || *apiAddr != "" {
		backend.enableDashboard()
		pilot.EnableActivity()
		heads, _ := frontier.selector.Best()
		backend.observeDashboard(frontier, heads, 0)
	}
	config := stratum.StratumConfig{
		DashboardAccounting: *dashboardAddr != "" || *apiAddr != "",
		SHAAddr:             *sha, ScryptAddr: *scrypt, KawpowAddr: *kawpow,
		VarDiffEnabled: true, LogToStderr: true, JobWorkerCount: 4, MaxConnections: 16,
	}
	server := stratum.NewServerWithConfig(config, backend)
	stopPilot := func() {}
	if pilot.Enabled() {
		stopPilot, err = pilot.Start(ctx, cancelPublic, public.pubsub, genesis, zone, backend.authorizePublication)
		if err != nil {
			server.Stop()
			return err
		}
		if *sustained {
			log.Print("stock sustained publication enabled for SHA-BCH, Scrypt and KawPoW")
		} else {
			log.Printf("stock publication enabled with lifetime budgets SHA-BCH=%d Scrypt=%d KawPoW=%d", *shaBudget, *scryptBudget, *kawpowBudget)
		}
	}
	if *dashboardAddr != "" || *apiAddr != "" {
		mode := "off"
		if *sustained {
			mode = "sustained"
		} else if pilot.Enabled() {
			mode = "pilot"
		}
		addr, api, stopDashboard, err := dashboard.StartWithAPI(*dashboardAddr, *apiAddr, dashboardSampler(backend, public, server, started, mode, [3]string{*sha, *scrypt, *kawpow}))
		if err != nil {
			if *apiAddr != "" {
				server.Stop()
				stopPilot()
				return fmt.Errorf("management listener unavailable: %w", err)
			}
			log.Printf("local dashboard unavailable: %v", err)
		} else {
			defer stopDashboard()
			if addr != "" {
				log.Printf("local dashboard listening at http://%s", addr)
			}
			if api != "" {
				log.Printf("standalone Stratum telemetry API listening at http://%s/api/v1/telemetry", api)
			}
		}
	}
	stopAccounting := startAccounting(ctx, server, pilot, started, backend.timing)
	defer func() {
		stopAccounting()
		backend.setReady(false)
		server.Stop()
		stopPilot()
		logPilotAccounting(server, pilot, started, backend.timing)
	}()
	if err := recordReviewRequired(checkpointState); err != nil {
		return fmt.Errorf("record recovery boundary: %w", err)
	}
	stratumStarted := false
	startStratum := func() error {
		if stratumStarted {
			return nil
		}
		if err := server.Start(); err != nil {
			return err
		}
		stratumStarted = true
		return nil
	}
	if err = runtime.follow(ctx, *autoAnchor, startStratum, public.blocks.Next); err != nil {
		return err
	}
	phase := frontierPhase(backend.frontierPhase.Load())
	if phase == frontierUnresolved || phase == frontierUnresolvedCompetition || phase == frontierVerifying {
		return errors.New("reviewed frontier required: stopped with unresolved frontier evidence")
	}
	return clearReviewRequired(checkpointState)
}

func serveStratum(ctx context.Context, public *publicPeers, backend *miningBackend, config stratum.StratumConfig,
	checkpoint func() error, next func(context.Context) (*pubsub.Message, error)) error {
	server := stratum.NewServerWithConfig(config, backend)
	defer server.Stop()
	return public.follow(ctx, backend, checkpoint, server.Start, next)
}
