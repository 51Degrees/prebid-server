package exchange

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prebid/openrtb/v20/openrtb2"
	"github.com/prebid/prebid-server/v4/adapters"
	"github.com/prebid/prebid-server/v4/config"
	"github.com/prebid/prebid-server/v4/currency"
	"github.com/prebid/prebid-server/v4/errortypes"
	"github.com/prebid/prebid-server/v4/experiment/adscert"
	"github.com/prebid/prebid-server/v4/firstpartydata"
	"github.com/prebid/prebid-server/v4/gdpr"
	"github.com/prebid/prebid-server/v4/hooks/hookexecution"
	"github.com/prebid/prebid-server/v4/metrics"
	metricsConfig "github.com/prebid/prebid-server/v4/metrics/config"
	"github.com/prebid/prebid-server/v4/openrtb_ext"
	"github.com/prebid/prebid-server/v4/prebid_cache_client"
	"github.com/prebid/prebid-server/v4/tdl"
	"github.com/prebid/prebid-server/v4/util/jsonutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	tdlTestTDL       = "https://ex.io/a.txt"
	tdlTestPublisher = "publisher.example"
)

// tdlTestBidders are eight bidders, each with its own domain.
var tdlTestBidders = []string{"appnexus", "criteo", "ix", "openx", "pubmatic", "rubicon", "sovrn", "triplelift"}

// tdlStubPairs pairs the listed receiver domains with the test publisher for
// the test TDL.
type tdlStubPairs map[string]bool

func (p tdlStubPairs) Paired(tdl, receiverDomain, publisherDomain string) bool {
	return tdl == tdlTestTDL && publisherDomain == tdlTestPublisher && p[receiverDomain]
}

func tdlTestDomain(bidder string) string {
	return bidder + ".example"
}

func tdlTestBidderInfos() config.BidderInfos {
	infos := config.BidderInfos{}
	for _, bidder := range tdlTestBidders {
		// OpenRTB 2.6 bidders get user.eids as they are. A 2.5 bidder gets a
		// copy of the user with the eids moved into user.ext, made per bidder.
		infos[bidder] = config.BidderInfo{Domain: tdlTestDomain(bidder), OpenRTB: &config.OpenRTBInfo{Version: "2.6"}}
	}
	return infos
}

// tdlTestRequest is a site request for the eight bidders, with a 51Did-like
// eid labeled with the test TDL where labeled is true.
func tdlTestRequest(labeled bool) *openrtb2.BidRequest {
	params := make([]string, 0, len(tdlTestBidders))
	for _, bidder := range tdlTestBidders {
		params = append(params, fmt.Sprintf(`"%s":{"placementId":1}`, bidder))
	}
	eidExt := json.RawMessage(nil)
	if labeled {
		eidExt = json.RawMessage(`{"tdl":["` + tdlTestTDL + `"]}`)
	}
	return &openrtb2.BidRequest{
		ID: "req",
		Imp: []openrtb2.Imp{{
			ID:     "imp1",
			Banner: &openrtb2.Banner{Format: []openrtb2.Format{{W: 300, H: 250}}},
			Ext:    json.RawMessage(`{"prebid":{"bidder":{` + strings.Join(params, ",") + `}}}`),
		}},
		Site: &openrtb2.Site{
			Page:      "https://www.publisher.example/article",
			Domain:    "www.publisher.example",
			Publisher: &openrtb2.Publisher{ID: "pub", Domain: tdlTestPublisher},
		},
		Device: &openrtb2.Device{UA: "ua", IP: "132.173.230.74"},
		User: &openrtb2.User{
			ID: "user",
			EIDs: []openrtb2.EID{
				{Source: "51degrees.com", UIDs: []openrtb2.UID{{ID: "x"}}, Ext: eidExt},
				{Source: "id5-sync.com", UIDs: []openrtb2.UID{{ID: "y"}}},
			},
		},
	}
}

func tdlTestSplitter(pairs tdlStubPairs) *requestSplitter {
	return &requestSplitter{
		bidderToSyncerKey: map[string]string{},
		me:                &metrics.MetricsEngineMock{},
		privacyConfig:     config.Privacy{},
		gdprPermsBuilder: fakePermissionsBuilder{
			permissions: &permissionsMock{allowAllBidders: true},
		}.Builder,
		bidderInfo: tdlTestBidderInfos(),
		tdlPairs:   pairs,
	}
}

