package tdl

import (
	"encoding/json"
	"net/url"
	"strings"

	"github.com/prebid/openrtb/v20/openrtb2"
	"golang.org/x/net/publicsuffix"
)

// PublisherDomain returns the primary organization domain of the publisher
// of a request, the domain whose TDL Verify lists the rule reads for the
// publisher's side of each pair.
//
// For a site it is site.publisher.domain, which the auction endpoint fills
// from the referer where the request leaves it empty, else the registrable
// domain of site.domain, else of the host of site.page. For an app it is
// app.publisher.domain, else app.domain, and for DOOH the same fields of the
// dooh object. It is empty where the request names none, and then no
// receiver is a pair for any TDL.
func PublisherDomain(req *openrtb2.BidRequest) string {
	if req == nil {
		return ""
	}
	switch {
	case req.Site != nil:
		if req.Site.Publisher != nil && req.Site.Publisher.Domain != "" {
			return req.Site.Publisher.Domain
		}
		if d := registrableDomain(req.Site.Domain); d != "" {
			return d
		}
		if u, err := url.Parse(req.Site.Page); err == nil {
			return registrableDomain(u.Hostname())
		}
	case req.App != nil:
		if req.App.Publisher != nil && req.App.Publisher.Domain != "" {
			return req.App.Publisher.Domain
		}
		return req.App.Domain
	case req.DOOH != nil:
		if req.DOOH.Publisher != nil && req.DOOH.Publisher.Domain != "" {
			return req.DOOH.Publisher.Domain
		}
		return req.DOOH.Domain
	}
	return ""
}

func registrableDomain(host string) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return ""
	}
	d, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return ""
	}
	return d
}

// PublisherDomainJSON is PublisherDomain for a request still held as JSON
// bytes. It returns empty where the bytes aren't a request.
func PublisherDomainJSON(data []byte) string {
	var req struct {
		Site *openrtb2.Site `json:"site"`
		App  *openrtb2.App  `json:"app"`
		DOOH *openrtb2.DOOH `json:"dooh"`
	}
	if err := json.Unmarshal(data, &req); err != nil {
		return ""
	}
	return PublisherDomain(&openrtb2.BidRequest{Site: req.Site, App: req.App, DOOH: req.DOOH})
}
