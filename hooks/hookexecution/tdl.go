package hookexecution

import (
	"sync/atomic"

	"github.com/prebid/prebid-server/v4/config"
	"github.com/prebid/prebid-server/v4/hooks/hookstage"
	"github.com/prebid/prebid-server/v4/openrtb_ext"
	"github.com/prebid/prebid-server/v4/tdl"
)

// tdlSettings are the pairs the TDL rule reads and the primary organization
// domain of each module, keyed by the module's code "vendor.module_name".
type tdlSettings struct {
	pairs   tdl.Pairs
	domains map[string]string
}

var currentTDLSettings atomic.Pointer[tdlSettings]

// SetTDL sets, for the hook executors made after it, the pairs the TDL rule
// reads and the primary organization domain of each module. Without it no
// module is a pair for any TDL, so data labeled with a TDL is left out of
// every payload a module gets.
func SetTDL(pairs tdl.Pairs, domains map[string]string) {
	currentTDLSettings.Store(&tdlSettings{pairs: pairs, domains: domains})
}

func loadTDLSettings() *tdlSettings {
	if s := currentTDLSettings.Load(); s != nil {
		return s
	}
	return &tdlSettings{}
}

// tdlPayloads applies the TDL rule to the payload of one call of a group of
// hooks. It makes one pass over the payload's request data, and modules
// that may get the same labeled elements get the same version, built once.
// The rule covers the stages whose payload holds request data: the
// entrypoint and raw auction request bodies, and the processed auction and
// bidder requests. The other stages hold responses only.
type tdlPayloads struct {
	settings *tdlSettings
	account  *config.Account
	handOff  *tdl.HandOff
	// request or body is the payload's request data where it is labeled.
	request *openrtb_ext.RequestWrapper
	body    []byte
	// versions holds the wrapper made for each version of the request, so
	// every module in a group gets the same one.
	versions map[any]*openrtb_ext.RequestWrapper
}

func newTDLPayloads[P any](settings *tdlSettings, account *config.Account, payload P) *tdlPayloads {
	if settings == nil {
		settings = &tdlSettings{}
	}
	t := &tdlPayloads{settings: settings, account: account}
	switch p := any(&payload).(type) {
	case hookstage.RequestUpdater:
		rw := p.GetBidderRequestPayload()
		if rw == nil || rw.BidRequest == nil {
			return t
		}
		if err := rw.RebuildRequest(); err != nil {
			return t.unjudged()
		}
		t.handOff = t.newHandOff(tdl.PublisherDomain(rw.BidRequest))
		labeled, err := t.handOff.Scan(rw.BidRequest)
		if err != nil {
			return t.unjudged()
		}
		if labeled {
			t.request = rw
		}
	case *hookstage.RawAuctionRequestPayload:
		t.scanBody(*p)
	case *hookstage.EntrypointPayload:
		t.scanBody(p.Body)
	}
	return t
}

func (t *tdlPayloads) scanBody(body []byte) {
	t.handOff = t.newHandOff(tdl.PublisherDomainJSON(body))
	labeled, err := t.handOff.ScanJSON(body)
	if err != nil {
		// A body that may hold a label and isn't valid JSON can't be
		// judged. It is the endpoint's to reject, and goes to no module.
		t.handOff = nil
		t.body = body
		return
	}
	if labeled {
		t.body = body
	}
}

func (t *tdlPayloads) newHandOff(publisher string) *tdl.HandOff {
	h := tdl.NewHandOff(t.settings.pairs, publisher)
	if t.account != nil {
		t.account.Privacy.TDL.Withhold(h.Withhold)
	}
	return h
}

func (t *tdlPayloads) unjudged() *tdlPayloads {
	t.handOff = nil
	t.request = &openrtb_ext.RequestWrapper{}
	return t
}

// forModule returns the payload the module gets, and false where the
// module may get none of it, so its hook is not called.
func forModule[P any](t *tdlPayloads, module string, payload P) (P, bool) {
	if t.request == nil && t.body == nil {
		return payload, true
	}
	if t.handOff == nil {
		return payload, false
	}
	receiver := t.handOff.Receiver(t.settings.domains[module])
	out := payload
	switch p := any(&out).(type) {
	case hookstage.RequestUpdater:
		version, err := tdl.Version(receiver, t.request.BidRequest)
		if err != nil {
			return payload, false
		}
		if version == t.request.BidRequest {
			return payload, true
		}
		rw, ok := t.versions[version]
		if !ok {
			rw = &openrtb_ext.RequestWrapper{BidRequest: version}
			if t.versions == nil {
				t.versions = make(map[any]*openrtb_ext.RequestWrapper)
			}
			t.versions[version] = rw
		}
		p.SetBidderRequestPayload(rw)
	case *hookstage.RawAuctionRequestPayload:
		body, err := tdl.VersionJSON(receiver, *p)
		if err != nil {
			return payload, false
		}
		*p = body
	case *hookstage.EntrypointPayload:
		body, err := tdl.VersionJSON(receiver, p.Body)
		if err != nil {
			return payload, false
		}
		p.Body = body
	}
	return out, true
}
