package hookexecution

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/prebid/openrtb/v20/openrtb2"
	"github.com/prebid/prebid-server/v4/config"
	"github.com/prebid/prebid-server/v4/hooks"
	"github.com/prebid/prebid-server/v4/hooks/hookstage"
	metricsConfig "github.com/prebid/prebid-server/v4/metrics/config"
	"github.com/prebid/prebid-server/v4/openrtb_ext"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	hookTestTDL       = "https://ex.io/a.txt"
	hookTestPublisher = "publisher.example"
)

type hookStubPairs map[string]bool

func (p hookStubPairs) Paired(tdl, receiverDomain, publisherDomain string) bool {
	return tdl == hookTestTDL && publisherDomain == hookTestPublisher && p[receiverDomain]
}

func hookTestSettings() *tdlSettings {
	return &tdlSettings{
		pairs: hookStubPairs{"paired.example": true},
		domains: map[string]string{
			"vendor.paired":    "paired.example",
			"vendor.unpaired1": "u1.example",
			"vendor.unpaired2": "u2.example",
		},
	}
}

func hookTestRequest(labeled bool) *openrtb2.BidRequest {
	ext := json.RawMessage(nil)
	if labeled {
		ext = json.RawMessage(`{"tdl":["` + hookTestTDL + `"]}`)
	}
	return &openrtb2.BidRequest{
		ID:   "req",
		Site: &openrtb2.Site{Publisher: &openrtb2.Publisher{Domain: hookTestPublisher}},
		User: &openrtb2.User{EIDs: []openrtb2.EID{
			{Source: "51degrees.com", UIDs: []openrtb2.UID{{ID: "x"}}, Ext: ext},
			{Source: "id5-sync.com", UIDs: []openrtb2.UID{{ID: "y"}}},
		}},
	}
}

// recordingHook keeps the request each module's processed auction hook gets.
type recordingHook struct {
	mu   *sync.Mutex
	seen map[string]*openrtb_ext.RequestWrapper
	name string
}

func (h recordingHook) HandleProcessedAuctionHook(_ context.Context, _ hookstage.ModuleInvocationContext, p hookstage.ProcessedAuctionRequestPayload) (hookstage.HookResult[hookstage.ProcessedAuctionRequestPayload], error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen[h.name] = p.Request
	return hookstage.HookResult[hookstage.ProcessedAuctionRequestPayload]{}, nil
}

func runProcessedAuctionGroup(t *testing.T, settings *tdlSettings, rw *openrtb_ext.RequestWrapper, modules ...string) map[string]*openrtb_ext.RequestWrapper {
	t.Helper()
	return runProcessedAuctionGroupForAccount(t, settings, nil, rw, modules...)
}

func runProcessedAuctionGroupForAccount(t *testing.T, settings *tdlSettings, account *config.Account, rw *openrtb_ext.RequestWrapper, modules ...string) map[string]*openrtb_ext.RequestWrapper {
	t.Helper()
	seen := make(map[string]*openrtb_ext.RequestWrapper)
	mu := &sync.Mutex{}
	group := hooks.Group[hookstage.ProcessedAuctionRequest]{Timeout: time.Second}
	for _, m := range modules {
		group.Hooks = append(group.Hooks, hooks.HookWrapper[hookstage.ProcessedAuctionRequest]{
			Module: "vendor." + m, Code: m, Hook: recordingHook{mu: mu, seen: seen, name: m},
		})
	}
	handler := func(ctx context.Context, mCtx hookstage.ModuleInvocationContext, hook hookstage.ProcessedAuctionRequest, p hookstage.ProcessedAuctionRequestPayload) (hookstage.HookResult[hookstage.ProcessedAuctionRequestPayload], error) {
		return hook.HandleProcessedAuctionHook(ctx, mCtx, p)
	}
	execCtx := executionContext{tdl: settings, account: account, moduleContexts: &moduleContexts{ctxs: map[string]*hookstage.ModuleContext{}}}
	_, _, _, reject := executeGroup(execCtx, group, hookstage.ProcessedAuctionRequestPayload{Request: rw}, handler, &metricsConfig.NilMetricsEngine{})
	require.Nil(t, reject)
	return seen
}

