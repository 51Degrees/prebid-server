package tdl

import (
	"errors"
	"reflect"
	"strings"
	"unsafe"
)

// ErrWithheld means the data a receiver would get is itself an element the
// receiver may not get, so the receiver gets nothing.
var ErrWithheld = errors.New("tdl: the data carries a TDL the receiver is not paired for")

// HandOff applies the TDL rule to one hand-off of request data, such as the
// requests of the bidders in one auction.
//
// Scan makes one pass over the data and finds every element labeled with
// TDLs. When it finds none, every receiver gets the data itself and nothing
// more is done. Otherwise each receiver's version leaves out every element
// carrying a TDL for which the receiver and the publisher are not a pair.
// Receivers that may get the same labeled elements get the same version,
// built once, and a version copies only the containers on the path to each
// element it leaves out. Everything else is shared with the data.
//
// A HandOff is for one hand-off and one goroutine. Its versions share
// containers with the data, so neither may be changed once versions are
// made.
type HandOff struct {
	pairs     Pairs
	publisher string

	sets  [][]string
	index map[string]int

	scanned       map[identity]*node
	scannedSlices map[identity]*sliceNode
	versions      map[versionKey]reflect.Value
	scannedJSON   map[identity]*jsonNode
	jsonVersions  map[versionKey][]byte
	paired        map[pairKey]bool
	withheld      map[string]map[string]bool
	all           bitset
	copies        int
}

type pairKey struct {
	tdl      string
	receiver string
}

// NewHandOff starts a hand-off of data from the publisher with the given
// primary organization domain. With nil pairs, or no publisher domain, no
// receiver is a pair for any TDL.
func NewHandOff(pairs Pairs, publisherDomain string) *HandOff {
	return &HandOff{
		pairs:         pairs,
		publisher:     normalizeDomain(publisherDomain),
		index:         make(map[string]int),
		scanned:       make(map[identity]*node),
		scannedSlices: make(map[identity]*sliceNode),
		versions:      make(map[versionKey]reflect.Value),
		paired:        make(map[pairKey]bool),
	}
}

// Scan finds the labeled elements in data, a pointer to a struct such as an
// *openrtb2.BidRequest, and reports whether there are any. An ext that may
// hold a label and isn't valid JSON can't be judged, so Scan returns an
// error for it.
func (h *HandOff) Scan(data any) (bool, error) {
	n, err := h.scanPointer(reflect.ValueOf(data))
	if err != nil {
		return false, err
	}
	if n == nil {
		return false, nil
	}
	h.all.union(n.mask)
	return true, nil
}

// Labeled reports whether any data scanned so far carries a label.
func (h *HandOff) Labeled() bool {
	return !h.all.empty()
}

// Copies reports how many containers the versions made so far copied.
func (h *HandOff) Copies() int {
	return h.copies
}

func (h *HandOff) setIndex(tdls []string) int {
	key := setKey(tdls)
	if i, ok := h.index[key]; ok {
		return i
	}
	i := len(h.sets)
	h.sets = append(h.sets, tdls)
	h.index[key] = i
	return i
}

// Receiver is a party that gets data in the hand-off, named by its primary
// organization domain.
type Receiver struct {
	h       *HandOff
	domain  string
	decided bitset
	allowed bitset
}

// Receiver returns the receiver with the given primary organization domain.
// A receiver with no domain is never a pair for any TDL.
func (h *HandOff) Receiver(domain string) *Receiver {
	return &Receiver{h: h, domain: normalizeDomain(domain)}
}

// allowedSets returns the TDL sets found so far whose elements the receiver
// may get, meaning the receiver and the publisher are a pair for every TDL
// in the set.
func (r *Receiver) allowedSets() bitset {
	for i, tdls := range r.h.sets {
		if r.decided.has(i) {
			continue
		}
		r.decided.add(i)
		if r.h.pairedForAll(tdls, r.domain) {
			r.allowed.add(i)
		}
	}
	return r.allowed
}

// Withhold has the publisher withhold elements that carry the TDL from the
// receivers named by their domains, or from every receiver where none is
// named. It only narrows what the pairs allow. Call it before any version is
// made.
func (h *HandOff) Withhold(tdl string, receivers []string) {
	if h.withheld == nil {
		h.withheld = make(map[string]map[string]bool)
	}
	key := canonicalTDL(tdl)
	set, ok := h.withheld[key]
	if !ok {
		set = make(map[string]bool)
		h.withheld[key] = set
	}
	if len(receivers) == 0 {
		set[""] = true
	}
	for _, r := range receivers {
		set[normalizeDomain(r)] = true
	}
}

func (h *HandOff) isWithheld(tdl, receiver string) bool {
	set, ok := h.withheld[canonicalTDL(tdl)]
	return ok && (set[""] || set[receiver])
}

func (h *HandOff) pairedForAll(tdls []string, receiver string) bool {
	if h.pairs == nil || h.publisher == "" || receiver == "" || len(tdls) == 0 {
		return false
	}
	for _, tdl := range tdls {
		if h.isWithheld(tdl, receiver) {
			return false
		}
		key := pairKey{tdl: tdl, receiver: receiver}
		ok, known := h.paired[key]
		if !known {
			ok = h.pairs.Paired(tdl, receiver, h.publisher)
			h.paired[key] = ok
		}
		if !ok {
			return false
		}
	}
	return true
}

