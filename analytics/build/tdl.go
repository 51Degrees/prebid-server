package build

import (
	"sort"

	"github.com/prebid/openrtb/v20/openrtb2"

	"github.com/prebid/prebid-server/v4/analytics"
	"github.com/prebid/prebid-server/v4/config"
	"github.com/prebid/prebid-server/v4/logger"
	"github.com/prebid/prebid-server/v4/openrtb_ext"
	"github.com/prebid/prebid-server/v4/privacy"
	"github.com/prebid/prebid-server/v4/tdl"
)

// NewWithTDL returns the analytics runner of New with the TDL rule applied
// to the request each module gets. Each module is a receiver named by the
// domain in its configuration, and a module with none is never a pair.
func NewWithTDL(cfg *config.Analytics, pairs tdl.Pairs) analytics.Runner {
	modules := New(cfg).(enabledAnalytics)
	return &tdlAnalytics{modules: modules, domains: cfg.Domains(), pairs: pairs}
}

// tdlAnalytics applies the TDL rule once per event. Modules that may get
// the same labeled elements form a group, which gets one version of the
// request, built once, and the modules in a group are run as the plain
// runner runs them.
type tdlAnalytics struct {
	modules enabledAnalytics
	domains map[string]string
	pairs   tdl.Pairs
}

// analyticsGroup is the modules that get one version of the request.
type analyticsGroup struct {
	request *openrtb_ext.RequestWrapper
	modules enabledAnalytics
}

// groups applies the rule to the request of one event. With nothing
// labeled there is one group, every module with the request itself.
// Modules whose request is itself labeled for a TDL they aren't paired for
// get an empty request.
func (t *tdlAnalytics) groups(rw *openrtb_ext.RequestWrapper, account *config.Account) []analyticsGroup {
	all := []analyticsGroup{{request: rw, modules: t.modules}}
	if rw == nil || rw.BidRequest == nil {
		return all
	}
	if err := rw.RebuildRequest(); err != nil {
		logger.Errorf("TDL rule could not rebuild the request for analytics: %v", err)
		return t.withheldGroup()
	}
	handOff := tdl.NewHandOff(t.pairs, tdl.PublisherDomain(rw.BidRequest))
	if account != nil {
		account.Privacy.TDL.Withhold(handOff.Withhold)
	}
	labeled, err := handOff.Scan(rw.BidRequest)
	if err != nil {
		// Data the rule can't judge goes to no module.
		return t.withheldGroup()
	}
	if !labeled {
		return all
	}

	names := make([]string, 0, len(t.modules))
	for name := range t.modules {
		names = append(names, name)
	}
	sort.Strings(names)

	var groups []analyticsGroup
	index := make(map[any]int)
	for _, name := range names {
		version, err := tdl.Version(handOff.Receiver(t.domains[name]), rw.BidRequest)
		key := any(version)
		if err != nil {
			// ErrWithheld, or data the rule can't judge, goes to no module.
			version, key = nil, nil
		}
		i, ok := index[key]
		if !ok {
			request := emptyRequest()
			switch {
			case version == rw.BidRequest:
				request = rw
			case version != nil:
				request = &openrtb_ext.RequestWrapper{BidRequest: version}
			}
			i = len(groups)
			index[key] = i
			groups = append(groups, analyticsGroup{request: request, modules: enabledAnalytics{}})
		}
		groups[i].modules[name] = t.modules[name]
	}
	return groups
}

func (t *tdlAnalytics) withheldGroup() []analyticsGroup {
	return []analyticsGroup{{request: emptyRequest(), modules: t.modules}}
}

// emptyRequest is what a module gets in place of a request it may get none
// of, so that it still logs the event's status and response.
func emptyRequest() *openrtb_ext.RequestWrapper {
	return &openrtb_ext.RequestWrapper{BidRequest: &openrtb2.BidRequest{}}
}

func (t *tdlAnalytics) LogAuctionObject(ao *analytics.AuctionObject, ac privacy.ActivityControl) {
	original := ao.RequestWrapper
	for _, g := range t.groups(original, ao.Account) {
		ao.RequestWrapper = g.request
		g.modules.LogAuctionObject(ao, ac)
	}
	ao.RequestWrapper = original
}

func (t *tdlAnalytics) LogVideoObject(vo *analytics.VideoObject, ac privacy.ActivityControl) {
	original := vo.RequestWrapper
	// The video event carries no account, so no withholding applies.
	for _, g := range t.groups(original, nil) {
		vo.RequestWrapper = g.request
		g.modules.LogVideoObject(vo, ac)
	}
	vo.RequestWrapper = original
}

func (t *tdlAnalytics) LogAmpObject(ao *analytics.AmpObject, ac privacy.ActivityControl) {
	original := ao.RequestWrapper
	// The AMP event carries no account, so no withholding applies.
	for _, g := range t.groups(original, nil) {
		ao.RequestWrapper = g.request
		g.modules.LogAmpObject(ao, ac)
	}
	ao.RequestWrapper = original
}

// Cookie sync, setuid and notification events carry no request data.

func (t *tdlAnalytics) LogCookieSyncObject(cso *analytics.CookieSyncObject) {
	t.modules.LogCookieSyncObject(cso)
}

func (t *tdlAnalytics) LogSetUIDObject(so *analytics.SetUIDObject) {
	t.modules.LogSetUIDObject(so)
}

func (t *tdlAnalytics) LogNotificationEventObject(ne *analytics.NotificationEvent, ac privacy.ActivityControl) {
	t.modules.LogNotificationEventObject(ne, ac)
}

func (t *tdlAnalytics) Shutdown() {
	t.modules.Shutdown()
}
