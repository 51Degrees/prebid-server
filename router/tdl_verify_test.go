package router

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/prebid/prebid-server/v4/config"
	"github.com/stretchr/testify/assert"
)

func TestStartTDLVerify(t *testing.T) {
	tests := []struct {
		name              string
		cfg               config.TDLVerify
		expectedCycles    int64
		expectedStopCalls int
	}{
		{
			name:              "enabled-runs-first-cycle",
			cfg:               config.TDLVerify{Enabled: true, RefreshIntervalSeconds: 3600, NoHeadersLifetimeSeconds: 86400},
			expectedCycles:    1,
			expectedStopCalls: 2,
		},
		{
			name:              "disabled-reads-nothing",
			cfg:               config.TDLVerify{Enabled: false, RefreshIntervalSeconds: 3600, NoHeadersLifetimeSeconds: 86400},
			expectedCycles:    0,
			expectedStopCalls: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cycles atomic.Int64
			domains := func() []string {
				cycles.Add(1)
				return nil
			}
			reader, stops := startTDLVerify(tt.cfg, &http.Client{}, domains)

			assert.NotNil(t, reader)
			assert.Equal(t, tt.expectedCycles, cycles.Load())
			assert.Len(t, stops, tt.expectedStopCalls)
			assert.False(t, reader.Paired("https://ex.io/eu-ads-v1.txt", "ssp.example", "publisher.example"))
			for _, stop := range stops {
				stop()
			}
		})
	}
}

func TestReceiverDomains(t *testing.T) {
	cfg := &config.Configuration{
		BidderInfos: config.BidderInfos{
			"a":        {Domain: "b.example"},
			"b":        {Domain: "a.example"},
			"alias":    {Domain: "a.example"},
			"none":     {},
			"disabled": {Domain: "c.example", Disabled: true},
		},
		Analytics: config.Analytics{Agma: config.AgmaAnalytics{Domain: "agma.example"}},
		Hooks: config.Hooks{Modules: config.Modules{
			"vendor": {"module": map[string]interface{}{"enabled": true, "domain": "module.example"}},
		}},
	}
	assert.Equal(t, []string{"a.example", "agma.example", "b.example", "module.example"}, receiverDomains(cfg))
	assert.Empty(t, receiverDomains(&config.Configuration{}))
}
