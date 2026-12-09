package hookexecution

import (
	"errors"
	"fmt"
	"sync/atomic"
	"unsafe"

	"github.com/prebid/openrtb/v20/openrtb2"
	"github.com/prebid/prebid-server/v4/config"
	"github.com/prebid/prebid-server/v4/hooks/hookstage"
	"github.com/prebid/prebid-server/v4/metrics"
	"github.com/prebid/prebid-server/v4/openrtb_ext"
	"github.com/prebid/prebid-server/v4/tdl"
	"github.com/prebid/prebid-server/v4/util/jsonutil"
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

// It returns nil where the payload holds no label, so every module gets the
// payload itself and the group runs as it does without the rule.
func newTDLPayloads[P any](settings *tdlSettings, account *config.Account, payload P) *tdlPayloads {
	if settings == nil {
		settings = &tdlSettings{}
	}
	switch p := any(&payload).(type) {
	case hookstage.RequestUpdater:
		rw := p.GetBidderRequestPayload()
		if rw == nil || rw.BidRequest == nil {
			return nil
		}
		t := &tdlPayloads{settings: settings, account: account}
		if err := rw.RebuildRequest(); err != nil {
			return t.unjudged()
		}
		t.handOff = t.newHandOff(tdl.PublisherDomain(rw.BidRequest))
		labeled, err := t.handOff.Scan(rw.BidRequest)
		if err != nil {
			return t.unjudged()
		}
		if !labeled {
			return nil
		}
		t.request = rw
		return t
	case *hookstage.RawAuctionRequestPayload:
		return newBodyPayloads(settings, account, *p)
	case *hookstage.EntrypointPayload:
		return newBodyPayloads(settings, account, p.Body)
	}
	return nil
}

func newBodyPayloads(settings *tdlSettings, account *config.Account, body []byte) *tdlPayloads {
	if !tdl.MayHoldLabel(body) {
		return nil
	}
	t := &tdlPayloads{settings: settings, account: account}
	t.scanBody(body)
	if t.request == nil && t.body == nil {
		return nil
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
	if t == nil || (t.request == nil && t.body == nil) {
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

// groupPayloads returns the payload each module of a group gets, and
// whether its hook is called. Where the modules get different versions,
// each module gets its own full copy of its version, so that a module that
// writes into its payload in place, which the hook contract doesn't allow
// but nothing stops, can't change what another module of the group reads.
// Where every module gets the same payload nothing is copied.
func groupPayloads[P any](t *tdlPayloads, modules []string, payload P) ([]P, []bool) {
	payloads := make([]P, len(modules))
	called := make([]bool, len(modules))
	seen := make(map[uintptr]struct{})
	for i, module := range modules {
		payloads[i], called[i] = forModule(t, module, payload)
		if called[i] {
			seen[payloadIdentity(payloads[i])] = struct{}{}
		}
	}
	if len(seen) < 2 {
		return payloads, called
	}
	for i := range payloads {
		if called[i] {
			payloads[i], called[i] = fullCopy(payloads[i])
		}
	}
	return payloads, called
}

// payloadIdentity names the request data a payload holds by its address.
func payloadIdentity[P any](payload P) uintptr {
	switch p := any(&payload).(type) {
	case hookstage.RequestUpdater:
		if rw := p.GetBidderRequestPayload(); rw != nil {
			return uintptr(unsafe.Pointer(rw.BidRequest))
		}
	case *hookstage.RawAuctionRequestPayload:
		return uintptr(unsafe.Pointer(unsafe.SliceData(*p)))
	case *hookstage.EntrypointPayload:
		return uintptr(unsafe.Pointer(unsafe.SliceData(p.Body)))
	}
	return 0
}

// fullCopy gives a payload request data that shares nothing with any other
// payload. A payload that can't be copied isn't handed out.
func fullCopy[P any](payload P) (P, bool) {
	out := payload
	switch p := any(&out).(type) {
	case hookstage.RequestUpdater:
		rw := p.GetBidderRequestPayload()
		if rw == nil || rw.BidRequest == nil {
			return out, true
		}
		req, err := copyRequest(rw.BidRequest)
		if err != nil {
			return payload, false
		}
		p.SetBidderRequestPayload(&openrtb_ext.RequestWrapper{BidRequest: req})
	case *hookstage.RawAuctionRequestPayload:
		*p = append(hookstage.RawAuctionRequestPayload(nil), (*p)...)
	case *hookstage.EntrypointPayload:
		p.Body = append([]byte(nil), p.Body...)
	}
	return out, true
}

func copyRequest(req *openrtb2.BidRequest) (*openrtb2.BidRequest, error) {
	b, err := jsonutil.Marshal(req)
	if err != nil {
		return nil, err
	}
	var out openrtb2.BidRequest
	if err := jsonutil.UnmarshalValid(b, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// handleHookMutationsOnVersion applies a module's mutations where the
// payload holds elements the module's version leaves out. The mutations run
// on the module's own version, so the module's code never reads what it
// isn't paired for, and the changes are then merged into the payload, with
// every left-out element kept where it is. A change that can't be merged
// without losing a left-out element keeps the element, applies the rest,
// and records a warning. It reports false where the module may get all of
// the payload, and the mutations then apply to the payload as before.
func handleHookMutationsOnVersion[P any](
	ctx executionContext,
	payload P,
	hr hookResponse[P],
	hookOutcome *HookOutcome,
	metricEngine metrics.MetricsEngine,
	labels metrics.ModuleLabels,
) (P, bool) {
	if len(hr.Result.ChangeSet.Mutations()) == 0 {
		return payload, false
	}
	settings := ctx.tdl
	if settings == nil {
		settings = &tdlSettings{}
	}

	var data []byte
	var rw *openrtb_ext.RequestWrapper
	var publisher string
	switch p := any(&payload).(type) {
	case hookstage.RequestUpdater:
		rw = p.GetBidderRequestPayload()
		if rw == nil || rw.BidRequest == nil || rw.RebuildRequest() != nil {
			return payload, false
		}
		publisher = tdl.PublisherDomain(rw.BidRequest)
		probe := tdl.NewHandOff(settings.pairs, publisher)
		if labeled, err := probe.Scan(rw.BidRequest); err != nil || !labeled {
			return payload, false
		}
		b, err := jsonutil.Marshal(rw.BidRequest)
		if err != nil {
			return payload, false
		}
		data = b
	case *hookstage.RawAuctionRequestPayload:
		data = *p
	case *hookstage.EntrypointPayload:
		data = p.Body
	default:
		return payload, false
	}
	if rw == nil {
		if !tdl.MayHoldLabel(data) {
			return payload, false
		}
		publisher = tdl.PublisherDomainJSON(data)
	}

	h := tdl.NewHandOff(settings.pairs, publisher)
	if ctx.account != nil {
		ctx.account.Privacy.TDL.Withhold(h.Withhold)
	}
	receiver := h.Receiver(settings.domains[hr.HookID.ModuleCode])
	version, err := tdl.VersionJSON(receiver, data)
	if errors.Is(err, tdl.ErrWithheld) || err != nil {
		hookOutcome.Warnings = append(hookOutcome.Warnings,
			"hook mutations not applied: the module may get none of the payload under the TDL rule")
		return payload, true
	}
	if len(version) == len(data) && unsafe.SliceData(version) == unsafe.SliceData(data) {
		return payload, false
	}

	// The module's own version, which its mutations run on.
	own := payload
	switch p := any(&own).(type) {
	case hookstage.RequestUpdater:
		var req openrtb2.BidRequest
		if err := jsonutil.UnmarshalValid(version, &req); err != nil {
			return payload, true
		}
		p.SetBidderRequestPayload(&openrtb_ext.RequestWrapper{BidRequest: &req})
	case *hookstage.RawAuctionRequestPayload:
		*p = append(hookstage.RawAuctionRequestPayload(nil), version...)
	case *hookstage.EntrypointPayload:
		p.Body = append([]byte(nil), version...)
	}
	own = handleHookMutations(own, hr, hookOutcome, metricEngine, labels)

	var changed []byte
	switch p := any(&own).(type) {
	case hookstage.RequestUpdater:
		ownRW := p.GetBidderRequestPayload()
		if ownRW == nil || ownRW.BidRequest == nil || ownRW.RebuildRequest() != nil {
			return payload, true
		}
		if changed, err = jsonutil.Marshal(ownRW.BidRequest); err != nil {
			return payload, true
		}
	case *hookstage.RawAuctionRequestPayload:
		changed = *p
	case *hookstage.EntrypointPayload:
		changed = p.Body
	}

	merged, conflicts, err := tdl.MergeJSON(receiver, data, changed)
	if err != nil {
		hookOutcome.Warnings = append(hookOutcome.Warnings, fmt.Sprintf("hook mutations not merged under the TDL rule: %s", err))
		return payload, true
	}
	if conflicts > 0 {
		hookOutcome.Warnings = append(hookOutcome.Warnings, fmt.Sprintf(
			"%d hook changes kept data labeled with a TDL the module is not paired for, and the rest of each change was applied", conflicts))
	}

	switch p := any(&payload).(type) {
	case hookstage.RequestUpdater:
		var req openrtb2.BidRequest
		if err := jsonutil.UnmarshalValid(merged, &req); err != nil {
			hookOutcome.Warnings = append(hookOutcome.Warnings, fmt.Sprintf("hook mutations not merged under the TDL rule: %s", err))
			return payload, true
		}
		// The payload's wrapper is changed in place, as mutations change it,
		// because the stage executors keep using it.
		*rw.BidRequest = req
		*rw = openrtb_ext.RequestWrapper{BidRequest: rw.BidRequest}
		p.SetBidderRequestPayload(rw)
	case *hookstage.RawAuctionRequestPayload:
		*p = merged
	case *hookstage.EntrypointPayload:
		p.Body = merged
	}
	return payload, true
}
