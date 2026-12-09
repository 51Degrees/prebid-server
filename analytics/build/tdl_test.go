package build

import (
	"encoding/json"
	"testing"

	"github.com/prebid/openrtb/v20/openrtb2"
	"github.com/prebid/prebid-server/v4/analytics"
	"github.com/prebid/prebid-server/v4/config"
	"github.com/prebid/prebid-server/v4/openrtb_ext"
	"github.com/prebid/prebid-server/v4/privacy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	analyticsTestTDL       = "https://ex.io/a.txt"
	analyticsTestPublisher = "publisher.example"
)

type analyticsStubPairs map[string]bool

func (p analyticsStubPairs) Paired(tdl, receiverDomain, publisherDomain string) bool {
	return tdl == analyticsTestTDL && publisherDomain == analyticsTestPublisher && p[receiverDomain]
}

// recordingModule keeps the request wrapper of each event it logs.
type recordingModule struct {
	mockAnalytics
	auction, amp, video *openrtb_ext.RequestWrapper
}

func (m *recordingModule) LogAuctionObject(ao *analytics.AuctionObject) {
	m.auction = ao.RequestWrapper
}
func (m *recordingModule) LogAmpObject(ao *analytics.AmpObject)     { m.amp = ao.RequestWrapper }
func (m *recordingModule) LogVideoObject(vo *analytics.VideoObject) { m.video = vo.RequestWrapper }

func analyticsTestRequest(labeled bool) *openrtb_ext.RequestWrapper {
	ext := json.RawMessage(nil)
	if labeled {
		ext = json.RawMessage(`{"tdl":["` + analyticsTestTDL + `"]}`)
	}
	return &openrtb_ext.RequestWrapper{BidRequest: &openrtb2.BidRequest{
		ID:   "req",
		Site: &openrtb2.Site{Publisher: &openrtb2.Publisher{Domain: analyticsTestPublisher}},
		User: &openrtb2.User{EIDs: []openrtb2.EID{
			{Source: "51degrees.com", UIDs: []openrtb2.UID{{ID: "x"}}, Ext: ext},
			{Source: "id5-sync.com", UIDs: []openrtb2.UID{{ID: "y"}}},
		}},
	}}
}

func newTestTDLAnalytics(pairs analyticsStubPairs) (*tdlAnalytics, map[string]*recordingModule) {
	recorders := map[string]*recordingModule{"paired": {}, "unpaired1": {}, "unpaired2": {}, "nodomain": {}}
	modules := enabledAnalytics{}
	for name, m := range recorders {
		modules[name] = m
	}
	return &tdlAnalytics{
		modules: modules,
		domains: map[string]string{"paired": "paired.example", "unpaired1": "u1.example", "unpaired2": "u2.example"},
		pairs:   pairs,
	}, recorders
}

func eidCount(rw *openrtb_ext.RequestWrapper) int {
	if rw == nil || rw.User == nil {
		return 0
	}
	return len(rw.User.EIDs)
}

func TestTDLAnalyticsPairedAndUnpaired(t *testing.T) {
	runner, recorders := newTestTDLAnalytics(analyticsStubPairs{"paired.example": true})
	rw := analyticsTestRequest(true)
	ao := &analytics.AuctionObject{RequestWrapper: rw}

	runner.LogAuctionObject(ao, privacy.ActivityControl{})

	assert.Same(t, rw, recorders["paired"].auction, "the paired module gets the request itself")
	assert.Equal(t, 1, eidCount(recorders["unpaired1"].auction))
	assert.Equal(t, "id5-sync.com", recorders["unpaired1"].auction.User.EIDs[0].Source)
	assert.Same(t, recorders["unpaired1"].auction, recorders["unpaired2"].auction, "unpaired modules share one version")
	assert.Same(t, recorders["unpaired1"].auction, recorders["nodomain"].auction, "a module with no domain is unpaired")
	assert.Same(t, rw, ao.RequestWrapper, "the event is left as it was")
	assert.Equal(t, 2, eidCount(rw), "the request itself is unchanged")
}

func TestTDLAnalyticsNothingLabeled(t *testing.T) {
	runner, recorders := newTestTDLAnalytics(analyticsStubPairs{})
	rw := analyticsTestRequest(false)

	runner.LogAmpObject(&analytics.AmpObject{RequestWrapper: rw}, privacy.ActivityControl{})
	runner.LogVideoObject(&analytics.VideoObject{RequestWrapper: rw}, privacy.ActivityControl{})

	for name, m := range recorders {
		assert.Same(t, rw, m.amp, name)
		assert.Same(t, rw, m.video, name)
	}
}

func TestTDLAnalyticsLabeledRequestIsWithheld(t *testing.T) {
	runner, recorders := newTestTDLAnalytics(analyticsStubPairs{"paired.example": true})
	rw := analyticsTestRequest(false)
	rw.Ext = json.RawMessage(`{"tdl":["` + analyticsTestTDL + `"]}`)

	runner.LogAuctionObject(&analytics.AuctionObject{RequestWrapper: rw}, privacy.ActivityControl{})

	assert.Same(t, rw, recorders["paired"].auction)
	require.NotNil(t, recorders["unpaired1"].auction)
	assert.Equal(t, &openrtb2.BidRequest{}, recorders["unpaired1"].auction.BidRequest)
}

func TestTDLAnalyticsAccountWithholding(t *testing.T) {
	runner, recorders := newTestTDLAnalytics(analyticsStubPairs{"paired.example": true})
	rw := analyticsTestRequest(true)
	account := &config.Account{Privacy: config.AccountPrivacy{TDL: config.AccountTDL{
		Deny: []config.AccountTDLDeny{{TDL: analyticsTestTDL, Receivers: []string{"paired.example"}}},
	}}}

	runner.LogAuctionObject(&analytics.AuctionObject{RequestWrapper: rw, Account: account}, privacy.ActivityControl{})

	assert.Equal(t, 1, eidCount(recorders["paired"].auction))
	assert.Same(t, recorders["paired"].auction, recorders["unpaired1"].auction)
}

// A change made through the request wrapper reaches the request's ext only
// when the wrapper is rebuilt, so the rule rebuilds the wrapper before it
// scans. A label set that way is left out for an unpaired module.
func TestTDLAnalyticsLabelSetThroughWrapper(t *testing.T) {
	runner, recorders := newTestTDLAnalytics(analyticsStubPairs{"paired.example": true})
	rw := analyticsTestRequest(false)
	userExt, err := rw.GetUserExt()
	require.NoError(t, err)
	userExt.SetEid(&[]openrtb2.EID{{Source: "labeled.example", UIDs: []openrtb2.UID{{ID: "z"}},
		Ext: json.RawMessage(`{"tdl":["` + analyticsTestTDL + `"]}`)}})
	require.NotContains(t, string(rw.User.Ext), "labeled.example", "the label is only in the wrapper")

	runner.LogAuctionObject(&analytics.AuctionObject{RequestWrapper: rw}, privacy.ActivityControl{})

	unpaired := recorders["unpaired1"].auction
	require.NotNil(t, unpaired)
	require.NoError(t, unpaired.RebuildRequest())
	assert.NotContains(t, string(unpaired.User.Ext), "labeled.example", "the unpaired module doesn't get it")
	assert.Contains(t, string(recorders["paired"].auction.User.Ext), "labeled.example", "the paired module does")
}
