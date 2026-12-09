package hookexecution

import (
	"context"
	"encoding/json"
	"strings"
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
	assert.Len(t, seen["paired"].User.EIDs, 2, "the paired module gets every element")
	for _, module := range []string{"unpaired1", "unpaired2", "nodomain"} {
		require.Len(t, seen[module].User.EIDs, 1, module)
		assert.Equal(t, "id5-sync.com", seen[module].User.EIDs[0].Source, module)
	}
	assert.Len(t, rw.User.EIDs, 2, "the request itself is unchanged")

	// The modules get different versions, so each gets its own full copy.
	assert.NotSame(t, rw, seen["paired"])
	assert.NotSame(t, seen["unpaired1"], seen["unpaired2"])
	assert.NotSame(t, seen["unpaired1"].User, seen["unpaired2"].User)

	// Where every module gets the same version nothing is copied.
	unpairedOnly := runProcessedAuctionGroup(t, hookTestSettings(), rw, "unpaired1", "unpaired2", "nodomain")
	assert.Same(t, unpairedOnly["unpaired1"], unpairedOnly["unpaired2"], "unpaired modules share one version")
	assert.Same(t, unpairedOnly["unpaired1"], unpairedOnly["nodomain"], "a module with no domain is unpaired")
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

// writingHook writes a labeled element into its payload in place, which
// the hook contract doesn't allow, and readingHook reads its own payload
// after that write.
type writingHook struct{ written chan struct{} }

func (h writingHook) HandleProcessedAuctionHook(_ context.Context, _ hookstage.ModuleInvocationContext, p hookstage.ProcessedAuctionRequestPayload) (hookstage.HookResult[hookstage.ProcessedAuctionRequestPayload], error) {
	p.Request.Site.Content = &openrtb2.Content{Data: []openrtb2.Data{{ID: "written", Ext: json.RawMessage(`{"tdl":["` + hookTestTDL + `"]}`)}}}
	close(h.written)
	return hookstage.HookResult[hookstage.ProcessedAuctionRequestPayload]{}, nil
}

type readingHook struct {
	written chan struct{}
	seen    **openrtb2.Content
}

func (h readingHook) HandleProcessedAuctionHook(_ context.Context, _ hookstage.ModuleInvocationContext, p hookstage.ProcessedAuctionRequestPayload) (hookstage.HookResult[hookstage.ProcessedAuctionRequestPayload], error) {
	<-h.written
	*h.seen = p.Request.Site.Content
	return hookstage.HookResult[hookstage.ProcessedAuctionRequestPayload]{}, nil
}

func TestTDLHooksInPlaceWriteNotSeenByUnpairedModule(t *testing.T) {
	rw := &openrtb_ext.RequestWrapper{BidRequest: hookTestRequest(true)}
	written := make(chan struct{})
	var seen *openrtb2.Content
	group := hooks.Group[hookstage.ProcessedAuctionRequest]{Timeout: time.Second, Hooks: []hooks.HookWrapper[hookstage.ProcessedAuctionRequest]{
		{Module: "vendor.paired", Code: "w", Hook: writingHook{written: written}},
		{Module: "vendor.unpaired1", Code: "r", Hook: readingHook{written: written, seen: &seen}},
	}}
	handler := func(ctx context.Context, mCtx hookstage.ModuleInvocationContext, hook hookstage.ProcessedAuctionRequest, p hookstage.ProcessedAuctionRequestPayload) (hookstage.HookResult[hookstage.ProcessedAuctionRequestPayload], error) {
		return hook.HandleProcessedAuctionHook(ctx, mCtx, p)
	}
	execCtx := executionContext{tdl: hookTestSettings(), moduleContexts: &moduleContexts{ctxs: map[string]*hookstage.ModuleContext{}}}
	executeGroup(execCtx, group, hookstage.ProcessedAuctionRequestPayload{Request: rw}, handler, &metricsConfig.NilMetricsEngine{})

	assert.Nil(t, seen, "the unpaired module doesn't see the paired module's write")
	assert.Nil(t, rw.Site.Content, "an in-place write to a copy doesn't reach the request")
}

// mutatingHook returns mutations that record what they read and change the
// payload.
type mutatingHook struct {
	read   *[]string
	mutate func(rw *openrtb_ext.RequestWrapper)
}

func (h mutatingHook) HandleProcessedAuctionHook(_ context.Context, _ hookstage.ModuleInvocationContext, _ hookstage.ProcessedAuctionRequestPayload) (hookstage.HookResult[hookstage.ProcessedAuctionRequestPayload], error) {
	result := hookstage.HookResult[hookstage.ProcessedAuctionRequestPayload]{}
	result.ChangeSet.AddMutation(func(p hookstage.ProcessedAuctionRequestPayload) (hookstage.ProcessedAuctionRequestPayload, error) {
		for _, eid := range p.Request.User.EIDs {
			*h.read = append(*h.read, eid.Source)
		}
		h.mutate(p.Request)
		return p, nil
	}, hookstage.MutationUpdate, "bidrequest", "user")
	return result, nil
}

func TestTDLHooksMutationsRunOnTheModulesVersion(t *testing.T) {
	testCases := []struct {
		name            string
		mutate          func(rw *openrtb_ext.RequestWrapper)
		expectedSources []string
		expectedPage    string
		expectWarning   bool
	}{
		{
			name:            "plain-change",
			mutate:          func(rw *openrtb_ext.RequestWrapper) { rw.Site.Page = "changed" },
			expectedSources: []string{"51degrees.com", "id5-sync.com"},
			expectedPage:    "changed",
		},
		{
			name: "change-beside-a-left-out-element",
			mutate: func(rw *openrtb_ext.RequestWrapper) {
				rw.User.EIDs = append(rw.User.EIDs, openrtb2.EID{Source: "new.example", UIDs: []openrtb2.UID{{ID: "z"}}})
			},
			expectedSources: []string{"51degrees.com", "id5-sync.com", "new.example"},
		},
		{
			name:            "deletion",
			mutate:          func(rw *openrtb_ext.RequestWrapper) { rw.User.EIDs = nil },
			expectedSources: []string{"51degrees.com"},
		},
		{
			name:            "container-holding-a-left-out-element-replaced",
			mutate:          func(rw *openrtb_ext.RequestWrapper) { rw.User = nil },
			expectedSources: []string{"51degrees.com"},
			expectWarning:   true,
		},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			rw := &openrtb_ext.RequestWrapper{BidRequest: hookTestRequest(true)}
			var read []string
			group := hooks.Group[hookstage.ProcessedAuctionRequest]{Timeout: time.Second, Hooks: []hooks.HookWrapper[hookstage.ProcessedAuctionRequest]{
				{Module: "vendor.unpaired1", Code: "m", Hook: mutatingHook{read: &read, mutate: test.mutate}},
			}}
			handler := func(ctx context.Context, mCtx hookstage.ModuleInvocationContext, hook hookstage.ProcessedAuctionRequest, p hookstage.ProcessedAuctionRequestPayload) (hookstage.HookResult[hookstage.ProcessedAuctionRequestPayload], error) {
				return hook.HandleProcessedAuctionHook(ctx, mCtx, p)
			}
			execCtx := executionContext{tdl: hookTestSettings(), moduleContexts: &moduleContexts{ctxs: map[string]*hookstage.ModuleContext{}}}
			outcome, payload, _, reject := executeGroup(execCtx, group, hookstage.ProcessedAuctionRequestPayload{Request: rw}, handler, &metricsConfig.NilMetricsEngine{})
			require.Nil(t, reject)

			assert.Equal(t, []string{"id5-sync.com"}, read, "the mutation reads only the module's version")
			require.NotNil(t, payload.Request.User)
			var sources []string
			for _, eid := range payload.Request.User.EIDs {
				sources = append(sources, eid.Source)
			}
			assert.Equal(t, test.expectedSources, sources)
			if test.expectedPage != "" {
				assert.Equal(t, test.expectedPage, payload.Request.Site.Page)
			}
			assert.Same(t, rw, payload.Request, "the wrapper is changed in place")

			require.Len(t, outcome.InvocationResults, 1)
			warned := false
			for _, w := range outcome.InvocationResults[0].Warnings {
				if strings.Contains(w, "TDL") {
					warned = true
				}
			}
			assert.Equal(t, test.expectWarning, warned)
		})
	}
}

