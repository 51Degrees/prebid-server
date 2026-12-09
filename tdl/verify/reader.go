// Package verify reads TDL Verify lists and reports which parties are a pair
// for a Terms Document Locator (TDL).
// https://github.com/jwrosewell/data-labels/blob/main/TDL-Verify.md
//
// A Reader reads in the background, on a cycle the host sets, and keeps
// everything in memory. Paired reads memory only, so no fetch ever runs
// during an auction.
package verify

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prebid/prebid-server/v4/logger"
	"github.com/prebid/prebid-server/v4/tdl"
)

const (
	// fetchTimeoutSeconds limits each fetch of an index or a list, body
	// included. A fetch that runs out of time is a failed fetch.
	fetchTimeoutSeconds = 10

	// DefaultMaxListBytes limits the size of an index or a list where the
	// host sets no limit. A larger body is a failed fetch.
	DefaultMaxListBytes = 4 << 20

	// DefaultMaxFetchesPerCycle limits how many indexes and lists one cycle
	// fetches where the host sets no limit. A copy still within its
	// lifetime is used without a fetch and doesn't count. A fetch over the
	// limit is a failed fetch, so a copy within its lifetime or its
	// stale-if-error time stands in, and otherwise the address names
	// nothing, which leaves out labeled data rather than handing it on.
	DefaultMaxFetchesPerCycle = 10000

	// maxLineBytes limits one line of an index or a list.
	maxLineBytes = 4 << 20

	// maxTDLsPerIndex limits how many TDLs are read from one index.
	maxTDLsPerIndex = 100

	// maxConcurrentFetches limits how many fetches a cycle runs at once.
	maxConcurrentFetches = 16

	// clockTickMilliseconds is how often the clock Paired reads advances. A
	// pair lapses at most this long after the lists that state it expire.
	clockTickMilliseconds = 1000
)

var _ tdl.Pairs = (*Reader)(nil)

// Reader reads the index and lists of each receiver domain, and the lists of
// the publishers those lists name, and reports the pairs they state.
type Reader struct {
	client            *http.Client
	domains           func() []string
	noHeadersLifetime time.Duration
	fetchTimeout      time.Duration
	maxListBytes      int
	maxFetches        int64
	now               func() time.Time
	logf              func(format string, args ...any)

	// pairs is replaced whole at the end of each cycle, so Paired reads it
	// without a lock.
	pairs atomic.Pointer[pairSet]

	// clockNanos is the time, in Unix nanoseconds, Paired compares expiries
	// with. A ticker advances it, so Paired reads no system clock.
	clockNanos atomic.Int64

	// runMu makes cycles run one at a time. cacheMu guards copies, which
	// the fetches of one cycle share.
	runMu   sync.Mutex
	cacheMu sync.Mutex
	copies  map[string]*heldCopy

	ctx    context.Context
	cancel context.CancelFunc
}

type pairKey struct {
	tdl, receiver, publisher string
}

// pairSet maps each pair to the time, in Unix nanoseconds, after which the
// lists that state it are no longer good.
type pairSet struct {
	pairs map[pairKey]int64
}

// heldCopy is a copy of an index or a list from a 200 response.
type heldCopy struct {
	items      []string
	names      map[string]struct{}
	expiresAt  time.Time
	staleUntil time.Time
}

// NewReader returns a Reader that fetches with a copy of client that sends no
// cookies and follows no redirects. domains returns the primary
// organization domain of each receiver at the start of each cycle, and a nil
// domains names none.
// noHeadersLifetime is how long a copy is kept when its response carries no
// caching headers. The Reader holds no pairs until Run first completes.
// Stop ends the Reader's clock ticker.
func NewReader(client *http.Client, domains func() []string, noHeadersLifetime time.Duration, options ...Option) *Reader {
	r := newReader(client, domains, noHeadersLifetime, time.Now, options...)
	go r.runClock()
	return r
}

// Option configures a Reader.
type Option func(*Reader)

// WithLimits sets how large an index or a list the Reader accepts, in
// bytes, and how many indexes and lists one cycle fetches, as TDL Verify's
// security section asks of a reader that follows lists from party to party.
// A value of zero or less keeps the default.
func WithLimits(maxListBytes, maxFetchesPerCycle int) Option {
	return func(r *Reader) {
		if maxListBytes > 0 {
			r.maxListBytes = maxListBytes
		}
		if maxFetchesPerCycle > 0 {
			r.maxFetches = int64(maxFetchesPerCycle)
		}
	}
}