func TestTDLHooksPairedAndUnpaired(t *testing.T) {
	rw := &openrtb_ext.RequestWrapper{BidRequest: hookTestRequest(true)}
	seen := runProcessedAuctionGroup(t, hookTestSettings(), rw, "paired", "unpaired1", "unpaired2", "nodomain")

	require.Len(t, seen, 4)
	assert.Same(t, rw, seen["paired"], "the paired module gets the request itself")
	assert.Len(t, seen["unpaired1"].User.EIDs, 1)
	assert.Equal(t, "id5-sync.com", seen["unpaired1"].User.EIDs[0].Source)
	assert.Same(t, seen["unpaired1"], seen["unpaired2"], "unpaired modules share one version")
	assert.Same(t, seen["unpaired1"], seen["nodomain"], "a module with no domain is unpaired")
	assert.Len(t, rw.User.EIDs, 2, "the request itself is unchanged")
}

func TestTDLHooksNothingLabeled(t *testing.T) {
	rw := &openrtb_ext.RequestWrapper{BidRequest: hookTestRequest(false)}
	seen := runProcessedAuctionGroup(t, hookTestSettings(), rw, "paired", "unpaired1")
	for name, got := range seen {
		assert.Same(t, rw, got, name)
	}
}

func TestTDLHooksLabeledRequestIsNotHandedOut(t *testing.T) {
	req := hookTestRequest(false)
	req.Ext = json.RawMessage(`{"tdl":["` + hookTestTDL + `"]}`)
	rw := &openrtb_ext.RequestWrapper{BidRequest: req}
	seen := runProcessedAuctionGroup(t, hookTestSettings(), rw, "paired", "unpaired1")

	assert.Contains(t, seen, "paired")
	assert.NotContains(t, seen, "unpaired1", "the hook of a module that may get nothing isn't called")
}

func TestTDLHooksRawBodies(t *testing.T) {
	body := []byte(`{"id":"req","site":{"publisher":{"domain":"` + hookTestPublisher + `"}},` +
		`"user":{"eids":[{"source":"51degrees.com","tdl":["` + hookTestTDL + `"]},{"source":"id5-sync.com"}]}}`)
	settings := hookTestSettings()

	raw := newTDLPayloads(settings, nil, hookstage.RawAuctionRequestPayload(body))
	paired, ok := forModule(raw, "vendor.paired", hookstage.RawAuctionRequestPayload(body))
	require.True(t, ok)
	assert.Equal(t, body, []byte(paired))
	unpaired, ok := forModule(raw, "vendor.unpaired1", hookstage.RawAuctionRequestPayload(body))
	require.True(t, ok)
	assert.JSONEq(t, `{"id":"req","site":{"publisher":{"domain":"`+hookTestPublisher+`"}},"user":{"eids":[{"source":"id5-sync.com"}]}}`, string(unpaired))
	other, _ := forModule(raw, "vendor.unpaired2", hookstage.RawAuctionRequestPayload(body))
	assert.Same(t, &unpaired[0], &other[0], "unpaired modules share one version")

	entry := hookstage.EntrypointPayload{Body: body}
	versions := newTDLPayloads(settings, nil, entry)
	got, ok := forModule(versions, "vendor.unpaired1", entry)
	require.True(t, ok)
	assert.NotContains(t, string(got.Body), "51degrees.com")
	assert.Contains(t, string(entry.Body), "51degrees.com", "the body itself is unchanged")
}

func TestTDLHooksResponseStagesUnchanged(t *testing.T) {
	payload := hookstage.AuctionResponsePayload{BidResponse: &openrtb2.BidResponse{ID: "r"}}
	versions := newTDLPayloads(hookTestSettings(), nil, payload)
	got, ok := forModule(versions, "vendor.unpaired1", payload)
	assert.True(t, ok)
	assert.Same(t, payload.BidResponse, got.BidResponse)
}

func TestTDLHooksAccountWithholding(t *testing.T) {
	rw := &openrtb_ext.RequestWrapper{BidRequest: hookTestRequest(true)}
	account := &config.Account{Privacy: config.AccountPrivacy{TDL: config.AccountTDL{
		Deny: []config.AccountTDLDeny{{TDL: hookTestTDL}},
	}}}
	seen := runProcessedAuctionGroupForAccount(t, hookTestSettings(), account, rw, "paired", "unpaired1")

	assert.Len(t, seen["paired"].User.EIDs, 1)
	assert.Same(t, seen["paired"], seen["unpaired1"])
}
