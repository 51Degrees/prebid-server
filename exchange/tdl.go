package exchange

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/prebid/openrtb/v20/openrtb2"

	"github.com/prebid/prebid-server/v4/adapters"
	"github.com/prebid/prebid-server/v4/errortypes"
	"github.com/prebid/prebid-server/v4/firstpartydata"
	"github.com/prebid/prebid-server/v4/openrtb_ext"
	"github.com/prebid/prebid-server/v4/tdl"
	"github.com/prebid/prebid-server/v4/util/jsonutil"
)

// Option configures an exchange.
type Option func(*requestSplitter)

// WithTDLPairs sets the source of the pairs the TDL rule reads. Without it
// no bidder is a pair for any TDL, so every element labeled with a TDL is
// left out of every bidder's request. The pairs are read during auctions,
// from many goroutines at once.
func WithTDLPairs(pairs tdl.Pairs) Option {
	return func(rs *requestSplitter) {
		rs.tdlPairs = pairs
	}
}

// tdlGroup is a group of bidders that get the same version of the request
// under the TDL rule, with the request data the group's bidders are split
// from.
type tdlGroup struct {
	handOff    *tdl.HandOff
	bidderInfo map[string]string
	req        *openrtb_ext.RequestWrapper
	requestExt *openrtb_ext.ExtRequest
	fpd        map[openrtb_ext.BidderName]*firstpartydata.ResolvedFirstPartyData
	// bidders names the bidders in the group, nil meaning every bidder.
	bidders   map[string]struct{}
	receivers map[string]*tdl.Receiver
}

// receiver returns the bidder as a receiver of the hand-off, named by the
// domain in its bidder information. A bidder that a request defines as an
// alias has no bidder information of its own, and doesn't take its parent's
// domain, so it is never a pair for any TDL.
func (g *tdlGroup) receiver(bidder string, requestAliases map[string]string) *tdl.Receiver {
	if r, ok := g.receivers[bidder]; ok {
		return r
	}
	domain := ""
	if coreBidder, isRequestAlias := resolveBidder(bidder, requestAliases); !isRequestAlias {
		domain = g.bidderInfo[string(coreBidder)]
	}
	r := g.handOff.Receiver(domain)
	if g.receivers == nil {
		g.receivers = make(map[string]*tdl.Receiver)
	}
	g.receivers[bidder] = r
	return r
}

// groupByTDL applies the TDL rule to the request before it is split for
// bidders. It makes one pass over the request and over the bidders' first
// party data. Where nothing carries a label there is one group of every
// bidder with the request itself, and nothing is copied. Otherwise bidders
// are grouped by the version of the request they may get, each version is
// built once, and each bidder's first party data gets its own version.
func (rs *requestSplitter) groupByTDL(auctionReq AuctionRequest, requestExt *openrtb_ext.ExtRequest, requestAliases map[string]string) ([]*tdlGroup, []error, error) {
	req := auctionReq.BidRequestWrapper
	domains := make(map[string]string, len(rs.bidderInfo))
	for name, info := range rs.bidderInfo {
		if info.Domain != "" {
			domains[name] = info.Domain
		}
	}
	handOff := tdl.NewHandOff(rs.tdlPairs, tdl.PublisherDomain(req.BidRequest))
	auctionReq.Account.Privacy.TDL.Withhold(handOff.Withhold)
	all := &tdlGroup{
		handOff:    handOff,
		bidderInfo: domains,
		req:        req,
		requestExt: requestExt,
		fpd:        auctionReq.FirstPartyData,
	}

	labeled, err := handOff.Scan(req.BidRequest)
	if err != nil {
		return nil, nil, err
	}
	for _, fpd := range auctionReq.FirstPartyData {
		if fpd == nil {
			continue
		}
		for _, part := range []any{fpd.Site, fpd.App, fpd.Device, fpd.User} {
			if isNilPointer(part) {
				continue
			}
			found, err := handOff.Scan(part)
			if err != nil {
				return nil, nil, err
			}
			labeled = labeled || found
		}
	}
	if !labeled {
		return []*tdlGroup{all}, nil, nil
	}

	bidders, err := biddersInImps(req.BidRequest.Imp)
	if err != nil {
		return nil, nil, err
	}

	var groups []*tdlGroup
	var warnings []error
	byVersion := make(map[*openrtb2.BidRequest]*tdlGroup)
	for _, bidder := range bidders {
		receiver := all.receiver(bidder, requestAliases)
		version, err := tdl.Version(receiver, req.BidRequest)
		if errors.Is(err, tdl.ErrWithheld) {
			warnings = append(warnings, &errortypes.Warning{
				Message:     fmt.Sprintf("bidder %q gets no request because the request carries a TDL the bidder is not paired for", bidder),
				WarningCode: errortypes.UnknownWarningCode,
			})
			continue
		}
		if err != nil {
			return nil, nil, err
		}

		group, ok := byVersion[version]
		if !ok {
			group = &tdlGroup{
				handOff:    handOff,
				bidderInfo: domains,
				req:        req,
				requestExt: requestExt,
				fpd:        make(map[openrtb_ext.BidderName]*firstpartydata.ResolvedFirstPartyData),
				bidders:    make(map[string]struct{}),
				receivers:  all.receivers,
			}
			if version != req.BidRequest {
				group.req = &openrtb_ext.RequestWrapper{BidRequest: version}
				if err := PreloadExts(group.req); err != nil {
					return nil, nil, err
				}
				if group.requestExt, err = legacyRequestExt(group.req); err != nil {
					return nil, nil, err
				}
			}
			byVersion[version] = group
			groups = append(groups, group)
		}
		group.bidders[bidder] = struct{}{}

		fpdBidder, isRequestAlias := resolveBidder(bidder, requestAliases)
		if isRequestAlias {
			fpdBidder = openrtb_ext.BidderName(bidder)
		}
		if fpd, ok := auctionReq.FirstPartyData[fpdBidder]; ok {
			version, err := fpdVersion(receiver, fpd)
			if err != nil {
				return nil, nil, err
			}
			group.fpd[fpdBidder] = version
		}
	}
	return groups, warnings, nil
}

