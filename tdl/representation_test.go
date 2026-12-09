package tdl

import (
	"testing"

	"github.com/prebid/openrtb/v20/openrtb2"
	"github.com/prebid/prebid-server/v4/openrtb_ext"
	"github.com/prebid/prebid-server/v4/util/jsonutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The request is held as openrtb2 structs from the moment the auction
// endpoint unmarshals it. Only the ext of each object is kept as raw JSON, so
// a label in ext.tdl survives and a label in an object-level tdl field is
// dropped. These tests pin that behavior, which decides where the rule can
// read labels.
func TestLabelSurvivesUnmarshal(t *testing.T) {
	const body = `{
		"id": "req",
		"imp": [{"id": "imp1", "tdl": ["https://ex.io/a.txt"],
			"ext": {"tdl": ["https://ex.io/b.txt"]}}],
		"site": {"page": "https://publisher.example/",
			"tdl": ["https://ex.io/a.txt"],
			"ext": {"tdl": ["https://ex.io/b.txt"]}},
		"user": {"eids": [{"source": "51degrees.com",
			"uids": [{"id": "x"}],
			"tdl": ["https://ex.io/a.txt"],
			"ext": {"tdl": ["https://ex.io/b.txt"]}}]}
	}`

	var req openrtb2.BidRequest
	require.NoError(t, jsonutil.UnmarshalValid([]byte(body), &req))

	out, err := jsonutil.Marshal(&req)
	require.NoError(t, err)

	assert.NotContains(t, string(out), `"tdl":["https://ex.io/a.txt"]`,
		"an object-level tdl field has no openrtb2 field and is dropped")
	assert.JSONEq(t, `{"tdl":["https://ex.io/b.txt"]}`, string(req.Imp[0].Ext))
	assert.JSONEq(t, `{"tdl":["https://ex.io/b.txt"]}`, string(req.Site.Ext))
	assert.JSONEq(t, `{"tdl":["https://ex.io/b.txt"]}`, string(req.User.EIDs[0].Ext))
}

// The request wrapper reads some exts into typed objects and writes them
// back on RebuildRequest. An ext.tdl label must survive that round trip.
func TestLabelSurvivesRequestWrapperRebuild(t *testing.T) {
	label := []byte(`{"tdl":["https://ex.io/b.txt"],"data":{"k":"v"}}`)
	req := &openrtb2.BidRequest{
		ID:     "req",
		Ext:    []byte(`{"tdl":["https://ex.io/b.txt"],"prebid":{"debug":true}}`),
		Site:   &openrtb2.Site{Ext: label},
		User:   &openrtb2.User{Ext: []byte(`{"tdl":["https://ex.io/b.txt"],"consent":"c"}`)},
		Device: &openrtb2.Device{Ext: label},
		Regs:   &openrtb2.Regs{Ext: []byte(`{"tdl":["https://ex.io/b.txt"],"gdpr":1}`)},
		Source: &openrtb2.Source{Ext: label},
		App:    nil,
		Imp:    []openrtb2.Imp{{ID: "imp1", Ext: label}},
	}
	rw := &openrtb_ext.RequestWrapper{BidRequest: req}

	reqExt, err := rw.GetRequestExt()
	require.NoError(t, err)
	reqExt.SetPrebid(reqExt.GetPrebid())
	userExt, err := rw.GetUserExt()
	require.NoError(t, err)
	userExt.SetConsent(userExt.GetConsent())
	siteExt, err := rw.GetSiteExt()
	require.NoError(t, err)
	siteExt.SetAmp(siteExt.GetAmp())
	regsExt, err := rw.GetRegExt()
	require.NoError(t, err)
	regsExt.SetGDPR(regsExt.GetGDPR())
	deviceExt, err := rw.GetDeviceExt()
	require.NoError(t, err)
	deviceExt.SetPrebid(deviceExt.GetPrebid())
	sourceExt, err := rw.GetSourceExt()
	require.NoError(t, err)
	sourceExt.SetSChain(sourceExt.GetSChain())
	imps := rw.GetImp()
	impExt, err := imps[0].GetImpExt()
	require.NoError(t, err)
	impExt.SetTid("t")

	require.NoError(t, rw.RebuildRequest())

	for name, ext := range map[string][]byte{
		"request": rw.Ext,
		"site":    rw.Site.Ext,
		"user":    rw.User.Ext,
		"device":  rw.Device.Ext,
		"regs":    rw.Regs.Ext,
		"source":  rw.Source.Ext,
		"imp":     rw.Imp[0].Ext,
	} {
		assert.Contains(t, string(ext), `"tdl":["https://ex.io/b.txt"]`, name)
	}
}