func tdlTestSplit(t *testing.T, pairs tdlStubPairs, req *openrtb2.BidRequest) (map[string]*openrtb2.BidRequest, []BidderRequest, []error) {
	t.Helper()
	auctionReq := AuctionRequest{
		BidRequestWrapper: &openrtb_ext.RequestWrapper{BidRequest: req},
		UserSyncs:         &emptyUsersync{},
		TCF2Config:        gdpr.NewTCF2Config(config.TCF2{}, config.AccountGDPR{}),
	}
	bidderRequests, _, errs := tdlTestSplitter(pairs).cleanOpenRTBRequests(context.Background(), auctionReq, nil, map[string]float64{})
	byBidder := make(map[string]*openrtb2.BidRequest, len(bidderRequests))
	for _, br := range bidderRequests {
		byBidder[string(br.BidderName)] = br.BidRequest
	}
	return byBidder, bidderRequests, errs
}

func eidSources(req *openrtb2.BidRequest) []string {
	var sources []string
	if req.User != nil {
		for _, eid := range req.User.EIDs {
			sources = append(sources, eid.Source)
		}
	}
	sort.Strings(sources)
	return sources
}

func TestTDLPairedBidderGetsLabeledElement(t *testing.T) {
	req := tdlTestRequest(true)
	byBidder, _, errs := tdlTestSplit(t, tdlStubPairs{tdlTestDomain("appnexus"): true}, req)
	require.Empty(t, errortypes.FatalOnly(errs))
	require.Len(t, byBidder, len(tdlTestBidders))

	assert.Equal(t, []string{"51degrees.com", "id5-sync.com"}, eidSources(byBidder["appnexus"]))
	for _, bidder := range tdlTestBidders[1:] {
		assert.Equal(t, []string{"id5-sync.com"}, eidSources(byBidder[bidder]), bidder)
	}
	assert.Len(t, req.User.EIDs, 2, "the request itself is unchanged")
}

func TestTDLOpenRTB25Bidder(t *testing.T) {
	req := tdlTestRequest(true)
	splitter := tdlTestSplitter(tdlStubPairs{tdlTestDomain("appnexus"): true})
	splitter.bidderInfo["rubicon"] = config.BidderInfo{Domain: tdlTestDomain("rubicon")}
	splitter.bidderInfo["appnexus"] = config.BidderInfo{Domain: tdlTestDomain("appnexus")}
	auctionReq := AuctionRequest{
		BidRequestWrapper: &openrtb_ext.RequestWrapper{BidRequest: req},
		UserSyncs:         &emptyUsersync{},
		TCF2Config:        gdpr.NewTCF2Config(config.TCF2{}, config.AccountGDPR{}),
	}
	bidderRequests, _, errs := splitter.cleanOpenRTBRequests(context.Background(), auctionReq, nil, map[string]float64{})
	require.Empty(t, errortypes.FatalOnly(errs))
	for _, br := range bidderRequests {
		switch br.BidderName {
		case "appnexus":
			assert.Contains(t, string(br.BidRequest.User.Ext), "51degrees.com")
		case "rubicon":
			assert.Contains(t, string(br.BidRequest.User.Ext), "id5-sync.com")
			assert.NotContains(t, string(br.BidRequest.User.Ext), "51degrees.com")
		}
	}
}

// tdlTestGroups applies the rule to the request as the split does, and
// returns each group's version of the request with its bidders.
func tdlTestGroups(t *testing.T, pairs tdlStubPairs, req *openrtb2.BidRequest) map[*openrtb2.BidRequest][]string {
	t.Helper()
	auctionReq := AuctionRequest{BidRequestWrapper: &openrtb_ext.RequestWrapper{BidRequest: req}}
	imps, err := splitImps(req.Imp, nil, nil, false, nil)
	require.NoError(t, err)
	groups, _, err := tdlTestSplitter(pairs).groupByTDL(auctionReq, nil, nil, imps)
	require.NoError(t, err)
	versions := make(map[*openrtb2.BidRequest][]string)
	for _, g := range groups {
		var bidders []string
		for bidder := range g.bidders {
			bidders = append(bidders, bidder)
		}
		if g.bidders == nil {
			bidders = []string{"*"}
		}
		sort.Strings(bidders)
		versions[g.req.BidRequest] = bidders
	}
	return versions
}

