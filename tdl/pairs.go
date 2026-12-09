// Package tdl applies Terms Document Locator (TDL) labels to the request
// data Prebid Server hands to bidders, analytics modules and hook modules.
package tdl

// Pairs reports which parties are a pair for a TDL.
type Pairs interface {
	// Paired reports whether the receiver and the publisher, each named by
	// its primary organization domain, are a pair for the TDL. A pair is
	// two parties whose TDL Verify lists for that TDL each name the other.
	Paired(tdl, receiverDomain, publisherDomain string) bool
}