func newReader(client *http.Client, domains func() []string, noHeadersLifetime time.Duration, now func() time.Time, options ...Option) *Reader {
	fetchClient := *client
	fetchClient.Jar = nil
	fetchClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Reader{
		client:            &fetchClient,
		domains:           domains,
		noHeadersLifetime: noHeadersLifetime,
		fetchTimeout:      fetchTimeoutSeconds * time.Second,
		maxListBytes:      DefaultMaxListBytes,
		maxFetches:        DefaultMaxFetchesPerCycle,
		logf:              logger.Warnf,
		now:               now,
		copies:            make(map[string]*heldCopy),
		ctx:               ctx,
		cancel:            cancel,
	}
	for _, option := range options {
		option(r)
	}
	r.pairs.Store(&pairSet{})
	r.tickClock()
	return r
}

func (r *Reader) runClock() {
	ticker := time.NewTicker(clockTickMilliseconds * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			r.tickClock()
		case <-r.ctx.Done():
			return
		}
	}
}

func (r *Reader) tickClock() {
	r.clockNanos.Store(r.now().UnixNano())
}

// Paired reports whether the receiver and the publisher are a pair for the
// TDL. It reads memory only. Domains are compared ignoring case, and the TDL
// matches whatever the case of its scheme and host.
func (r *Reader) Paired(tdl, receiverDomain, publisherDomain string) bool {
	set := r.pairs.Load()
	if len(set.pairs) == 0 {
		return false
	}
	key := pairKey{
		tdl:       lookupTDL(tdl),
		receiver:  strings.ToLower(receiverDomain),
		publisher: strings.ToLower(publisherDomain),
	}
	until, ok := set.pairs[key]
	return ok && r.clockNanos.Load() < until
}

// lookupTDL returns the TDL in the form pairs are kept under. A TDL with a
// lower case scheme and host, as most are, is returned as it is, so the
// lookup makes no copy.
func lookupTDL(raw string) string {
	if len(raw) > len(httpsPrefix) && raw[:len(httpsPrefix)] == httpsPrefix {
		end := strings.IndexByte(raw[len(httpsPrefix):], '/')
		if end < 0 {
			end = len(raw)
		} else {
			end += len(httpsPrefix)
		}
		if isLowerASCII(raw[len(httpsPrefix):end]) {
			return raw
		}
	}
	canonical, _ := canonicalTDL(raw)
	return canonical
}

func isLowerASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 0x80 || (c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

// Run reads the indexes and lists once and replaces the pairs. A copy still
// within its lifetime is used without a fetch. It always returns nil, so it
// serves as a task.Runner.
func (r *Reader) Run() error {
	r.runMu.Lock()
	defer r.runMu.Unlock()

	cycle := &cycle{reader: r, results: make(map[string]result), now: r.now(), budget: r.maxFetches}

	var receivers []string
	if r.domains != nil {
		receivers = receiverDomains(r.domains())
	}
	indexes := make([]string, len(receivers))
	for i, domain := range receivers {
		indexes[i] = indexURL(domain)
	}
	cycle.resolveAll(indexes)

	var receiverLists []string
	for _, domain := range receivers {
		for _, tdl := range cycle.results[indexURL(domain)].items {
			receiverLists = append(receiverLists, listURL(domain, tdl))
		}
	}
	cycle.resolveAll(receiverLists)

	var publisherLists []string
	for _, domain := range receivers {
		for _, tdl := range cycle.results[indexURL(domain)].items {
			for _, publisher := range cycle.results[listURL(domain, tdl)].items {
				publisherLists = append(publisherLists, listURL(publisher, tdl))
			}
		}
	}
	cycle.resolveAll(publisherLists)

	now := r.now()
	set := &pairSet{pairs: make(map[pairKey]int64)}
	for _, receiver := range receivers {
		index := cycle.results[indexURL(receiver)]
		for _, tdl := range index.items {
			list := cycle.results[listURL(receiver, tdl)]
			for _, publisher := range list.items {
				back := cycle.results[listURL(publisher, tdl)]
				if _, named := back.names[receiver]; !named {
					continue
				}
				until := earliest(index.goodUntil, list.goodUntil, back.goodUntil)
				if until.After(now) {
					set.pairs[pairKey{tdl, receiver, publisher}] = until.UnixNano()
				}
			}
		}
	}
	r.tickClock()
	r.pairs.Store(set)
	r.dropUnused(cycle.results)
	if len(cycle.skipped) > 0 {
		r.logf("TDL Verify: the limit of %d fetches per cycle left out %d indexes and lists, which name no party this cycle: %s",
			r.maxFetches, len(cycle.skipped), strings.Join(skippedNames(cycle.skipped), ", "))
	}

	logger.Infof("TDL Verify: %d receivers, %d fetches, %d failed, %d over the fetch limit, %d pairs",
		len(receivers), cycle.fetches.Load(), cycle.failures.Load(), cycle.overLimit.Load(), len(set.pairs))
	return nil
}

// Stop ends the clock ticker and any fetch in progress. A Run after Stop
// fetches nothing.
func (r *Reader) Stop() {
	r.cancel()
}

// receiverDomains returns the valid domains, in lower case and without
// repeats.
func receiverDomains(domains []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(domains))
	for _, domain := range domains {
		domain = strings.ToLower(strings.TrimSpace(domain))
		if _, repeat := seen[domain]; repeat || !isDomainName(domain) {
			continue
		}
		seen[domain] = struct{}{}
		out = append(out, domain)
	}
	return out
}

