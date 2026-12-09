package tdl

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/prebid/openrtb/v20/openrtb2"
	"github.com/prebid/prebid-server/v4/util/jsonutil"
)

var benchReceivers = []string{"appnexus", "criteo", "ix", "openx", "pubmatic", "rubicon", "sovrn", "triplelift"}

// benchRequestJSON is a realistic Prebid.js request to Prebid Server: a
// site, a device, a user with four eids, regs, source, and five imps each
// for eight bidders. Where labeled, the 51Did eid carries a TDL.
func benchRequestJSON(labeled bool) []byte {
	eidExt := ""
	if labeled {
		eidExt = `,"ext":{"tdl":["` + tdlA + `"]}`
	}
	var imps []string
	for i := 0; i < 5; i++ {
		var params []string
		for j, bidder := range benchReceivers {
			params = append(params, fmt.Sprintf(`"%s":{"placementId":%d,"siteId":"s%d","zoneId":%d}`, bidder, 1000+i*10+j, j, i))
		}
		imps = append(imps, fmt.Sprintf(`{"id":"imp%d","tagid":"div-gpt-ad-%d","secure":1,"banner":{"format":[{"w":300,"h":250},{"w":300,"h":600},{"w":320,"h":50}],"topframe":1},"bidfloor":0.5,"bidfloorcur":"USD","ext":{"gpid":"/1234/home/slot%d","data":{"pbadslot":"/1234/home/slot%d","adserver":{"name":"gam","adslot":"/1234/home"}},"prebid":{"bidder":{%s}}}}`, i, i, i, i, strings.Join(params, ",")))
	}
	return []byte(`{"id":"auction-1","imp":[` + strings.Join(imps, ",") + `],` +
		`"site":{"domain":"www.publisher.example","page":"https://www.publisher.example/news/article-1","ref":"https://search.example/","publisher":{"id":"pub-1","domain":"publisher.example"},"content":{"language":"en","data":[{"name":"contextual.example","segment":[{"id":"101"},{"id":"202"}]}]},"ext":{"data":{"section":"news"}}},` +
		`"device":{"ua":"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36","ip":"132.173.230.74","devicetype":2,"make":"Apple","model":"Macintosh","os":"macOS","osv":"10.15.7","language":"en","w":1920,"h":1080,"js":1,"geo":{"country":"GBR","region":"ENG","type":2},"sua":{"browsers":[{"brand":"Chromium","version":["120"]}],"mobile":0,"platform":{"brand":"macOS"}}},` +
		`"user":{"id":"user-1","eids":[{"source":"51degrees.com","uids":[{"id":"x51did","atype":1}]` + eidExt + `},{"source":"id5-sync.com","uids":[{"id":"ID5*abc","atype":1}]},{"source":"pubcid.org","uids":[{"id":"pubcid-1","atype":1}]},{"source":"criteo.com","uids":[{"id":"criteo-1","atype":1}]}],"data":[{"name":"dmp.example","segment":[{"id":"s1"},{"id":"s2"}]}],"ext":{"consent":"CPXxRfAPXxRfAAfKABENB-CgAAAAAAAAAAYgAAAAAAAA"}},` +
		`"regs":{"ext":{"gdpr":1}},"source":{"tid":"tid-1"},"tmax":1000,"cur":["USD"],` +
		`"ext":{"prebid":{"targeting":{"includewinners":true,"includebidderkeys":true},"cache":{"bids":{}}}}}`)
}

func benchRequest(b *testing.B, labeled bool) *openrtb2.BidRequest {
	var req openrtb2.BidRequest
	if err := jsonutil.UnmarshalValid(benchRequestJSON(labeled), &req); err != nil {
		b.Fatal(err)
	}
	return &req
}

type benchCase struct {
	name    string
	labeled bool
	pairs   stubPairs
}

func benchCases() []benchCase {
	var all []string
	for _, r := range benchReceivers {
		all = append(all, r+".example")
	}
	return []benchCase{
		{"nothing-labeled", false, stubPairs{}},
		{"labeled-no-pairs", true, stubPairs{}},
		{"labeled-one-paired", true, stubPairs{tdlA: {"appnexus.example"}}},
		{"labeled-all-paired", true, stubPairs{tdlA: all}},
	}
}

// BenchmarkHandOff measures the rule for one hand-off of the request to
// eight receivers: one scan and each receiver's version.
func BenchmarkHandOff(b *testing.B) {
	for _, c := range benchCases() {
		req := benchRequest(b, c.labeled)
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			copies := 0
			for i := 0; i < b.N; i++ {
				h := NewHandOff(c.pairs, publisher)
				labeled, err := h.Scan(req)
				if err != nil {
					b.Fatal(err)
				}
				if !labeled {
					// As at every hand-off, with nothing labeled every
					// receiver gets the data itself and nothing more is done.
					continue
				}
				for _, r := range benchReceivers {
					if _, err := Version(h.Receiver(r+".example"), req); err != nil {
						b.Fatal(err)
					}
				}
				copies += h.Copies()
			}
			b.ReportMetric(float64(copies)/float64(b.N), "copies/op")
		})
	}
}

// BenchmarkFirstCheck measures ways to tell that a request carries no
// label before doing more: a byte search of the request body, the byte
// search that also catches an escaped key, the struct scan the rule uses,
// and marshaling the parsed request to search it.
func BenchmarkFirstCheck(b *testing.B) {
	for _, labeled := range []bool{false, true} {
		name := map[bool]string{false: "nothing-labeled", true: "labeled"}[labeled]
		body := benchRequestJSON(labeled)
		req := benchRequest(b, labeled)
		b.Run(name+"/byte-search-body", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = bytes.Contains(body, quotedLabelKey)
			}
		})
		b.Run(name+"/may-hold-label-body", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = mayHoldLabel(body)
			}
		})
		b.Run(name+"/struct-scan", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := NewHandOff(nil, publisher).Scan(req); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(name+"/marshal-then-search", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				out, err := jsonutil.Marshal(req)
				if err != nil {
					b.Fatal(err)
				}
				_ = mayHoldLabel(out)
			}
		})
	}
}

// BenchmarkJSONAlternative measures the rule applied at the JSON level for
// the same hand-off: the request marshaled, scanned and versioned as JSON
// for eight receivers, and each distinct version unmarshaled into the
// openrtb2 structs bidders take.
func BenchmarkJSONAlternative(b *testing.B) {
	for _, c := range benchCases() {
		req := benchRequest(b, c.labeled)
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				body, err := jsonutil.Marshal(req)
				if err != nil {
					b.Fatal(err)
				}
				h := NewHandOff(c.pairs, publisher)
				if _, err := h.ScanJSON(body); err != nil {
					b.Fatal(err)
				}
				parsed := make(map[*byte]*openrtb2.BidRequest)
				for _, r := range benchReceivers {
					version, err := VersionJSON(h.Receiver(r+".example"), body)
					if err != nil {
						b.Fatal(err)
					}
					key := &version[0]
					if _, ok := parsed[key]; ok {
						continue
					}
					if &version[0] == &body[0] {
						parsed[key] = req
						continue
					}
					var out openrtb2.BidRequest
					if err := jsonutil.UnmarshalValid(version, &out); err != nil {
						b.Fatal(err)
					}
					parsed[key] = &out
				}
			}
		})
	}
}
