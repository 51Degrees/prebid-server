package tdl

import (
	"encoding/json"
	"testing"

	"github.com/prebid/openrtb/v20/openrtb2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	tdlA       = "https://ex.io/a.txt"
	tdlB       = "https://ex.io/b.txt"
	publisher  = "publisher.example"
	pairedSSP  = "ssp.example"
	otherSSP   = "other.example"
	anotherSSP = "another.example"
)

// stubPairs pairs each listed receiver with the publisher for a TDL.
type stubPairs map[string][]string

func (s stubPairs) Paired(tdl, receiverDomain, publisherDomain string) bool {
	if publisherDomain != publisher {
		return false
	}
	for _, r := range s[tdl] {
		if r == receiverDomain {
			return true
		}
	}
	return false
}

func labeledRequest() *openrtb2.BidRequest {
	return &openrtb2.BidRequest{
		ID: "req",
		Imp: []openrtb2.Imp{
			{ID: "imp1", Banner: &openrtb2.Banner{W: ptr(int64(300)), H: ptr(int64(250))}},
		},
		Site: &openrtb2.Site{
			Page:      "https://www.publisher.example/a",
			Publisher: &openrtb2.Publisher{Domain: publisher},
		},
		Device: &openrtb2.Device{UA: "ua"},
		User: &openrtb2.User{
			EIDs: []openrtb2.EID{
				{Source: "51degrees.com", UIDs: []openrtb2.UID{{ID: "x"}},
					Ext: json.RawMessage(`{"tdl":["` + tdlA + `"]}`)},
				{Source: "id5-sync.com", UIDs: []openrtb2.UID{{ID: "y"}}},
			},
		},
	}
}

func ptr[T any](v T) *T { return &v }

func newHandOff(t *testing.T, pairs Pairs, req *openrtb2.BidRequest) *HandOff {
	t.Helper()
	h := NewHandOff(pairs, PublisherDomain(req))
	_, err := h.Scan(req)
	require.NoError(t, err)
	return h
}

func TestNothingLabeledIsNotCopied(t *testing.T) {
	req := labeledRequest()
	req.User.EIDs[0].Ext = nil
	h := NewHandOff(stubPairs{}, publisher)

	labeled, err := h.Scan(req)
	require.NoError(t, err)
	assert.False(t, labeled)
	assert.False(t, h.Labeled())

	for _, domain := range []string{pairedSSP, otherSSP, ""} {
		got, err := Version(h.Receiver(domain), req)
		require.NoError(t, err)
		assert.Same(t, req, got, domain)
	}
	assert.Equal(t, 0, h.Copies())
}

func TestPairedGetsElementUnpairedDoesNot(t *testing.T) {
	req := labeledRequest()
	h := newHandOff(t, stubPairs{tdlA: {pairedSSP}}, req)
	require.True(t, h.Labeled())

	paired, err := Version(h.Receiver(pairedSSP), req)
	require.NoError(t, err)
	assert.Same(t, req, paired, "a receiver paired for every label gets the data itself")

	unpaired, err := Version(h.Receiver(otherSSP), req)
	require.NoError(t, err)
	require.Len(t, unpaired.User.EIDs, 1)
	assert.Equal(t, "id5-sync.com", unpaired.User.EIDs[0].Source)

	assert.Len(t, req.User.EIDs, 2, "the data itself is unchanged")
	assert.Same(t, req.Site, unpaired.Site, "containers with nothing left out are shared")
	assert.Same(t, req.Device, unpaired.Device)
	assert.Equal(t, &req.Imp[0], &unpaired.Imp[0], "the imp slice is shared")
}

func TestUnpairedReceiversShareOneVersion(t *testing.T) {
	req := labeledRequest()
	h := newHandOff(t, stubPairs{}, req)

	first, err := Version(h.Receiver(otherSSP), req)
	require.NoError(t, err)
	second, err := Version(h.Receiver(anotherSSP), req)
	require.NoError(t, err)
	none, err := Version(h.Receiver(""), req)
	require.NoError(t, err)

	assert.Same(t, first, second)
	assert.Same(t, first, none)
	assert.Equal(t, h.Receiver(otherSSP).Group(), h.Receiver(anotherSSP).Group())
	assert.Equal(t, 3, h.Copies(), "the request, the user and the eids slice, once")
}

