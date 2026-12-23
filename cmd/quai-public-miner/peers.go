package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"slices"
	"time"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/dominant-strategies/go-quai/p2p/node/pubsubManager"
	"github.com/dominant-strategies/go-quai/p2p/pb"
	"github.com/dominant-strategies/go-quai/p2p/protocol"
	"github.com/dominant-strategies/go-quai/params"
	"github.com/libp2p/go-libp2p"
	dht "github.com/libp2p/go-libp2p-kad-dht"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	"google.golang.org/protobuf/proto"
)

func stockRead(ctx context.Context, h host.Host, id peer.ID, loc common.Location, query, response any) (any, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	s, err := h.NewStream(ctx, id, protocol.ProtocolVersion)
	if err != nil {
		return nil, nil, fmt.Errorf("open stock stream: %w", err)
	}
	defer s.Reset()
	stopReset := context.AfterFunc(ctx, func() { _ = s.Reset() })
	defer stopReset()
	deadline, _ := ctx.Deadline()
	if err = s.SetDeadline(deadline); err != nil {
		return nil, nil, err
	}
	const requestID = uint32(1)
	frame, err := pb.EncodeQuaiRequest(requestID, loc, query, response)
	if err != nil {
		return nil, nil, err
	}
	if err = common.WriteMessageToStream(s, frame, protocol.ProtocolVersion, nil); err != nil {
		return nil, nil, fmt.Errorf("write request: %w", err)
	}
	wire, err := common.ReadMessageFromStream(s, protocol.ProtocolVersion, nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, fmt.Errorf("response wait ended (%v): %w", err, ctx.Err())
		}
		return nil, nil, fmt.Errorf("read response frame: %w", err)
	}
	m, err := pb.DecodeQuaiMessage(wire)
	if err != nil {
		return nil, nil, err
	}
	r := m.GetResponse()
	if s.Conn().RemotePeer() != id || r == nil || r.Id != requestID || r.Location == nil {
		return nil, nil, errors.New("wrong response identity")
	}
	var gotLoc common.Location
	gotLoc.ProtoDecode(r.Location)
	if !loc.Equal(gotLoc) {
		return nil, nil, errors.New("wrong response location")
	}
	_, value, err := pb.DecodeQuaiResponse(r)
	switch {
	case errors.Is(err, pb.EmptyResponse):
		return nil, nil, fmt.Errorf("peer returned an empty stock response: %w", err)
	case err != nil:
		return nil, nil, fmt.Errorf("decode stock response: %w", err)
	default:
		return value, wire, nil
	}
}

type publicPeers struct {
	cacheStop context.CancelFunc
	cacheDone chan struct{}
	repair    *peerRepair
	// The bootstrap and frontier follower own requests serially. Template
	// subscriptions do not use this request path.
	lastRequestStart        time.Time
	lastRecoverySource      [requestOther][common.ZONE_CTX + 1]peer.ID
	requestClock            func() time.Time
	requestWait             func(context.Context, time.Duration) error
	timing                  *frontierTiming
	pubsub                  *pubsub.PubSub
	host                    host.Host
	dht                     *dht.IpfsDHT
	templates, blocks       *pubsub.Subscription
	primePeers, regionPeers []peer.ID
	request                 func(context.Context, host.Host, peer.ID, common.Location, any, any) (any, []byte, error)
}

func (p *publicPeers) close() {
	if p.cacheStop != nil {
		p.cacheStop()
		<-p.cacheDone
	}
	if p.templates != nil {
		p.templates.Cancel()
	}
	if p.blocks != nil {
		p.blocks.Cancel()
	}
	_ = p.dht.Close()
	_ = p.host.Close()
}