func earliest(first time.Time, others ...time.Time) time.Time {
	for _, t := range others {
		if t.Before(first) {
			first = t
		}
	}
	return first
}

// dropUnused removes the copies of addresses the last cycle did not read,
// such as those of a receiver no longer configured.
func (r *Reader) dropUnused(read map[string]result) {
	r.cacheMu.Lock()
	defer r.cacheMu.Unlock()
	for address := range r.copies {
		if _, ok := read[address]; !ok {
			delete(r.copies, address)
		}
	}
}

// result is what one address names during a cycle, and until when. An
// address that names nothing has no items.
type result struct {
	items     []string
	names     map[string]struct{}
	goodUntil time.Time
}

type cycle struct {
	reader    *Reader
	mu        sync.Mutex
	results   map[string]result
	fetches   atomic.Int64
	failures  atomic.Int64
	overLimit atomic.Int64
	// now is the cycle's single time, budget the fetches it may still make,
	// and skipped the addresses the limit left out, in order.
	now     time.Time
	budget  int64
	skipped []string
}

// resolveAll resolves each address not already resolved in this cycle,
// running up to maxConcurrentFetches at once.
//
// Which addresses are fetched is fixed before any fetch starts, so that the
// fetch limit leaves out the same addresses whenever the same lists are
// read. The stages of a cycle run in reading order (indexes, then the
// receivers' lists, then the publishers' lists), and within a stage the
// addresses are taken in sorted order, which is by domain and then by TDL.
// An address with a copy within its lifetime needs no fetch and uses none
// of the limit.
func (c *cycle) resolveAll(addresses []string) {
	todo := make([]string, 0, len(addresses))
	seen := make(map[string]struct{}, len(addresses))
	for _, address := range addresses {
		if _, done := c.results[address]; done {
			continue
		}
		if _, repeat := seen[address]; repeat {
			continue
		}
		seen[address] = struct{}{}
		todo = append(todo, address)
	}
	sort.Strings(todo)

	mayFetch := make([]bool, len(todo))
	for i, address := range todo {
		if c.heldWithinLifetime(address) {
			continue
		}
		if c.budget > 0 {
			c.budget--
			mayFetch[i] = true
		} else {
			c.skipped = append(c.skipped, address)
		}
	}

	slots := make(chan struct{}, maxConcurrentFetches)
	var wg sync.WaitGroup
	for i, address := range todo {
		slots <- struct{}{}
		wg.Add(1)
		go func(address string, mayFetch bool) {
			defer func() { <-slots; wg.Done() }()
			res := c.resolve(address, mayFetch)
			c.mu.Lock()
			c.results[address] = res
			c.mu.Unlock()
		}(address, mayFetch[i])
	}
	wg.Wait()
}