func TestOnePairedReceiverMakesTwoVersions(t *testing.T) {
	req := labeledRequest()
	h := newHandOff(t, stubPairs{tdlA: {pairedSSP}}, req)

	receivers := []string{pairedSSP, otherSSP, anotherSSP, "b4.example", "b5.example",
		"b6.example", "b7.example", "b8.example"}
	versions := make(map[*openrtb2.BidRequest]int)
	groups := make(map[any]int)
	for _, domain := range receivers {
		r := h.Receiver(domain)
		v, err := Version(r, req)
		require.NoError(t, err)
		versions[v]++
		groups[r.Group()]++
	}

	assert.Len(t, versions, 2)
	assert.Equal(t, 1, versions[req], "the paired receiver gets the data itself")
	assert.Len(t, groups, 2)
	assert.Equal(t, 3, h.Copies(), "one stripped version, built once")
}

func TestEveryTDLMustBePaired(t *testing.T) {
	req := labeledRequest()
	req.User.EIDs[0].Ext = json.RawMessage(`{"tdl":["` + tdlB + `","` + tdlA + `"]}`)

	onlyA := newHandOff(t, stubPairs{tdlA: {pairedSSP}}, req)
	got, err := Version(onlyA.Receiver(pairedSSP), req)
	require.NoError(t, err)
	assert.Len(t, got.User.EIDs, 1)

	both := newHandOff(t, stubPairs{tdlA: {pairedSSP}, tdlB: {pairedSSP}}, req)
	got, err = Version(both.Receiver(pairedSSP), req)
	require.NoError(t, err)
	assert.Same(t, req, got)
}

func TestLabelsInsideExt(t *testing.T) {
	testCases := []struct {
		name        string
		userExt     string
		expectedExt string
	}{
		{
			name:        "object-level-tdl",
			userExt:     `{"data":{"seg":{"tdl":["` + tdlA + `"],"id":"1"},"keep":1}}`,
			expectedExt: `{"data":{"keep":1}}`,
		},
		{
			name:        "ext-tdl",
			userExt:     `{"eids":[{"source":"a","ext":{"tdl":"` + tdlA + `"}},{"source":"b"}]}`,
			expectedExt: `{"eids":[{"source":"b"}]}`,
		},
		{
			name:        "escaped-key",
			userExt:     `{"data":{"seg":{"tdl":["` + tdlA + `"]},"keep":1}}`,
			expectedExt: `{"data":{"keep":1}}`,
		},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			req := labeledRequest()
			req.User.EIDs[0].Ext = nil
			req.User.Ext = json.RawMessage(test.userExt)
			h := newHandOff(t, stubPairs{tdlA: {pairedSSP}}, req)

			paired, err := Version(h.Receiver(pairedSSP), req)
			require.NoError(t, err)
			assert.Same(t, req, paired)

			unpaired, err := Version(h.Receiver(otherSSP), req)
			require.NoError(t, err)
			assert.JSONEq(t, test.expectedExt, string(unpaired.User.Ext))
			assert.JSONEq(t, test.userExt, string(req.User.Ext))
		})
	}
}

func TestLabeledElementIsLeftOutWithEverythingItHolds(t *testing.T) {
	req := labeledRequest()
	req.User.EIDs[0].Ext = nil
	req.Site.Ext = json.RawMessage(`{"tdl":["` + tdlA + `"]}`)
	h := newHandOff(t, stubPairs{}, req)

	got, err := Version(h.Receiver(otherSSP), req)
	require.NoError(t, err)
	assert.Nil(t, got.Site)
	assert.Same(t, req.User, got.User)
}

func TestLabeledRequestIsWithheld(t *testing.T) {
	req := labeledRequest()
	req.Ext = json.RawMessage(`{"tdl":["` + tdlA + `"]}`)
	h := newHandOff(t, stubPairs{tdlA: {pairedSSP}}, req)

	got, err := Version(h.Receiver(otherSSP), req)
	assert.ErrorIs(t, err, ErrWithheld)
	assert.Nil(t, got)

	got, err = Version(h.Receiver(pairedSSP), req)
	require.NoError(t, err)
	assert.Same(t, req, got)
}

func TestNoPairsOrNoPublisherPairsNobody(t *testing.T) {
	req := labeledRequest()
	for name, h := range map[string]*HandOff{
		"nil-pairs":    NewHandOff(nil, publisher),
		"no-publisher": NewHandOff(stubPairs{tdlA: {pairedSSP}}, ""),
	} {
		_, err := h.Scan(req)
		require.NoError(t, err)
		got, err := Version(h.Receiver(pairedSSP), req)
		require.NoError(t, err)
		assert.Len(t, got.User.EIDs, 1, name)
	}
}

func TestInvalidExtThatMayHoldLabelIsAnError(t *testing.T) {
	req := labeledRequest()
	req.User.EIDs[0].Ext = json.RawMessage(`{"tdl":[`)
	h := NewHandOff(stubPairs{}, publisher)
	_, err := h.Scan(req)
	assert.Error(t, err)
}

