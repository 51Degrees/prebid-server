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
	reader := tdlverify.NewReader(client, receiverDomains, time.Duration(cfg.NoHeadersLifetimeSeconds)*time.Second)
	if !cfg.Enabled {
		return reader, []func(){reader.Stop}
	}
	refresh := task.NewTickerTask(time.Duration(cfg.RefreshIntervalSeconds)*time.Second, reader)
	refresh.Start()
	return reader, []func(){refresh.Stop, reader.Stop}
}

// bidderDomains returns the primary organization domains that the enabled
// bidders' information names, each once and in order, which are the
// receivers whose TDL Verify lists the reader reads.
func bidderDomains(infos config.BidderInfos) []string {
	seen := make(map[string]struct{})
	domains := make([]string, 0)
	for _, info := range infos {
		if !info.IsEnabled() || info.Domain == "" {
			continue
		}
		if _, ok := seen[info.Domain]; ok {
			continue
		}
		seen[info.Domain] = struct{}{}
		domains = append(domains, info.Domain)
	}
	sort.Strings(domains)
	return domains
}