func TestTDLHooksPairedModuleMutationsApplyAsBefore(t *testing.T) {
	rw := &openrtb_ext.RequestWrapper{BidRequest: hookTestRequest(true)}
	var read []string
	group := hooks.Group[hookstage.ProcessedAuctionRequest]{Timeout: time.Second, Hooks: []hooks.HookWrapper[hookstage.ProcessedAuctionRequest]{
		{Module: "vendor.paired", Code: "m", Hook: mutatingHook{read: &read, mutate: func(rw *openrtb_ext.RequestWrapper) { rw.User.EIDs = nil }}},
	}}
	handler := func(ctx context.Context, mCtx hookstage.ModuleInvocationContext, hook hookstage.ProcessedAuctionRequest, p hookstage.ProcessedAuctionRequestPayload) (hookstage.HookResult[hookstage.ProcessedAuctionRequestPayload], error) {
		return hook.HandleProcessedAuctionHook(ctx, mCtx, p)
	}
	execCtx := executionContext{tdl: hookTestSettings(), moduleContexts: &moduleContexts{ctxs: map[string]*hookstage.ModuleContext{}}}
	_, payload, _, _ := executeGroup(execCtx, group, hookstage.ProcessedAuctionRequestPayload{Request: rw}, handler, &metricsConfig.NilMetricsEngine{})

	assert.Equal(t, []string{"51degrees.com", "id5-sync.com"}, read)
	assert.Empty(t, payload.Request.User.EIDs)
}