func TestBody(t *testing.T) {
	h := NewHandOff(stubPairs{tdlA: {pairedSSP}}, publisher)
	body := []byte(`{"id":"req","user":{"eids":[{"source":"a","ext":{"tdl":["` + tdlA + `"]}},{"source":"b"}]}}`)

	got, err := h.Receiver(pairedSSP).Body(body)
	require.NoError(t, err)
	assert.Equal(t, body, got)

	got, err = h.Receiver(otherSSP).Body(body)
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"req","user":{"eids":[{"source":"b"}]}}`, string(got))

	plain := []byte(`{"id":"req"}`)
	got, err = h.Receiver(otherSSP).Body(plain)
	require.NoError(t, err)
	assert.Equal(t, plain, got)

	_, err = h.Receiver(otherSSP).Body([]byte(`{"tdl":["` + tdlA + `"],"id":"req"}`))
	assert.ErrorIs(t, err, ErrWithheld)

	_, err = h.Receiver(otherSSP).Body([]byte(`id=req&"tdl"=x`))
	assert.Error(t, err)
}

func TestPublisherDomain(t *testing.T) {
	testCases := []struct {
		name     string
		req      *openrtb2.BidRequest
		expected string
	}{
		{name: "nil", req: nil, expected: ""},
		{
			name:     "site-publisher-domain",
			req:      &openrtb2.BidRequest{Site: &openrtb2.Site{Domain: "www.news.example", Publisher: &openrtb2.Publisher{Domain: "publisher.example"}}},
			expected: "publisher.example",
		},
		{
			name:     "site-domain",
			req:      &openrtb2.BidRequest{Site: &openrtb2.Site{Domain: "www.news.example.co.uk"}},
			expected: "example.co.uk",
		},
		{
			name:     "site-page",
			req:      &openrtb2.BidRequest{Site: &openrtb2.Site{Page: "https://www.news.example:8443/a"}},
			expected: "news.example",
		},
		{
			name:     "app-publisher-domain",
			req:      &openrtb2.BidRequest{App: &openrtb2.App{Domain: "app.example", Publisher: &openrtb2.Publisher{Domain: "publisher.example"}}},
			expected: "publisher.example",
		},
		{
			name:     "app-domain",
			req:      &openrtb2.BidRequest{App: &openrtb2.App{Domain: "app.example"}},
			expected: "app.example",
		},
		{
			name:     "dooh-domain",
			req:      &openrtb2.BidRequest{DOOH: &openrtb2.DOOH{Domain: "screens.example"}},
			expected: "screens.example",
		},
		{name: "none", req: &openrtb2.BidRequest{}, expected: ""},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.expected, PublisherDomain(test.req))
		})
	}
}

func TestWithholdOnlyNarrows(t *testing.T) {
	testCases := []struct {
		name          string
		pairs         stubPairs
		tdl           string
		receivers     []string
		expectLabeled bool
	}{
		{name: "paired-not-withheld", pairs: stubPairs{tdlA: {pairedSSP}}, tdl: tdlB, expectLabeled: true},
		{name: "paired-withheld-from-receiver", pairs: stubPairs{tdlA: {pairedSSP}}, tdl: tdlA, receivers: []string{pairedSSP}},
		{name: "paired-withheld-from-every-receiver", pairs: stubPairs{tdlA: {pairedSSP}}, tdl: tdlA},
		{name: "paired-withheld-from-another-receiver", pairs: stubPairs{tdlA: {pairedSSP}}, tdl: tdlA, receivers: []string{otherSSP}, expectLabeled: true},
		{name: "host-written-in-upper-case", pairs: stubPairs{tdlA: {pairedSSP}}, tdl: "HTTPS://EX.IO/a.txt", receivers: []string{"SSP.Example"}},
		{name: "unpaired-stays-unpaired", pairs: stubPairs{}, tdl: tdlA, receivers: []string{otherSSP}},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			req := labeledRequest()
			h := NewHandOff(test.pairs, PublisherDomain(req))
			h.Withhold(test.tdl, test.receivers)
			_, err := h.Scan(req)
			require.NoError(t, err)

			got, err := Version(h.Receiver(pairedSSP), req)
			require.NoError(t, err)
			assert.Equal(t, test.expectLabeled, len(got.User.EIDs) == 2)

			body := []byte(`{"user":{"eids":[{"source":"a","ext":{"tdl":["` + tdlA + `"]}}]}}`)
			out, err := h.Receiver(pairedSSP).Body(body)
			require.NoError(t, err)
			assert.Equal(t, test.expectLabeled, string(out) == string(body), "the last check withholds the same")

			unpaired, err := Version(h.Receiver(otherSSP), req)
			require.NoError(t, err)
			assert.Len(t, unpaired.User.EIDs, 1, "withholding never widens")
		})
	}
}