func openPublicPeers(ctx context.Context, cfg peerStartupConfig, options ...libp2p.Option) (*publicPeers, error) {
	h, err := libp2p.New(append([]libp2p.Option{libp2p.NoListenAddrs, libp2p.UserAgent("quai-public-miner/0")}, options...)...)
	if err != nil {
		return nil, err
	}
	seeds, err := bootstrapCandidates(cfg, time.Now())
	if err != nil {
		h.Close()
		return nil, err
	}
	log.Printf("public discovery sources: released=%d configured=%d retained=%d candidates=%d", len(common.BootstrapPeers[params.ColosseumName]), len(cfg.bootstrap), len(cfg.retained), len(seeds))
	table, err := dht.New(ctx, h, dht.Mode(dht.ModeClient), dht.ProtocolPrefix("/quai"), dht.BootstrapPeers(seeds...),
		dht.AddressFilter(func(addrs []ma.Multiaddr) []ma.Multiaddr { return publicPeerAddresses(addrs, len(addrs)) }))
	if err != nil {
		h.Close()
		return nil, err
	}
	p := &publicPeers{host: h, dht: table, request: stockRead, repair: &peerRepair{seeds: seeds}}
	bootstrapCtx, stopBootstrap := context.WithTimeout(ctx, 75*time.Second)
	attempted, err := connectBootstrap(bootstrapCtx, seeds, h.ID(), h.Connect, func() int { return len(h.Network().Peers()) }, bootstrapWait)
	stopBootstrap()
	if err != nil {
		p.close()
		return nil, discoveryError(err)
	}
	p.startPeerCache(ctx, cfg)
	if err := table.Bootstrap(ctx); err != nil {
		log.Printf("public DHT bootstrap: %v", err)
	}
	ps, err := pubsub.NewGossipSub(ctx, h, pubsub.WithMaxMessageSize(params.MaxGossipsubPacketSize))
	if err != nil {
		p.close()
		return nil, err
	}
	p.pubsub = ps
	subscribe := func(data any) (*pubsub.Subscription, error) {
		topic, err := pubsubManager.NewTopic(genesis, zone, data)
		if err != nil {
			return nil, err
		}
		stream, err := ps.Join(topic.String())
		if err != nil {
			return nil, err
		}
		return stream.Subscribe(pubsub.WithBufferSize(16))
	}
	if p.templates, err = subscribe(&types.AuxTemplate{}); err == nil {
		p.blocks, err = subscribe(&types.WorkObjectBlockView{})
	}
	if err != nil {
		p.close()
		return nil, err
	}
	p.discoverPeers(ctx, attempted)
	if err := ctx.Err(); err != nil {
		p.close()
		return nil, err
	}
	log.Printf("stock public peers connected=%d Prime topic peers=%d", len(h.Network().Peers()), len(p.primePeers))
	return p, nil
}

// discoverPeers refreshes hierarchical source hints from authenticated live
// connections. DHT advertisements supply dial hints only; they never authorize
// a frontier, template, workshare, or mining job.
func (p *publicPeers) discoverPeers(ctx context.Context, attempted map[peer.ID]bool) {
	h := p.host
	connect := func(pi peer.AddrInfo, dialLimit int) {
		if attempted[pi.ID] || pi.ID == h.ID() || len(attempted) >= bootstrapDialLimit || len(attempted) >= dialLimit || ctx.Err() != nil {
			return
		}
		attempted[pi.ID] = true
		dial, cancel := context.WithTimeout(ctx, bootstrapDialTimeout)
		defer cancel()
		if err := h.Connect(dial, pi); err != nil {
			log.Printf("public dial %s: %v", pi.ID, err)
		}
	}
	p.primePeers, p.regionPeers = nil, nil
	discover := func(loc common.Location, dialLimit int) {
		for _, data := range []any{&types.WorkObjectHeaderView{}, &types.WorkObjectBlockView{}} {
			topic, _ := pubsubManager.NewTopic(genesis, loc, data)
			find, cancel := context.WithTimeout(ctx, 5*time.Second)
			for pi := range p.dht.FindProvidersAsync(find, pubsubManager.TopicToCid(topic), 4) {
				direct := publicPeerAddresses(pi.Addrs, len(pi.Addrs))
				if len(direct) > 0 {
					connect(peer.AddrInfo{ID: pi.ID, Addrs: direct}, dialLimit)
				}
				if !slices.Contains(h.Network().Peers(), pi.ID) {
					continue
				}
				var sources *[]peer.ID
				switch loc.Context() {
				case common.PRIME_CTX:
					sources = &p.primePeers
				case common.REGION_CTX:
					sources = &p.regionPeers
				}
				if sources != nil && !slices.Contains(*sources, pi.ID) && len(*sources) < 8 {
					*sources = append(*sources, pi.ID)
				}
			}
			cancel()
		}
	}
	discover(common.Location{}, len(attempted)+2)
	discover(common.Location{0}, len(attempted)+1)
	discover(zone, 8)
}