func TestTDLTwoVersionsForOnePairedBidder(t *testing.T) {
	req := tdlTestRequest(true)
	versions := tdlTestGroups(t, tdlStubPairs{tdlTestDomain("appnexus"): true}, req)

	require.Len(t, versions, 2)
	assert.Equal(t, []string{"appnexus"}, versions[req], "the paired bidder is split from the request itself")
	for version, bidders := range versions {
		if version == req {
			continue
		}
		assert.Len(t, bidders, len(tdlTestBidders)-1)
		assert.Equal(t, []string{"id5-sync.com"}, eidSources(version))
		assert.Same(t, req.Site, version.Site, "the site holds no label, so it is shared")
		assert.Equal(t, &req.Imp[0], &version.Imp[0], "the imps hold no label, so they are shared")
	}

	// The site holds no label and PBS doesn't copy it per bidder, so every
	// bidder's request shares it.
	byBidder, _, _ := tdlTestSplit(t, tdlStubPairs{tdlTestDomain("appnexus"): true}, req)
	for _, bidder := range tdlTestBidders {
		assert.Same(t, req.Site, byBidder[bidder].Site, bidder)
	}
}

func TestTDLUnpairedBiddersShareOneVersion(t *testing.T) {
	req := tdlTestRequest(true)
	versions := tdlTestGroups(t, tdlStubPairs{}, req)

	require.Len(t, versions, 1)
	for version, bidders := range versions {
		assert.NotSame(t, req, version)
		assert.Equal(t, tdlTestBidders, sortedCopy(bidders))
		assert.Equal(t, []string{"id5-sync.com"}, eidSources(version))
	}
}

func TestTDLEveryBidderPairedNothingCopied(t *testing.T) {
	pairs := tdlStubPairs{}
	for _, bidder := range tdlTestBidders {
		pairs[tdlTestDomain(bidder)] = true
	}
	req := tdlTestRequest(true)
	versions := tdlTestGroups(t, pairs, req)

	require.Len(t, versions, 1)
	assert.Contains(t, versions, req)
}

