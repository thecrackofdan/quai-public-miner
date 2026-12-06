package pb

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/dominant-strategies/go-quai/common"
	"github.com/dominant-strategies/go-quai/core/types"
	"github.com/libp2p/go-libp2p/core/peer"
)

// PrimeEvidence is the complete header context and its exact stock response.
type PrimeEvidence struct {
	Header *types.WorkObject
	Wire   []byte
	Peer   peer.ID
	Source common.Location
}

// ReadPrimeEvidence first looks for a complete Prime HeaderView. If it finds
// a dominant projection with no uncles, it uses only its origination hint to
// request that same object from the originating Zone. Verify is mandatory on
// either complete view. The two lists bound reads independently.
func ReadPrimeEvidence(
	ctx context.Context, hash common.Hash, height uint64, primePeers, zonePeers []peer.ID,
	read func(context.Context, peer.ID, common.Location, common.Hash, any) (any, []byte, error),
	verify func(*types.WorkObject) error,
) (PrimeEvidence, error) {
	var last error
	identity := func(w *types.WorkObject) bool {
		return w != nil && w.WorkObjectHeader() != nil && w.Body() != nil && w.Header() != nil &&
			len(w.Location()) == common.ZONE_CTX && w.Location().Region() < common.MaxRegions &&
			w.Location().Zone() < common.MaxZones && w.Hash() == hash &&
			w.HeaderHash() == w.Header().Hash() && w.NumberU64(common.PRIME_CTX) == height
	}
	for _, id := range primePeers {
		if err := ctx.Err(); err != nil {
			return PrimeEvidence{}, err
		}
		reply, wire, err := read(ctx, id, common.Location{}, hash, &types.WorkObjectHeaderView{})
		if err != nil {
			last = err
			continue
		}
		view, ok := reply.(*types.WorkObjectHeaderView)
		if !ok || view == nil || !identity(view.WorkObject) {
			last = errors.New("Prime response failed exact object identity")
			continue
		}
		h := view.WorkObject
		if h.UncleHash() == types.CalcUncleHash(h.Uncles()) {
			if err := verify(h); err != nil {
				last = err
				continue
			}
			return PrimeEvidence{Header: h, Wire: wire, Peer: id}, nil
		}
		if len(h.Uncles()) != 0 {
			last = errors.New("Prime response had a corrupt uncle list")
			continue
		}

		origin := h.Location()
		originHeight := h.NumberU64(common.ZONE_CTX)
		candidates := append([]peer.ID{id}, zonePeers...)
		tried := make([]peer.ID, 0, len(zonePeers))
		for _, source := range candidates {
			if slices.Contains(tried, source) || len(tried) >= 8 {
				continue
			}
			if err := ctx.Err(); err != nil {
				return PrimeEvidence{}, err
			}
			tried = append(tried, source)
			reply, wire, err := read(ctx, source, origin, hash, &types.WorkObjectBlockView{})
			if err != nil {
				last = err
				continue
			}
			full, ok := reply.(*types.WorkObjectBlockView)
			if !ok || full == nil || !identity(full.WorkObject) || !full.Location().Equal(origin) ||
				full.NumberU64(common.ZONE_CTX) != originHeight {
				last = errors.New("originating Zone response failed exact object identity")
				continue
			}
			if full.UncleHash() != types.CalcUncleHash(full.Uncles()) {
				last = errors.New("originating Zone response failed uncle commitment")
				continue
			}
			header := full.ConvertToHeaderView().WorkObject
			if err := verify(header); err != nil {
				last = err
				continue
			}
			return PrimeEvidence{Header: header, Wire: wire, Peer: source, Source: origin}, nil
		}
		return PrimeEvidence{}, fmt.Errorf("projected Prime header at %d %s requires complete originating Zone %s context: %v", height, hash, origin.Name(), last)
	}
	return PrimeEvidence{}, fmt.Errorf("Prime header sources exhausted at %d %s: %v", height, hash, last)
}