func (c *cycle) heldWithinLifetime(address string) bool {
	r := c.reader
	r.cacheMu.Lock()
	defer r.cacheMu.Unlock()
	held := r.copies[address]
	return held != nil && c.now.Before(held.expiresAt)
}

// skippedNames writes each address the fetch limit left out as its domain
// and what it is, the index or a TDL's list.
func skippedNames(addresses []string) []string {
	names := make([]string, len(addresses))
	for i, address := range addresses {
		rest := strings.TrimPrefix(address, "https://")
		domain, path, _ := strings.Cut(rest, "/")
		what := strings.TrimPrefix("/"+path, wellKnownPath)
		if what == indexFileName {
			what = "index"
		} else {
			what = "list for https://" + what
		}
		names[i] = domain + " " + what
	}
	return names
}

// resolve applies TDL Verify's reading rules to one address. A copy within
// its lifetime is used without a fetch. A 200 replaces the copy, and a 404
// or 410 discards it and names nothing. On a failed fetch, a copy within its
// stale-if-error time stands in, and otherwise the address names nothing.
//
// mayFetch is false where the fetch limit leaves the address out, which is
// a failed fetch. The cycle's single time decides whether a copy is within
// its lifetime, as it did when the fetches were chosen.
func (c *cycle) resolve(address string, mayFetch bool) result {
	r := c.reader
	r.cacheMu.Lock()
	held := r.copies[address]
	r.cacheMu.Unlock()

	if held != nil && c.now.Before(held.expiresAt) {
		return held.result(held.expiresAt)
	}

	outcome, body, header := failed, []byte(nil), http.Header(nil)
	if mayFetch {
		c.fetches.Add(1)
		outcome, body, header = r.fetch(address)
	} else {
		c.overLimit.Add(1)
	}
	switch outcome {
	case found:
		receivedAt := r.now()
		expiresAt, staleUntil := lifetime(header, receivedAt, r.noHeadersLifetime)
		fresh := newHeldCopy(address, body, expiresAt, staleUntil)
		r.cacheMu.Lock()
		r.copies[address] = fresh
		r.cacheMu.Unlock()
		return fresh.result(expiresAt)
	case none:
		r.cacheMu.Lock()
		delete(r.copies, address)
		r.cacheMu.Unlock()
		return result{}
	default:
		c.failures.Add(1)
		if held != nil && r.now().Before(held.staleUntil) {
			return held.result(held.staleUntil)
		}
		return result{}
	}
}

func newHeldCopy(address string, body []byte, expiresAt, staleUntil time.Time) *heldCopy {
	var items []string
	if strings.HasSuffix(address, wellKnownPath+indexFileName) {
		items = parseIndex(body)
	} else {
		items = parseList(body)
	}
	names := make(map[string]struct{}, len(items))
	for _, item := range items {
		names[item] = struct{}{}
	}
	return &heldCopy{items: items, names: names, expiresAt: expiresAt, staleUntil: staleUntil}
}

func (h *heldCopy) result(goodUntil time.Time) result {
	return result{items: h.items, names: h.names, goodUntil: goodUntil}
}

type fetchOutcome int

const (
	failed fetchOutcome = iota
	found
	none
)

var errNotHTTPS = errors.New("address is not https")

// fetch gets one address. Only an https address with no user information is
// fetched. Status 200 is found, 404 and 410 are none, and anything else,
// including a redirect, a timeout or a body over the list size limit, is
// failed.
func (r *Reader) fetch(address string) (fetchOutcome, []byte, http.Header) {
	if err := checkHTTPS(address); err != nil {
		return failed, nil, nil
	}
	ctx, cancel := context.WithTimeout(r.ctx, r.fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return failed, nil, nil
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return failed, nil, nil
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		body, err := io.ReadAll(io.LimitReader(resp.Body, int64(r.maxListBytes)+1))
		if err != nil || len(body) > r.maxListBytes {
			return failed, nil, nil
		}
		return found, body, resp.Header
	case http.StatusNotFound, http.StatusGone:
		return none, nil, nil
	default:
		return failed, nil, nil
	}
}

func checkHTTPS(address string) error {
	parsed, err := url.Parse(address)
	if err != nil {
		return err
	}
	if parsed.Scheme != "https" || parsed.User != nil {
		return errNotHTTPS
	}
	return nil
}