func TestTDLNothingLabeledNothingCopied(t *testing.T) {
	req := tdlTestRequest(false)
	versions := tdlTestGroups(t, tdlStubPairs{}, req)
	assert.Equal(t, map[*openrtb2.BidRequest][]string{req: {"*"}}, versions)

	byBidder, _, _ := tdlTestSplit(t, tdlStubPairs{}, req)
	require.Len(t, byBidder, len(tdlTestBidders))
	for _, bidder := range tdlTestBidders {
		assert.Same(t, req.Site, byBidder[bidder].Site, bidder)
	}
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func TestTDLLabeledRequestIsWithheld(t *testing.T) {
	req := tdlTestRequest(false)
	req.Ext = json.RawMessage(`{"tdl":["` + tdlTestTDL + `"]}`)
	byBidder, _, errs := tdlTestSplit(t, tdlStubPairs{tdlTestDomain("appnexus"): true}, req)

	assert.Len(t, byBidder, 1)
	assert.Contains(t, byBidder, "appnexus")
	assert.Len(t, errortypes.WarningOnly(errs), len(tdlTestBidders)-1)
}

func TestTDLBidderFirstPartyData(t *testing.T) {
	req := tdlTestRequest(false)
	labeledUser := &openrtb2.User{
		ID: "user",
		EIDs: []openrtb2.EID{
			{Source: "51degrees.com", UIDs: []openrtb2.UID{{ID: "x"}}, Ext: json.RawMessage(`{"tdl":["` + tdlTestTDL + `"]}`)},
			{Source: "id5-sync.com", UIDs: []openrtb2.UID{{ID: "y"}}},
		},
	}
	auctionReq := AuctionRequest{
		BidRequestWrapper: &openrtb_ext.RequestWrapper{BidRequest: req},
		UserSyncs:         &emptyUsersync{},
		TCF2Config:        gdpr.NewTCF2Config(config.TCF2{}, config.AccountGDPR{}),
		FirstPartyData: map[openrtb_ext.BidderName]*firstpartydata.ResolvedFirstPartyData{
			"appnexus": {User: labeledUser},
			"rubicon":  {User: labeledUser},
		},
	}
	bidderRequests, _, errs := tdlTestSplitter(tdlStubPairs{tdlTestDomain("appnexus"): true}).cleanOpenRTBRequests(context.Background(), auctionReq, nil, map[string]float64{})
	require.Empty(t, errortypes.FatalOnly(errs))
	byBidder := make(map[string]*openrtb2.BidRequest)
	for _, br := range bidderRequests {
		byBidder[string(br.BidderName)] = br.BidRequest
	}

	assert.Equal(t, []string{"51degrees.com", "id5-sync.com"}, eidSources(byBidder["appnexus"]))
	assert.Equal(t, []string{"id5-sync.com"}, eidSources(byBidder["rubicon"]))
}

// marshalingBidder is an adapter that sends the request it is given as its
// body, as most OpenRTB adapters do.
type marshalingBidder struct{ uri string }

func (b *marshalingBidder) MakeRequests(request *openrtb2.BidRequest, _ *adapters.ExtraRequestInfo) ([]*adapters.RequestData, []error) {
	body, err := jsonutil.Marshal(request)
	if err != nil {
		return nil, []error{err}
	}
	return []*adapters.RequestData{{Method: http.MethodPost, Uri: b.uri, Body: body, Headers: http.Header{}}}, nil
}

func (b *marshalingBidder) MakeBids(*openrtb2.BidRequest, *adapters.RequestData, *adapters.ResponseData) (*adapters.BidderResponse, []error) {
	return nil, nil
}

// A receiver that adds a labeled element to data it shares with other
// receivers, after the requests are built, can't leak the element to a
// receiver that isn't paired for it. The last check, on the bytes each
// adapter is about to send, leaves the element out.
func TestTDLElementAddedMidHandOffDoesNotLeak(t *testing.T) {
	var mu sync.Mutex
	sent := make(map[string][]byte)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent[r.URL.Path] = body
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	req := tdlTestRequest(false)
	_, bidderRequests, errs := tdlTestSplit(t, tdlStubPairs{tdlTestDomain("appnexus"): true}, req)
	require.Empty(t, errortypes.FatalOnly(errs))
	byBidder := make(map[string]BidderRequest)
	for _, br := range bidderRequests {
		byBidder[string(br.BidderName)] = br
	}

	// The paired bidder's code adds a labeled element to the site, which it
	// shares with every other bidder's request.
	paired := byBidder["appnexus"]
	paired.BidRequest.Site.Content = &openrtb2.Content{
		Data: []openrtb2.Data{{ID: "labeled", Ext: json.RawMessage(`{"tdl":["` + tdlTestTDL + `"]}`)}},
	}
	require.Same(t, paired.BidRequest.Site, byBidder["rubicon"].BidRequest.Site, "the site is shared")

	rates := currency.NewRateConverter(&http.Client{}, time.Duration(1), "", time.Duration(0)).Rates()
	for _, bidder := range []string{"appnexus", "rubicon"} {
		adapter := AdaptBidder(&marshalingBidder{uri: server.URL + "/" + bidder}, server.Client(), &config.Configuration{},
			&metricsConfig.NilMetricsEngine{}, openrtb_ext.BidderName(bidder), nil, "")
		_, _, errs := adapter.requestBid(context.Background(), byBidder[bidder], rates, &adapters.ExtraRequestInfo{},
			&adscert.NilSigner{}, bidRequestOptions{}, openrtb_ext.ExtAlternateBidderCodes{}, &hookexecution.EmptyHookExecutor{}, nil)
		assert.Empty(t, errortypes.FatalOnly(errs), bidder)
	}

	assert.Contains(t, string(sent["/appnexus"]), `"id":"labeled"`, "the paired bidder gets the element")
	require.Contains(t, sent, "/rubicon")
	assert.NotContains(t, string(sent["/rubicon"]), `"id":"labeled"`, "the unpaired bidder doesn't")
	assert.NotContains(t, string(sent["/rubicon"]), tdlTestTDL)
}

func TestTDLAccountWithholding(t *testing.T) {
	testCases := []struct {
		name           string
		deny           []config.AccountTDLDeny
		expectAppnexus []string
		expectRubicon  []string
	}{
		{
			name:           "none",
			expectAppnexus: []string{"51degrees.com", "id5-sync.com"},
			expectRubicon:  []string{"id5-sync.com"},
		},
		{
			name:           "withheld-from-the-paired-bidder",
			deny:           []config.AccountTDLDeny{{TDL: tdlTestTDL, Receivers: []string{tdlTestDomain("appnexus")}}},
			expectAppnexus: []string{"id5-sync.com"},
			expectRubicon:  []string{"id5-sync.com"},
		},
		{
			name:           "withheld-from-every-receiver",
			deny:           []config.AccountTDLDeny{{TDL: tdlTestTDL}},
			expectAppnexus: []string{"id5-sync.com"},
			expectRubicon:  []string{"id5-sync.com"},
		},
		{
			name:           "withholding-names-an-unpaired-bidder",
			deny:           []config.AccountTDLDeny{{TDL: tdlTestTDL, Receivers: []string{tdlTestDomain("rubicon")}}},
			expectAppnexus: []string{"51degrees.com", "id5-sync.com"},
			expectRubicon:  []string{"id5-sync.com"},
		},
		{
			name:           "another-tdl",
			deny:           []config.AccountTDLDeny{{TDL: "https://ex.io/other.txt"}},
			expectAppnexus: []string{"51degrees.com", "id5-sync.com"},
			expectRubicon:  []string{"id5-sync.com"},
		},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			auctionReq := AuctionRequest{
				BidRequestWrapper: &openrtb_ext.RequestWrapper{BidRequest: tdlTestRequest(true)},
				UserSyncs:         &emptyUsersync{},
				TCF2Config:        gdpr.NewTCF2Config(config.TCF2{}, config.AccountGDPR{}),
				Account:           config.Account{Privacy: config.AccountPrivacy{TDL: config.AccountTDL{Deny: test.deny}}},
			}
			bidderRequests, _, errs := tdlTestSplitter(tdlStubPairs{tdlTestDomain("appnexus"): true}).cleanOpenRTBRequests(context.Background(), auctionReq, nil, map[string]float64{})
			require.Empty(t, errortypes.FatalOnly(errs))
			byBidder := make(map[string]*openrtb2.BidRequest)
			for _, br := range bidderRequests {
				byBidder[string(br.BidderName)] = br.BidRequest
			}
			assert.Equal(t, test.expectAppnexus, eidSources(byBidder["appnexus"]))
			assert.Equal(t, test.expectRubicon, eidSources(byBidder["rubicon"]))
		})
	}
}