func (p *publicPeers) sources(loc common.Location) []peer.ID {
	connected := p.host.Network().Peers()
	ids := make([]peer.ID, 0, 8)
	for _, id := range p.preferredSources(loc) {
		if slices.Contains(connected, id) {
			ids = append(ids, id)
		}
	}
	for _, id := range connected {
		if len(ids) == 8 {
			break
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (p *publicPeers) preferredSources(loc common.Location) []peer.ID {
	switch loc.Context() {
	case common.PRIME_CTX:
		return p.primePeers
	case common.REGION_CTX:
		return p.regionPeers
	default:
		return nil
	}
}

// recoverySources rotates the connected snapshot before taking the bounded
// request cohort. Optional discovery and bootstrap source selection are separate.
func (p *publicPeers) recoverySources(loc common.Location, route requestRoute) []peer.ID {
	connected := p.host.Network().Peers()
	if len(connected) == 0 {
		return nil
	}
	preferred := p.preferredSources(loc)
	compare := func(a, b peer.ID) int {
		aPreferred, bPreferred := slices.Contains(preferred, a), slices.Contains(preferred, b)
		if aPreferred != bPreferred {
			if aPreferred {
				return -1
			}
			return 1
		}
		return cmp.Compare(a, b)
	}
	slices.SortFunc(connected, compare)
	cursor := p.lastRecoverySource[route][loc.Context()]
	start := 0
	if cursor != "" {
		for i, id := range connected {
			if compare(id, cursor) > 0 {
				start = i
				break
			}
		}
	}
	sources := make([]peer.ID, min(8, len(connected)))
	for i := range sources {
		sources[i] = connected[(start+i)%len(connected)]
	}
	return sources
}

const stockRequestSpacing = 150 * time.Millisecond

func waitStockRequest(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (p *publicPeers) read(ctx context.Context, id peer.ID, loc common.Location, request, kind any) (any, []byte, error) {
	now := p.requestClock
	if now == nil {
		now = time.Now
	}
	route := stockRequestRoute(request, kind)
	axis := loc.Context()
	work := recoveryFromContext(ctx)
	if err := ctx.Err(); err != nil {
		work.skippedDispatch()
		p.timing.countRequest(route, axis, pacingOutcome(err))
		return nil, nil, err
	}
	if delay := p.lastRequestStart.Add(stockRequestSpacing).Sub(now()); !p.lastRequestStart.IsZero() && delay > 0 {
		wait := p.requestWait
		if wait == nil {
			wait = waitStockRequest
		}
		pacing := p.timing.start()
		err := wait(ctx, delay)
		p.timing.finish(timingPacing, pacing)
		if err != nil {
			work.skippedDispatch()
			p.timing.countRequest(route, axis, pacingOutcome(err))
			return nil, nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		work.skippedDispatch()
		p.timing.countRequest(route, axis, pacingOutcome(err))
		return nil, nil, err
	}
	if err := work.beforeDispatch(); err != nil {
		return nil, nil, err
	}
	io := p.timing.start()
	p.lastRequestStart = now()
	if route < requestOther {
		p.lastRecoverySource[route][axis] = id
	}
	p.timing.countRequest(route, axis, requestDispatched)
	value, wire, err := p.request(ctx, p.host, id, loc, request, kind)
	if work.recovery != nil {
		if err != nil {
			work.recovery.failures++
		} else {
			work.recovery.replies++
		}
	}
	p.timing.finish(timingPeerPrime+timingOperation(axis), io)
	p.timing.countRequest(route, axis, stockReplyOutcome(err))
	return value, wire, err
}

func stockReplyOutcome(err error) requestOutcome {
	switch {
	case err == nil:
		return requestReply
	case errors.Is(err, pb.EmptyResponse):
		return requestEmpty
	case errors.Is(err, context.Canceled):
		return requestCancelled
	case errors.Is(err, context.DeadlineExceeded):
		return requestTimeout
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return requestTimeout
	}
	return requestError
}

func pacingOutcome(err error) requestOutcome {
	if errors.Is(err, context.DeadlineExceeded) {
		return requestPacingDeadline
	}
	return requestPacingCancelled
}

func stockRequestRoute(query, kind any) requestRoute {
	switch kind.(type) {
	case []*types.WorkObjectBlockView:
		return requestRange
	case *types.WorkObjectBlockView:
		switch query.(type) {
		case *big.Int:
			return requestByHeight
		case common.Hash:
			return requestExact
		}
	}
	return requestOther
}

func (p *publicPeers) ask(ctx context.Context, id peer.ID, loc common.Location, request, kind any) (any, error) {
	value, _, err := p.read(ctx, id, loc, request, kind)
	return value, err
}

func (p *publicPeers) fetchFrom(ctx context.Context, w *core.PublicMiningWindow, id peer.ID, loc common.Location, hash common.Hash, height uint64) (*types.WorkObject, error) {
	v, err := p.ask(ctx, id, loc, hash, &types.WorkObjectHeaderView{})
	if err != nil {
		return nil, err
	}
	view, ok := v.(*types.WorkObjectHeaderView)
	if !ok || view.WorkObject == nil || view.WorkObjectHeader() == nil || view.Body() == nil ||
		view.Hash() != hash || view.NumberU64(loc.Context()) != height ||
		(loc.Context() == common.ZONE_CTX && !view.Location().Equal(loc)) {
		return nil, errors.New("stock response failed exact header identity")
	}
	order, err := w.PublicHeaderSeal(view.WorkObject)
	if err != nil || (loc.Context() == common.PRIME_CTX && order != common.PRIME_CTX) {
		return nil, fmt.Errorf("stock seal/order refused: %d %v", order, err)
	}
	return view.WorkObject, nil
}

func (p *publicPeers) fetch(ctx context.Context, w *core.PublicMiningWindow, loc common.Location, hash common.Hash, height uint64) (*types.WorkObject, error) {
	if loc.Context() == common.PRIME_CTX {
		evidence, err := pb.ReadPrimeEvidence(ctx, hash, height, p.sources(loc), p.sources(zone),
			func(c context.Context, id peer.ID, loc common.Location, hash common.Hash, want any) (any, []byte, error) {
				return p.read(c, id, loc, hash, want)
			}, func(h *types.WorkObject) error {
				order, err := w.PublicHeaderSeal(h)
				if err != nil || order != common.PRIME_CTX {
					return fmt.Errorf("stock Prime seal/order refused: %d %v", order, err)
				}
				return nil
			})
		if err != nil {
			return nil, err
		}
		log.Printf("Prime evidence height=%d hash=%s source=%s context=%s", height, hash, evidence.Peer, evidence.Source.Name())
		return evidence.Header, nil
	}
	var last error
	for _, id := range p.sources(loc) {
		var header *types.WorkObject
		header, last = p.fetchFrom(ctx, w, id, loc, hash, height)
		if last == nil {
			return header, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, fmt.Errorf("bounded %s sources exhausted for %d %s: %v", loc.Name(), height, hash, last)
}

func (p *publicPeers) bootstrap(ctx context.Context, w *core.PublicMiningWindow, height uint64, hash common.Hash) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var anchor *types.WorkObject
	var replies int
	for _, id := range p.sources(zone) {
		header, err := p.fetchFrom(ctx, w, id, zone, hash, height)
		if err == nil {
			anchor = header
			log.Printf("reviewed anchor fetched height=%d hash=%s source=%s", height, hash, id)
			replies++
			if replies == 2 {
				break
			}
		}
	}
	if replies != 2 {
		return errors.New("reviewed anchor not obtained exactly from two authenticated peers")
	}
	now := time.Now()
	at := time.Unix(int64(anchor.Time()), 0)
	if at.After(now.Add(15*time.Second)) || now.Sub(at) > 5*time.Minute {
		return errors.New("reviewed anchor outside the five-minute bootstrap window")
	}
	history := make([]*types.WorkObject, core.PublicMiningBootstrapDepth+1)
	history[len(history)-1] = anchor
	for i := len(history) - 2; i >= 0; i-- {
		child := history[i+1]
		parent, err := p.fetch(ctx, w, zone, child.ParentHash(common.ZONE_CTX), child.NumberU64(common.ZONE_CTX)-1)
		if err != nil {
			return err
		}
		history[i] = parent
	}
	if err := w.Bootstrap(history, hash); err != nil {
		return err
	}
	log.Printf("reviewed anchor and %d linked Zone predecessors verified", len(history)-1)
	return nil
}

func (p *publicPeers) readTemplates(ctx context.Context, backend *miningBackend) {
	for {
		msg, err := p.templates.Next(ctx)
		if err != nil {
			return
		}
		var packet types.ProtoAuxTemplate
		var template types.AuxTemplate
		if proto.Unmarshal(msg.Data, &packet) != nil || template.ProtoDecode(&packet) != nil {
			continue
		}
		switch template.PowID() {
		case types.SHA_BCH, types.Scrypt, types.Kawpow:
			if core.PublicAuxTemplateFresh(&template, time.Now()) {
				backend.remember(&template)
			}
		}
	}
}

func (p *publicPeers) advance(ctx context.Context, w *core.PublicMiningWindow, child *types.WorkObject) error {
	parent := w.Known(child.ParentHash(common.ZONE_CTX))
	if parent == nil {
		return errors.New("branch parent outside verified window")
	}
	hash, height, err := w.PrimeContext(parent)
	if err != nil || height < 2 {
		return errors.New("missing verified Prime identity")
	}
	var prime []*types.WorkObject
	lookup := func(hash common.Hash, height uint64) (*types.WorkObject, error) {
		if h := w.Known(hash); h != nil {
			return h, nil
		}
		h, err := p.fetch(ctx, w, common.Location{}, hash, height)
		if err == nil {
			prime = append(prime, h)
		}
		return h, err
	}
	term, err := lookup(hash, height)
	if err != nil {
		return err
	}
	if _, err = lookup(term.ParentHash(common.PRIME_CTX), height-1); err != nil {
		return err
	}
	return w.Advance(child, prime)
}

// A recent observed tip may be several blocks ahead of our window. Recover
// exact parents before starting forward validation. Never adopt a gapped path.
func (p *publicPeers) catchUp(ctx context.Context, w *core.PublicMiningWindow, newest *types.WorkObject) error {
	branch := []*types.WorkObject{newest}
	for child := newest; w.Known(child.ParentHash(common.ZONE_CTX)) == nil; {
		if len(branch) >= core.PublicMiningBootstrapDepth {
			return errors.New("observed branch exceeds bounded recovery")
		}
		parent, err := p.fetch(ctx, w, zone, child.ParentHash(common.ZONE_CTX), child.NumberU64(common.ZONE_CTX)-1)
		if err != nil {
			return err
		}
		branch = append(branch, parent)
		child = parent
	}
	for i := len(branch) - 1; i >= 0; i-- {
		if err := p.advance(ctx, w, branch[i]); err != nil {
			return err
		}
	}
	return nil
}

// pollSuccessor tries alternate peers inside the existing poll budget, including
// when a peer supplies a correctly linked seal that fails full verification.
func (p *publicPeers) pollSuccessor(ctx context.Context, w *core.PublicMiningWindow, suspend func()) error {
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	tip := w.Head()
	height := tip.NumberU64(common.ZONE_CTX) + 1
	last := errors.New("no peer supplied a successor")
	for _, id := range p.sources(zone) {
		if ctx.Err() != nil {
			break
		}
		value, err := p.ask(ctx, id, zone, new(big.Int).SetUint64(height), common.Hash{})
		hash, ok := value.(common.Hash)
		if err != nil {
			last = fmt.Errorf("peer %s height lookup: %w", id, err)
			continue
		}
		if !ok || hash == (common.Hash{}) {
			continue
		}
		h, err := p.fetchFrom(ctx, w, id, zone, hash, height)
		if err != nil {
			last = fmt.Errorf("peer %s header %s: %w", id, hash, err)
			continue
		}
		if h.ParentHash(common.ZONE_CTX) != tip.Hash() {
			suspend()
			last = fmt.Errorf("peer %s header %s has a different parent", id, hash)
			continue
		}
		suspend()
		if err := p.advance(ctx, w, h); err != nil {
			last = fmt.Errorf("peer %s successor %s: %w", id, hash, err)
			continue
		}
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("successor poll at %d ended (%v): %w", height, last, ctx.Err())
	}
	return fmt.Errorf("successor poll at %d: %w", height, last)
}

// The released handler returns the starting hash and exactly nine successors.
// A shorter live suffix is served through the existing single-header path.
func (p *publicPeers) forwardBurst(ctx context.Context, w *core.PublicMiningWindow, through uint64, tryRange bool) (rangeUnavailable bool, err error) {
	tip := w.Head()
	if tryRange && through-tip.NumberU64(common.ZONE_CTX) >= protocol.C_NumPrimeBlocksToDownload-1 {
		for _, id := range p.sources(zone) {
			read, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			value, err := p.ask(read, id, zone, tip.Hash(), []*types.WorkObjectBlockView{})
			cancel()
			if err == nil {
				if batch := linkedSuccessors(tip, value); batch != nil {
					for _, h := range batch {
						if err := p.advance(ctx, w, h); err != nil {
							return true, err
						}
					}
					return false, nil
				}
			}
			rangeUnavailable = true
			// Leave the remaining burst budget to the single-header path.
			break
		}
	}
	return rangeUnavailable, p.pollSuccessor(ctx, w, func() {})
}

func linkedSuccessors(tip *types.WorkObject, value any) []*types.WorkObject {
	views, ok := value.([]*types.WorkObjectBlockView)
	if !ok || len(views) != protocol.C_NumPrimeBlocksToDownload {
		return nil
	}
	parent := tip
	headers := make([]*types.WorkObject, 0, len(views)-1)
	for i, view := range views {
		if view == nil || view.WorkObject == nil || view.WorkObjectHeader() == nil || view.Header() == nil ||
			!view.Location().Equal(zone) {
			return nil
		}
		if i == 0 {
			if view.Hash() != tip.Hash() || view.SealHash() != tip.SealHash() ||
				view.NumberU64(common.ZONE_CTX) != tip.NumberU64(common.ZONE_CTX) {
				return nil
			}
			continue
		}
		if view.ParentHash(common.ZONE_CTX) != parent.Hash() ||
			view.NumberU64(common.ZONE_CTX) != parent.NumberU64(common.ZONE_CTX)+1 {
			return nil
		}
		parent = view.ConvertToHeaderView().WorkObject
		headers = append(headers, parent)
	}
	return headers
}

func (p *publicPeers) observedHeader(w *core.PublicMiningWindow, tip *types.WorkObject, msg *pubsub.Message, now time.Time) *types.WorkObject {
	var packet types.ProtoWorkObjectBlockView
	var view types.WorkObjectBlockView
	if proto.Unmarshal(msg.Data, &packet) != nil || view.ProtoDecode(&packet, zone) != nil ||
		view.WorkObject == nil || view.WorkObjectHeader() == nil || view.Header() == nil || !view.Location().Equal(zone) {
		return nil
	}
	signed := time.Unix(int64(view.Time()), 0)
	if view.NumberU64(common.ZONE_CTX) < tip.NumberU64(common.ZONE_CTX) || view.Hash() == tip.Hash() ||
		signed.After(now.Add(15*time.Second)) || now.Sub(signed) >= 2*time.Minute {
		return nil
	}
	header := view.ConvertToHeaderView().WorkObject
	if _, err := w.PublicHeaderSeal(header); err != nil {
		return nil
	}
	return header
}

// Only exact parent links can coalesce observations. A known descendant
// cannot verify the chain by itself; it remains a fence until resolved.
func rememberObservation(pending map[common.Hash]*types.WorkObject, header *types.WorkObject) (bool, error) {
	hash := header.Hash()
	if pending[hash] != nil {
		return false, nil
	}
	height := header.NumberU64(common.ZONE_CTX)
	parent := header.ParentHash(common.ZONE_CTX)
	if h := pending[parent]; h != nil && h.NumberU64(common.ZONE_CTX)+1 == height {
		delete(pending, parent)
	}
	for _, h := range pending {
		if h.ParentHash(common.ZONE_CTX) == hash && h.NumberU64(common.ZONE_CTX) == height+1 {
			return false, nil
		}
	}
	if len(pending) >= core.PublicMiningHistory {
		return false, errors.New("too many unresolved public head observations")
	}
	pending[hash] = header
	return true, nil
}

func firstForwardObservation(observations map[common.Hash]*types.WorkObject, tip uint64) uint64 {
	var first uint64
	for _, h := range observations {
		height := h.NumberU64(common.ZONE_CTX)
		if height > tip && (first == 0 || height < first) {
			first = height
		}
	}
	return first
}

// Do not let a forward batch clear an unresolved competing observation.
// Comparisons at the boundary use the existing exact branch verifier.
func (p *publicPeers) resolveObservations(ctx context.Context, w *core.PublicMiningWindow, observations map[common.Hash]*types.WorkObject) (bool, error) {
	var resolved, historical bool
	for hash, header := range observations {
		tipHeight := w.Head().NumberU64(common.ZONE_CTX)
		switch {
		case w.Known(hash) != nil:
		case header.NumberU64(common.ZONE_CTX) > tipHeight:
			continue
		case header.NumberU64(common.ZONE_CTX) != tipHeight:
			historical = true
			continue
		default:
			if err := p.catchUp(ctx, w, header); err != nil {
				return resolved, err
			}
		}
		delete(observations, hash)
		resolved = true
	}
	if historical {
		return resolved, errors.New("unresolved competing observation below verified tip")
	}
	return resolved, nil
}

func (p *publicPeers) follow(ctx context.Context, backend *miningBackend, checkpoint, startStratum func() error,
	next func(context.Context) (*pubsub.Message, error)) error {
	nextPoll := time.Time{}
	startupDeadline := time.Now().Add(90 * time.Second)
	anchorHeight := backend.window.Head().NumberU64(common.ZONE_CTX)
	var observedHeight uint64
	var rangeUnavailable bool
	var lastDirectAttempt common.Hash
	observations := make(map[common.Hash]*types.WorkObject)
	started := false
	for ctx.Err() == nil {
		if !started && time.Now().After(startupDeadline) {
			return errors.New("bounded startup verification timed out before a verified successor")
		}
		w := backend.window
		tip := w.Head()
		height := tip.NumberU64(common.ZONE_CTX)
		if !core.PublicMiningHeadFresh(tip, backend.now()) {
			backend.setReady(false)
		}
		waitFor := 3 * time.Second
		untilPoll := nextPoll.Sub(backend.now())
		if untilPoll > 0 {
			waitFor = min(waitFor, untilPoll)
		} else if len(observations) > 0 {
			// Interleave queued gossip with each bounded forward burst.
			waitFor = 10 * time.Millisecond
		}
		wait, cancel := context.WithTimeout(ctx, waitFor)
		msg, readErr := next(wait)
		if msg == nil && !errors.Is(readErr, context.DeadlineExceeded) && ctx.Err() == nil {
			// A closed subscription can return immediately. Keep the
			// fallback cadence without spinning on that channel.
			<-wait.Done()
		}
		cancel()
		if ctx.Err() != nil {
			return nil
		}
		var announcement *types.WorkObject
		newAnnouncement := false
		if readErr == nil && msg != nil {
			announcement = p.observedHeader(w, tip, msg, backend.now())
			if announcement != nil {
				var err error
				newAnnouncement, err = rememberObservation(observations, announcement)
				if err != nil {
					return err
				}
				observedHeight = max(observedHeight, announcement.NumberU64(common.ZONE_CTX))
				backend.setReady(false)
			}
		}
		if !core.PublicMiningHeadFresh(tip, backend.now()) {
			backend.setReady(false)
		}
		target := firstForwardObservation(observations, height)
		query, cancel := context.WithTimeout(ctx, 12*time.Second)
		pause := func() { backend.setReady(false) }
		var err error
		attempted, exactAttempt := false, false
		if announcement != nil && announcement.ParentHash(common.ZONE_CTX) == tip.Hash() &&
			announcement.NumberU64(common.ZONE_CTX) == height+1 &&
			(announcement.Hash() != lastDirectAttempt || !backend.now().Before(nextPoll)) {
			// A coalesced older announcement can still supply the exact next
			// header; keep it for this verification attempt.
			attempted, exactAttempt = true, true
			lastDirectAttempt = announcement.Hash()
			exact, stop := context.WithTimeout(query, 5*time.Second)
			err = p.advance(exact, w, announcement)
			stop()
		} else if newAnnouncement && announcement.NumberU64(common.ZONE_CTX) == height {
			// Resolve a newly observed sibling at the current tip below
			// before attempting to advance past its comparison boundary.
		} else if target != 0 && target-height <= core.PublicMiningBootstrapDepth && (newAnnouncement || !backend.now().Before(nextPoll)) {
			for _, h := range observations {
				if h.NumberU64(common.ZONE_CTX) == target {
					attempted, exactAttempt = true, true
					exact, stop := context.WithTimeout(query, 5*time.Second)
					err = p.catchUp(exact, w, h)
					stop()
					break
				}
			}
		} else if newAnnouncement || !backend.now().Before(nextPoll) {
			if target != 0 {
				attempted = true
				var unavailable bool
				unavailable, err = p.forwardBurst(query, w, target, !rangeUnavailable)
				rangeUnavailable = rangeUnavailable || unavailable
			} else {
				err = p.pollSuccessor(query, w, pause)
				nextPoll = backend.now().Add(4 * time.Second)
			}
		}
		if attempted {
			if exactAttempt && err != nil && w.Head().Hash() == tip.Hash() {
				// An exact ancestry failure used at most five seconds.
				// The independent poll has the remainder of the burst.
				if pollErr := p.pollSuccessor(query, w, pause); pollErr == nil {
					err = nil
				} else {
					err = fmt.Errorf("exact recovery failed: %v; %w", err, pollErr)
				}
			}
			nextPoll = backend.now().Add(4 * time.Second)
		}
		advanced := w.Head().Hash() != tip.Hash()
		if err != nil && (attempted || advanced || !core.PublicMiningHeadFresh(tip, backend.now())) {
			log.Printf("bounded branch unresolved at height=%d observed=%d unresolved_tips=%d: %v",
				height, observedHeight, len(observations), err)
		}
		var resolved bool
		var resolveErr error
		if advanced || newAnnouncement || !backend.now().Before(nextPoll) {
			resolved, resolveErr = p.resolveObservations(query, w, observations)
		}
		cancel()
		if resolveErr != nil {
			log.Printf("bounded branch unresolved: %v", resolveErr)
		}
		if !advanced && !resolved {
			continue
		}

		if err := checkpoint(); err != nil {
			return fmt.Errorf("persist bounded verified window: %w", err)
		}
		head := w.Head()
		observedHeight = max(observedHeight, head.NumberU64(common.ZONE_CTX))
		if err == nil && resolveErr == nil && head.NumberU64(common.ZONE_CTX) < observedHeight {
			nextPoll = time.Time{}
		}
		ready := err == nil && resolveErr == nil && len(observations) == 0 && head.NumberU64(common.ZONE_CTX) >= observedHeight &&
			core.PublicMiningHeadFresh(head, backend.now())
		if ready {
			rangeUnavailable = false
		}
		backend.setReady(ready)
		log.Printf("verified bounded Zone head height=%d hash=%s observed_height=%d issuance_ready=%t publication=disabled",
			head.NumberU64(common.ZONE_CTX), head.Hash(), observedHeight, ready)
		// The durable, fully verified successor permits opening listeners.
		// A sealed announcement ahead is only a fence on job issuance.
		if !started && head.NumberU64(common.ZONE_CTX) > anchorHeight {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := startStratum(); err != nil {
				return err
			}
			started = true
		}
	}
	return nil
}