// Group names the version of the scanned data the receiver gets. Two
// receivers with the same group get the same version.
func (r *Receiver) Group() any {
	return r.allowedSets().intersect(r.h.all).key()
}

// Version returns the receiver's version of data, a pointer to a struct.
// It is data itself where the receiver may get every labeled element in it,
// and nil with ErrWithheld where data is itself an element the receiver may
// not get. Data not scanned before is scanned first.
func Version[T any](r *Receiver, data *T) (*T, error) {
	h := r.h
	v := reflect.ValueOf(data)
	if data == nil {
		return nil, nil
	}
	n, err := h.scanPointer(v)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return data, nil
	}
	h.all.union(n.mask)
	out, err := h.versionPointer(v, n, r.allowedSets())
	if err != nil {
		return nil, err
	}
	if out.IsNil() {
		return nil, ErrWithheld
	}
	return out.Interface().(*T), nil
}

// canonicalTDL writes the scheme and host of a TDL in lower case, as TDL
// Verify has readers write the host, so a withholding matches the label
// however the host is written.
func canonicalTDL(tdl string) string {
	tdl = strings.TrimSpace(tdl)
	rest, ok := strings.CutPrefix(strings.ToLower(tdl[:min(len(tdl), len("https://"))])+tdl[min(len(tdl), len("https://")):], "https://")
	if !ok {
		return tdl
	}
	host, path, _ := strings.Cut(rest, "/")
	return "https://" + strings.ToLower(host) + "/" + path
}

func normalizeDomain(domain string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
}

// Body applies the rule to JSON bytes about to be sent to the receiver,
// such as the body of a bidder's HTTP request, and returns them with every
// element the receiver may not get left out. Bytes holding no label are
// returned as they are after a byte search. Bytes that may hold a label but
// aren't valid JSON can't be judged, so Body returns an error for them, and
// ErrWithheld where the whole body is an element the receiver may not get.
//
// Body is safe to call from the receiver's own goroutine while other
// receivers of the same hand-off call theirs, as long as the Pairs is.
func (r *Receiver) Body(body []byte) ([]byte, error) {
	if !mayHoldLabel(body) {
		return body, nil
	}
	h := NewHandOff(r.h.pairs, r.h.publisher)
	h.withheld = r.h.withheld
	n, err := h.scanJSON(body, false)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return body, nil
	}
	own := h.Receiver(r.domain)
	out, removed, err := h.versionJSON(body, n, own.allowedSets())
	if err != nil {
		return nil, err
	}
	if removed {
		return nil, ErrWithheld
	}
	return out, nil
}

// ScanJSON finds the labeled elements in JSON bytes, such as the body of
// an auction request before it is parsed, where an element can carry its
// TDLs in tdl as well as in ext.tdl, and reports whether there are any.
func (h *HandOff) ScanJSON(data []byte) (bool, error) {
	n, err := h.scanJSONRoot(data)
	if err != nil || n == nil {
		return false, err
	}
	h.all.union(n.mask)
	return true, nil
}

func (h *HandOff) scanJSONRoot(data []byte) (*jsonNode, error) {
	id := identity{length: len(data)}
	if len(data) > 0 {
		id.pointer = uintptr(unsafe.Pointer(unsafe.SliceData(data)))
	}
	if n, ok := h.scannedJSON[id]; ok {
		return n, nil
	}
	n, err := h.scanJSON(data, false)
	if err != nil {
		return nil, err
	}
	if h.scannedJSON == nil {
		h.scannedJSON = make(map[identity]*jsonNode)
	}
	h.scannedJSON[id] = n
	return n, nil
}

// VersionJSON returns the receiver's version of JSON bytes. It is data
// itself where the receiver may get every labeled element in it, and nil
// with ErrWithheld where data is itself an element the receiver may not
// get. Receivers that may get the same labeled elements get the same bytes.
func VersionJSON(r *Receiver, data []byte) ([]byte, error) {
	h := r.h
	n, err := h.scanJSONRoot(data)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return data, nil
	}
	h.all.union(n.mask)
	allowed := r.allowedSets()
	if n.mask.subsetOf(allowed) {
		return data, nil
	}
	key := versionKey{
		id:   identity{pointer: uintptr(unsafe.Pointer(unsafe.SliceData(data))), length: len(data)},
		mask: allowed.intersect(n.mask).key(),
	}
	if out, ok := h.jsonVersions[key]; ok {
		if out == nil {
			return nil, ErrWithheld
		}
		return out, nil
	}
	out, removed, err := h.versionJSON(data, n, allowed)
	if err != nil {
		return nil, err
	}
	if h.jsonVersions == nil {
		h.jsonVersions = make(map[versionKey][]byte)
	}
	if removed {
		h.jsonVersions[key] = nil
		return nil, ErrWithheld
	}
	h.jsonVersions[key] = out
	return out, nil
}