// The request body holds no label, and a label added after it was parsed,
// as a processed auction hook's mutation can add one, is still seen at the
// hand-off. A byte search of the body before parsing would miss it, so the
// rule scans the request it hands out.
func TestTDLLabelAddedAfterParsingIsSeen(t *testing.T) {
	body, err := jsonutil.Marshal(tdlTestRequest(false))
	require.NoError(t, err)
	require.NotContains(t, string(body), `"tdl"`)

	var req openrtb2.BidRequest
	require.NoError(t, jsonutil.UnmarshalValid(body, &req))
	req.User.EIDs = append(req.User.EIDs, openrtb2.EID{
		Source: "added.example", UIDs: []openrtb2.UID{{ID: "z"}},
		Ext: json.RawMessage(`{"tdl":["` + tdlTestTDL + `"]}`),
	})

	byBidder, _, errs := tdlTestSplit(t, tdlStubPairs{tdlTestDomain("appnexus"): true}, &req)
	require.Empty(t, errortypes.FatalOnly(errs))
	assert.Contains(t, eidSources(byBidder["appnexus"]), "added.example")
	assert.NotContains(t, eidSources(byBidder["rubicon"]), "added.example")
}

// labelingNotifier is a timeout bidder whose notification body holds a
// labeled element, as one built from data the adapter kept could.
type labelingNotifier struct{ uri string }

func (b *labelingNotifier) MakeRequests(*openrtb2.BidRequest, *adapters.ExtraRequestInfo) ([]*adapters.RequestData, []error) {
	return nil, nil
}

func (b *labelingNotifier) MakeBids(*openrtb2.BidRequest, *adapters.RequestData, *adapters.ResponseData) (*adapters.BidderResponse, []error) {
	return nil, nil
}

