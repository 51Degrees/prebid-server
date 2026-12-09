package router

import (
	"net/http"
	"sort"
	"time"

	"github.com/prebid/prebid-server/v4/config"
	tdlverify "github.com/prebid/prebid-server/v4/tdl/verify"
	"github.com/prebid/prebid-server/v4/util/task"
)

// startTDLVerify returns the reader of TDL Verify lists and the functions
// that stop it, in the order to call them. With the reader enabled, its
// first cycle runs before startTDLVerify returns and later cycles run in
// the background at the configured interval. With it disabled, the reader
// holds no pairs.
func startTDLVerify(cfg config.TDLVerify, client *http.Client, receiverDomains func() []string) (*tdlverify.Reader, []func()) {
	reader := tdlverify.NewReader(client, receiverDomains, time.Duration(cfg.NoHeadersLifetimeSeconds)*time.Second,
		tdlverify.WithLimits(cfg.MaxListBytes, cfg.MaxFetchesPerCycle))
	if !cfg.Enabled {
		return reader, []func(){reader.Stop}
	}
	refresh := task.NewTickerTask(time.Duration(cfg.RefreshIntervalSeconds)*time.Second, reader)
	refresh.Start()
	return reader, []func(){refresh.Stop, reader.Stop}
}

// receiverDomains returns, each once and in order, the primary
// organization domains of every receiver the host configures: the enabled
// bidders, the analytics modules and the hook modules. They are the
// receivers whose TDL Verify lists the reader reads.
func receiverDomains(cfg *config.Configuration) []string {
	seen := make(map[string]struct{})
	domains := make([]string, 0)
	add := func(domain string) {
		if domain == "" {
			return
		}
		if _, ok := seen[domain]; ok {
			return
		}
		seen[domain] = struct{}{}
		domains = append(domains, domain)
	}
	for _, info := range cfg.BidderInfos {
		if info.IsEnabled() {
			add(info.Domain)
		}
	}
	for _, domain := range cfg.Analytics.Domains() {
		add(domain)
	}
	for _, domain := range cfg.Hooks.Modules.Domains() {
		add(domain)
	}
	sort.Strings(domains)
	return domains
}