// fpdVersion is the receiver's version of its first party data. A part
// that is itself an element the receiver may not get is left out, so the
// receiver gets the request's own part, which the rule has applied to.
func fpdVersion(r *tdl.Receiver, fpd *firstpartydata.ResolvedFirstPartyData) (*firstpartydata.ResolvedFirstPartyData, error) {
	if fpd == nil {
		return nil, nil
	}
	var out firstpartydata.ResolvedFirstPartyData
	var err error
	if out.Site, err = partVersion(r, fpd.Site); err != nil {
		return nil, err
	}
	if out.App, err = partVersion(r, fpd.App); err != nil {
		return nil, err
	}
	if out.Device, err = partVersion(r, fpd.Device); err != nil {
		return nil, err
	}
	if out.User, err = partVersion(r, fpd.User); err != nil {
		return nil, err
	}
	if out == *fpd {
		return fpd, nil
	}
	return &out, nil
}

func partVersion[T any](r *tdl.Receiver, part *T) (*T, error) {
	if part == nil {
		return nil, nil
	}
	version, err := tdl.Version(r, part)
	if errors.Is(err, tdl.ErrWithheld) {
		return nil, nil
	}
	return version, err
}

func isNilPointer(part any) bool {
	switch p := part.(type) {
	case *openrtb2.Site:
		return p == nil
	case *openrtb2.App:
		return p == nil
	case *openrtb2.Device:
		return p == nil
	case *openrtb2.User:
		return p == nil
	}
	return part == nil
}

// biddersInImps names, in a stable order, the bidders the imps of a
// request are for, read from imp.ext.prebid.bidder as splitImps reads them.
func biddersInImps(imps []openrtb2.Imp) ([]string, error) {
	seen := make(map[string]struct{})
	for i, imp := range imps {
		var impExt struct {
			Prebid struct {
				Bidder map[string]json.RawMessage `json:"bidder"`
			} `json:"prebid"`
		}
		if err := jsonutil.Unmarshal(imp.Ext, &impExt); err != nil {
			return nil, fmt.Errorf("invalid json for imp[%d]: %v", i, err)
		}
		for bidder := range impExt.Prebid.Bidder {
			seen[bidder] = struct{}{}
		}
	}
	bidders := make([]string, 0, len(seen))
	for bidder := range seen {
		bidders = append(bidders, bidder)
	}
	sort.Strings(bidders)
	return bidders, nil
}

// legacyRequestExt reads the request ext of a group's version of the
// request in the form the supply chain writer takes.
func legacyRequestExt(req *openrtb_ext.RequestWrapper) (*openrtb_ext.ExtRequest, error) {
	reqExt, err := req.GetRequestExt()
	if err != nil {
		return nil, err
	}
	legacy := &openrtb_ext.ExtRequest{SChain: reqExt.GetSChain()}
	if prebid := reqExt.GetPrebid(); prebid != nil {
		legacy.Prebid = *prebid
	}
	return legacy, nil
}

// applyTDLToRequestData applies the TDL rule to each body the adapter built,
// as the last check before it is sent. It catches an element the bidder may
// not get that reached the bidder's request after the request was built, for
// example one that other code added to data shared with other requests. A
// body that is itself such an element, or that may hold a label and can't be
// read as JSON, is not sent.
func applyTDLToRequestData(r *tdl.Receiver, reqData []*adapters.RequestData, errs []error) ([]*adapters.RequestData, []error) {
	if r == nil {
		return reqData, errs
	}
	kept := reqData[:0]
	for _, data := range reqData {
		body, err := r.Body(data.Body)
		if err != nil {
			errs = append(errs, &errortypes.Warning{
				Message:     fmt.Sprintf("request to %s not sent by the TDL rule: %v", data.Uri, err),
				WarningCode: errortypes.UnknownWarningCode,
			})
			continue
		}
		data.Body = body
		kept = append(kept, data)
	}
	return kept, errs
}