func (b *labelingNotifier) MakeTimeoutNotification(*adapters.RequestData) (*adapters.RequestData, error) {
	return &adapters.RequestData{Method: http.MethodPost, Uri: b.uri, Headers: http.Header{},
		Body: []byte(`{"id":"req","user":{"eids":[{"source":"51degrees.com","ext":{"tdl":["` + tdlTestTDL + `"]}},{"source":"id5-sync.com"}]}}`)}, nil
}

func TestTDLTimeoutNotification(t *testing.T) {
	bodies := make(chan []byte, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- body
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	h := tdl.NewHandOff(tdlStubPairs{tdlTestDomain("appnexus"): true}, tdlTestPublisher)
	notifier := &labelingNotifier{uri: server.URL}
	bidder := &BidderAdapter{Bidder: notifier, Client: server.Client(), me: &metricsConfig.NilMetricsEngine{}}

	bidder.doTimeoutNotification(notifier, &adapters.RequestData{Headers: http.Header{}}, h.Receiver(tdlTestDomain("appnexus")), nil)
	paired := <-bodies
	assert.Contains(t, string(paired), "51degrees.com", "the paired bidder's notification keeps the element")

	bidder.doTimeoutNotification(notifier, &adapters.RequestData{Headers: http.Header{}}, h.Receiver(tdlTestDomain("rubicon")), nil)
	unpaired := <-bodies
	assert.NotContains(t, string(unpaired), "51degrees.com", "the unpaired bidder's notification leaves it out")
	assert.NotContains(t, string(unpaired), tdlTestTDL)
	assert.Contains(t, string(unpaired), "id5-sync.com")

	// A timed-out call passes the bidder's receiver on to its notification.
	ctx, cancel := context.WithDeadline(withTDLReceiver(context.Background(), h.Receiver(tdlTestDomain("rubicon"))), time.Now())
	defer cancel()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
	}))
	defer slow.Close()
	bidder.doRequestImpl(ctx, &adapters.RequestData{Method: http.MethodPost, Uri: slow.URL, Headers: http.Header{}}, func(string, ...any) {}, time.Now(), nil)
	select {
	case body := <-bodies:
		assert.NotContains(t, string(body), "51degrees.com")
	case <-time.After(2 * time.Second):
		t.Fatal("no timeout notification sent")
	}
}

func TestTDLDebugLogPutInPrebidCache(t *testing.T) {
	labeled := `{"id":"req","user":{"eids":[{"source":"51degrees.com","ext":{"tdl":["` + tdlTestTDL + `"]}},{"source":"id5-sync.com"}]}}`
	testCases := []struct {
		name             string
		request          string
		response         string
		expectedContains []string
		expectedMissing  []string
	}{
		{
			name:             "labeled-request-and-response",
			request:          labeled,
			response:         `{"debug":{"resolvedrequest":` + labeled + `}}`,
			expectedContains: []string{"id5-sync.com"},
			expectedMissing:  []string{"51degrees.com", tdlTestTDL},
		},
		{
			name:             "nothing-labeled",
			request:          `{"id":"req","user":{"eids":[{"source":"51degrees.com"}]}}`,
			response:         `{"debug":{}}`,
			expectedContains: []string{"51degrees.com"},
		},
		{
			name:             "not-json-that-may-hold-a-label",
			request:          `id=req&"tdl"=x`,
			expectedContains: []string{debugLogWithheld},
			expectedMissing:  []string{`"tdl"=x`},
		},
		{
			name:             "request-itself-labeled",
			request:          `{"id":"req","ext":{"tdl":["` + tdlTestTDL + `"]}}`,
			expectedContains: []string{debugLogWithheld},
			expectedMissing:  []string{tdlTestTDL},
		},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			cache := &mockCache{}
			debugLog := DebugLog{Enabled: true, DebugEnabledOrOverridden: true, CacheType: prebid_cache_client.TypeXML,
				Data: DebugData{Request: test.request, Response: test.response}}
			require.NoError(t, debugLog.PutDebugLogError(cache, 100, []error{errors.New("an error")}))
			require.Len(t, cache.items, 1)
			put := string(cache.items[0].Data)
			for _, s := range test.expectedContains {
				assert.Contains(t, put, strings.ReplaceAll(strings.ReplaceAll(s, `"`, `\"`), "&", `&`))
			}
			for _, s := range test.expectedMissing {
				assert.NotContains(t, put, s)
				assert.NotContains(t, put, strings.ReplaceAll(s, `"`, `\"`))
			}
		})
	}
}
