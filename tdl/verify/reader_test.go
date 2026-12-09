package verify

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testTDL       = "https://ex.io/eu-ads-v1.txt"
	testReceiver  = "ssp.example"
	testPublisher = "publisher.example"
	testOther     = "other.example"
)

var (
	receiverIndex = testReceiver + "/.well-known/tdl-verify/index.txt"
	receiverList  = testReceiver + "/.well-known/tdl-verify/ex.io/eu-ads-v1.txt"
	publisherList = testPublisher + "/.well-known/tdl-verify/ex.io/eu-ads-v1.txt"
)

// stubResponse is what the stub server answers for one host and path.
type stubResponse struct {
	status int
	header http.Header
	body   string
	delay  time.Duration
}

// stubServer is an HTTPS server that answers for every party domain. The
// client the test passes to the Reader dials it whatever the host.
type stubServer struct {
	server *httptest.Server
	mu     sync.Mutex
	routes map[string]stubResponse
	hits   map[string]int
	// headers holds the request headers of every request.
	headers []http.Header
	// clock, where set, gives the Date header of each response.
	clock *fakeClock
}

func newStubServer(t *testing.T) *stubServer {
	s := &stubServer{routes: map[string]stubResponse{}, hits: map[string]int{}}
	s.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Host + r.URL.Path
		s.mu.Lock()
		s.hits[route]++
		s.headers = append(s.headers, r.Header.Clone())
		response, ok := s.routes[route]
		clock := s.clock
		s.mu.Unlock()
		if clock != nil {
			w.Header().Set("Date", clock.Now().Format(http.TimeFormat))
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if response.delay > 0 {
			select {
			case <-time.After(response.delay):
			case <-r.Context().Done():
				return
			}
		}
		for name, values := range response.header {
			w.Header()[name] = values
		}
		w.WriteHeader(response.status)
		w.Write([]byte(response.body))
	}))
	t.Cleanup(s.server.Close)
	return s
}

func (s *stubServer) set(route string, response stubResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[route] = response
}

func (s *stubServer) hitCount(route string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[route]
}

func (s *stubServer) totalHits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, n := range s.hits {
		total += n
	}
	return total
}

// client dials the stub server for every host, trusting its certificate
// under the name the certificate carries.
func (s *stubServer) client() *http.Client {
	transport := s.server.Client().Transport.(*http.Transport).Clone()
	address := s.server.Listener.Addr().String()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, address)
	}
	transport.TLSClientConfig = &tls.Config{
		RootCAs:    transport.TLSClientConfig.RootCAs,
		ServerName: "example.com",
	}
	return &http.Client{Transport: transport}
}

// fakeClock is a clock a test moves by hand. onAdvance runs after each move.
type fakeClock struct {
	mu        sync.Mutex
	now       time.Time
	onAdvance func()
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	onAdvance := c.onAdvance
	c.mu.Unlock()
	if onAdvance != nil {
		onAdvance()
	}
}

func newTestReader(t *testing.T, s *stubServer, domains ...string) (*Reader, *fakeClock) {
	clock := &fakeClock{now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	r := newReader(s.client(), func() []string { return domains }, 24*time.Hour, clock.Now)
	t.Cleanup(r.Stop)
	clock.onAdvance = r.tickClock
	s.mu.Lock()
	s.clock = clock
	s.mu.Unlock()
	return r, clock
}

func ok(body string, cacheControl ...string) stubResponse {
	header := http.Header{}
	if len(cacheControl) > 0 {
		header.Set("Cache-Control", cacheControl[0])
	}
	return stubResponse{status: http.StatusOK, header: header, body: body}
}

// publishPair serves the receiver's index and list and the publisher's list,
// with each list naming the other party.
func publishPair(s *stubServer, cacheControl ...string) {
	s.set(receiverIndex, ok(testTDL+"\n", cacheControl...))
	s.set(receiverList, ok(testPublisher+"\n", cacheControl...))
	s.set(publisherList, ok(testReceiver+"\n", cacheControl...))
}

func TestPaired(t *testing.T) {
	tests := []struct {
		name          string
		receiverList  string
		publisherList *stubResponse
		expected      bool
	}{
		{
			name:          "both-lists-name-each-other",
			receiverList:  testPublisher + "\n",
			publisherList: &stubResponse{status: http.StatusOK, body: testReceiver + "\n"},
			expected:      true,
		},
		{
			name:          "receiver-names-publisher-only",
			receiverList:  testPublisher + "\n",
			publisherList: &stubResponse{status: http.StatusOK, body: testOther + "\n"},
		},
		{
			name:          "publisher-names-receiver-only",
			receiverList:  testOther + "\n",
			publisherList: &stubResponse{status: http.StatusOK, body: testReceiver + "\n"},
		},
		{
			name:         "publisher-publishes-no-list",
			receiverList: testPublisher + "\n",
		},
		{
			name:          "publisher-list-fails",
			receiverList:  testPublisher + "\n",
			publisherList: &stubResponse{status: http.StatusInternalServerError, body: testReceiver + "\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStubServer(t)
			s.set(receiverIndex, ok(testTDL+"\n"))
			s.set(receiverList, ok(tt.receiverList))
			if tt.publisherList != nil {
				s.set(publisherList, *tt.publisherList)
			}
			r, _ := newTestReader(t, s, testReceiver)
			require.NoError(t, r.Run())

			assert.Equal(t, tt.expected, r.Paired(testTDL, testReceiver, testPublisher))
		})
	}
}

func TestPublisherListRead(t *testing.T) {
	s := newStubServer(t)
	publishPair(s)
	r, _ := newTestReader(t, s, testReceiver)
	require.NoError(t, r.Run())

	assert.Equal(t, 1, s.hitCount(receiverIndex), "receiver index")
	assert.Equal(t, 1, s.hitCount(receiverList), "receiver list")
	assert.Equal(t, 1, s.hitCount(publisherList), "publisher list, named by the receiver's list")
	assert.True(t, r.Paired(testTDL, testReceiver, testPublisher))
}

func TestPairedMatching(t *testing.T) {
	s := newStubServer(t)
	publishPair(s)
	r, _ := newTestReader(t, s, "SSP.Example", "not a domain")
	require.NoError(t, r.Run())

	tests := []struct {
		name      string
		tdl       string
		receiver  string
		publisher string
		expected  bool
	}{
		{name: "exact", tdl: testTDL, receiver: testReceiver, publisher: testPublisher, expected: true},
		{name: "case-ignored", tdl: "HTTPS://EX.io/eu-ads-v1.txt", receiver: "SSP.example", publisher: "Publisher.Example", expected: true},
		{name: "path-case-kept", tdl: "https://ex.io/EU-ads-v1.txt", receiver: testReceiver, publisher: testPublisher},
		{name: "subdomain-not-covered", tdl: testTDL, receiver: testReceiver, publisher: "www." + testPublisher},
		{name: "roles-reversed", tdl: testTDL, receiver: testPublisher, publisher: testReceiver},
		{name: "other-tdl", tdl: "https://ex.io/eu-meta-v3.txt", receiver: testReceiver, publisher: testPublisher},
		{name: "empty", tdl: "", receiver: "", publisher: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, r.Paired(tt.tdl, tt.receiver, tt.publisher))
		})
	}
}

func TestIndexNamesTheTDLs(t *testing.T) {
	s := newStubServer(t)
	s.set(receiverIndex, ok("https://ex.io/other.txt\n"))
	s.set(receiverList, ok(testPublisher+"\n"))
	s.set(publisherList, ok(testReceiver+"\n"))
	r, _ := newTestReader(t, s, testReceiver)
	require.NoError(t, r.Run())

	assert.Equal(t, 0, s.hitCount(receiverList), "a list the index does not name is not read")
	assert.False(t, r.Paired(testTDL, testReceiver, testPublisher))
}

func TestCachingHeaders(t *testing.T) {
	tests := []struct {
		name         string
		cacheControl []string
		stillGood    time.Duration
		expired      time.Duration
	}{
		{name: "shorter-than-24-hours", cacheControl: []string{"max-age=3600"}, stillGood: 59 * time.Minute, expired: 61 * time.Minute},
		{name: "longer-than-24-hours", cacheControl: []string{"max-age=172800"}, stillGood: 47 * time.Hour, expired: 49 * time.Hour},
		{name: "none", stillGood: 23 * time.Hour, expired: 25 * time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStubServer(t)
			publishPair(s, tt.cacheControl...)
			r, clock := newTestReader(t, s, testReceiver)
			require.NoError(t, r.Run())
			assert.Equal(t, 3, s.totalHits())

			// A copy within its lifetime is used again without a fetch.
			clock.advance(tt.stillGood)
			assert.True(t, r.Paired(testTDL, testReceiver, testPublisher), "within lifetime")
			require.NoError(t, r.Run())
			assert.Equal(t, 3, s.totalHits(), "no fetch within lifetime")

			// Past its lifetime the pair lapses before the next cycle, and
			// the next cycle fetches again.
			clock.advance(tt.expired - tt.stillGood)
			assert.False(t, r.Paired(testTDL, testReceiver, testPublisher), "past lifetime")
			require.NoError(t, r.Run())
			assert.Equal(t, 6, s.totalHits(), "fetched again past lifetime")
			assert.True(t, r.Paired(testTDL, testReceiver, testPublisher), "after the fetch")
		})
	}
}

func TestStaleIfError(t *testing.T) {
	tests := []struct {
		name         string
		cacheControl string
		failure      stubResponse
		pairedAt2Min bool
	}{
		{
			name:         "stale-if-error-stands-in-after-a-500",
			cacheControl: "max-age=60, stale-if-error=600",
			failure:      stubResponse{status: http.StatusInternalServerError},
			pairedAt2Min: true,
		},
		{
			name:         "stale-if-error-stands-in-after-a-timeout",
			cacheControl: "max-age=60, stale-if-error=600",
			failure:      stubResponse{status: http.StatusOK, delay: time.Second},
			pairedAt2Min: true,
		},
		{
			name:         "without-stale-if-error-a-500-names-no-party",
			cacheControl: "max-age=60",
			failure:      stubResponse{status: http.StatusInternalServerError},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStubServer(t)
			publishPair(s, tt.cacheControl)
			r, clock := newTestReader(t, s, testReceiver)
			r.fetchTimeout = 50 * time.Millisecond
			require.NoError(t, r.Run())
			require.True(t, r.Paired(testTDL, testReceiver, testPublisher))

			s.set(publisherList, tt.failure)
			clock.advance(2 * time.Minute)
			require.NoError(t, r.Run())
			assert.Equal(t, 2, s.hitCount(publisherList), "the expired copy is fetched again")
			assert.Equal(t, tt.pairedAt2Min, r.Paired(testTDL, testReceiver, testPublisher), "within stale-if-error")

			clock.advance(10 * time.Minute)
			require.NoError(t, r.Run())
			assert.False(t, r.Paired(testTDL, testReceiver, testPublisher), "past stale-if-error")
		})
	}
}

func TestNoListDiscardsCopy(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := newStubServer(t)
			publishPair(s, "max-age=60, stale-if-error=86400")
			r, clock := newTestReader(t, s, testReceiver)
			require.NoError(t, r.Run())
			require.True(t, r.Paired(testTDL, testReceiver, testPublisher))

			// A 404 or 410 means no list at once, whatever stale-if-error
			// allowed the copy.
			s.set(publisherList, stubResponse{status: status})
			clock.advance(2 * time.Minute)
			require.NoError(t, r.Run())
			assert.False(t, r.Paired(testTDL, testReceiver, testPublisher))

			// The copy is gone, so a later failed fetch has nothing to use.
			s.set(publisherList, stubResponse{status: http.StatusInternalServerError})
			clock.advance(time.Minute)
			require.NoError(t, r.Run())
			assert.False(t, r.Paired(testTDL, testReceiver, testPublisher))
			assert.NotContains(t, r.copies, "https://"+publisherList)
		})
	}
}

func TestFailedFetchWithNoCopy(t *testing.T) {
	tests := []struct {
		name     string
		response stubResponse
	}{
		{name: "500", response: stubResponse{status: http.StatusInternalServerError, body: testReceiver + "\n"}},
		{name: "503", response: stubResponse{status: http.StatusServiceUnavailable, body: testReceiver + "\n"}},
		{name: "204", response: stubResponse{status: http.StatusNoContent}},
		{name: "403", response: stubResponse{status: http.StatusForbidden, body: testReceiver + "\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStubServer(t)
			publishPair(s)
			s.set(publisherList, tt.response)
			r, _ := newTestReader(t, s, testReceiver)
			require.NoError(t, r.Run())
			assert.False(t, r.Paired(testTDL, testReceiver, testPublisher))
		})
	}
}

func TestIndexFailureNamesNoTDL(t *testing.T) {
	s := newStubServer(t)
	publishPair(s)
	s.set(receiverIndex, stubResponse{status: http.StatusInternalServerError, body: testTDL + "\n"})
	r, _ := newTestReader(t, s, testReceiver)
	require.NoError(t, r.Run())

	assert.Equal(t, 0, s.hitCount(receiverList))
	assert.False(t, r.Paired(testTDL, testReceiver, testPublisher))
}

func TestRedirectNotFollowed(t *testing.T) {
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := newStubServer(t)
			publishPair(s)
			// The publisher's list redirects to a copy that names the
			// receiver. Following it would make a pair.
			moved := testPublisher + "/moved.txt"
			s.set(moved, ok(testReceiver+"\n"))
			s.set(publisherList, stubResponse{
				status: status,
				header: http.Header{"Location": {"https://" + moved}},
			})
			r, _ := newTestReader(t, s, testReceiver)
			require.NoError(t, r.Run())

			assert.Equal(t, 0, s.hitCount(moved), "the redirect is not followed")
			assert.False(t, r.Paired(testTDL, testReceiver, testPublisher))
		})
	}
}

func TestRedirectIsAFailedFetch(t *testing.T) {
	s := newStubServer(t)
	publishPair(s, "max-age=60, stale-if-error=600")
	r, clock := newTestReader(t, s, testReceiver)
	require.NoError(t, r.Run())

	// A redirect is a failed fetch, so stale-if-error keeps the copy, where
	// a 404 would have discarded it.
	s.set(publisherList, stubResponse{status: http.StatusFound, header: http.Header{"Location": {"https://" + testPublisher + "/"}}})
	clock.advance(2 * time.Minute)
	require.NoError(t, r.Run())
	assert.True(t, r.Paired(testTDL, testReceiver, testPublisher))
}

func TestFetchLimit(t *testing.T) {
	s := newStubServer(t)
	publishPair(s)
	slow := ok(testReceiver + "\n")
	slow.delay = time.Second
	s.set(publisherList, slow)
	r, _ := newTestReader(t, s, testReceiver)
	r.fetchTimeout = 50 * time.Millisecond

	start := time.Now()
	require.NoError(t, r.Run())
	elapsed := time.Since(start)

	assert.Less(t, elapsed, 900*time.Millisecond, "the fetch is cut off at the limit")
	assert.Equal(t, 1, s.hitCount(publisherList))
	assert.False(t, r.Paired(testTDL, testReceiver, testPublisher))
}

func TestFetchLimitDefault(t *testing.T) {
	r := newReader(&http.Client{}, nil, time.Hour, time.Now)
	assert.Equal(t, 10*time.Second, r.fetchTimeout)
}

func TestClockTicks(t *testing.T) {
	r := NewReader(&http.Client{}, nil, time.Hour)
	start := r.clockNanos.Load()
	assert.Eventually(t, func() bool { return r.clockNanos.Load() > start },
		3*clockTickMilliseconds*time.Millisecond, 10*time.Millisecond)

	r.Stop()
	select {
	case <-r.ctx.Done():
	default:
		t.Fatal("Stop did not end the clock")
	}
}

func TestBodyLimit(t *testing.T) {
	s := newStubServer(t)
	publishPair(s)
	big := make([]byte, DefaultMaxListBytes+1)
	for i := range big {
		big[i] = '#'
	}
	s.set(publisherList, ok(testReceiver+"\n"+string(big)))
	r, _ := newTestReader(t, s, testReceiver)
	require.NoError(t, r.Run())
	assert.False(t, r.Paired(testTDL, testReceiver, testPublisher))
}

func TestHTTPRefused(t *testing.T) {
	var hits int
	var mu sync.Mutex
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.Write([]byte(testReceiver + "\n"))
	}))
	defer plain.Close()

	r := newReader(plain.Client(), nil, time.Hour, time.Now)
	outcome, body, _ := r.fetch(plain.URL + "/.well-known/tdl-verify/index.txt")
	assert.Equal(t, failed, outcome)
	assert.Nil(t, body)

	outcome, _, _ = r.fetch("https://user:pass@" + testReceiver + "/.well-known/tdl-verify/index.txt")
	assert.Equal(t, failed, outcome)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 0, hits, "no request is made over http")
}

func TestHTTPTDLHasNoList(t *testing.T) {
	s := newStubServer(t)
	s.set(receiverIndex, ok("http://ex.io/eu-ads-v1.txt\n"))
	s.set(receiverList, ok(testPublisher+"\n"))
	s.set(publisherList, ok(testReceiver+"\n"))
	r, _ := newTestReader(t, s, testReceiver)
	require.NoError(t, r.Run())

	assert.Equal(t, 0, s.hitCount(receiverList))
	assert.False(t, r.Paired("http://ex.io/eu-ads-v1.txt", testReceiver, testPublisher))
}

func TestNoCredentialsSent(t *testing.T) {
	s := newStubServer(t)
	publishPair(s)

	client := s.client()
	jar := &recordingJar{}
	client.Jar = jar
	r := newReader(client, func() []string { return []string{testReceiver} }, time.Hour, time.Now)
	require.NoError(t, r.Run())

	s.mu.Lock()
	defer s.mu.Unlock()
	require.Len(t, s.headers, 3)
	for _, header := range s.headers {
		assert.Empty(t, header.Get("Cookie"))
		assert.Empty(t, header.Get("Authorization"))
	}
	assert.False(t, jar.wasUsed(), "the host's cookie jar is not used")
	assert.Same(t, jar, client.Jar, "the host's client is not changed")
}

type recordingJar struct {
	mu   sync.Mutex
	used bool
}

func (j *recordingJar) wasUsed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.used
}

func (j *recordingJar) SetCookies(_ *url.URL, _ []*http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.used = true
}

func (j *recordingJar) Cookies(_ *url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.used = true
	return []*http.Cookie{{Name: "session", Value: "secret"}}
}

// failingTransport fails the test on any request.
type failingTransport struct {
	t     *testing.T
	mu    sync.Mutex
	calls int
}

func (f *failingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	f.t.Errorf("unexpected request to %s", req.URL)
	return nil, http.ErrHandlerTimeout
}

func TestPairedDoesNoIO(t *testing.T) {
	s := newStubServer(t)
	publishPair(s, "max-age=60")
	r, clock := newTestReader(t, s, testReceiver)
	require.NoError(t, r.Run())
	before := s.totalHits()

	transport := &failingTransport{t: t}
	r.client.Transport = transport

	for i := 0; i < 1000; i++ {
		r.Paired(testTDL, testReceiver, testPublisher)
		r.Paired(testTDL, testOther, testPublisher)
		r.Paired("https://ex.io/unknown.txt", testReceiver, testPublisher)
	}
	// Past the copy's lifetime Paired reports no pair, and still fetches
	// nothing.
	clock.advance(2 * time.Minute)
	assert.False(t, r.Paired(testTDL, testReceiver, testPublisher))

	assert.Equal(t, before, s.totalHits())
	transport.mu.Lock()
	defer transport.mu.Unlock()
	assert.Equal(t, 0, transport.calls)
}

func TestNoPairsBeforeFirstRun(t *testing.T) {
	s := newStubServer(t)
	publishPair(s)
	r, _ := newTestReader(t, s, testReceiver)
	assert.False(t, r.Paired(testTDL, testReceiver, testPublisher))
	assert.Equal(t, 0, s.totalHits())
}

func TestReceiversChange(t *testing.T) {
	s := newStubServer(t)
	publishPair(s)
	domains := []string{testReceiver}
	var mu sync.Mutex
	r := newReader(s.client(), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return domains
	}, time.Hour, time.Now)
	require.NoError(t, r.Run())
	require.True(t, r.Paired(testTDL, testReceiver, testPublisher))

	mu.Lock()
	domains = nil
	mu.Unlock()
	require.NoError(t, r.Run())
	assert.False(t, r.Paired(testTDL, testReceiver, testPublisher))
	assert.Empty(t, r.copies)
}

func TestStop(t *testing.T) {
	s := newStubServer(t)
	publishPair(s)
	r, _ := newTestReader(t, s, testReceiver)
	r.Stop()
	require.NoError(t, r.Run())
	assert.Equal(t, 0, s.totalHits())
	assert.False(t, r.Paired(testTDL, testReceiver, testPublisher))
}

func TestRacePairedDuringRun(t *testing.T) {
	s := newStubServer(t)
	publishPair(s, "max-age=0")
	r := NewReader(s.client(), func() []string { return []string{testReceiver} }, time.Hour)
	defer r.Stop()

	done := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
					r.Paired(testTDL, testReceiver, testPublisher)
				}
			}
		}()
	}
	for i := 0; i < 5; i++ {
		require.NoError(t, r.Run())
	}
	close(done)
	wg.Wait()
}

func newLimitedTestReader(t *testing.T, s *stubServer, options ...Option) *Reader {
	clock := &fakeClock{now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	r := newReader(s.client(), func() []string { return []string{testReceiver} }, 24*time.Hour, clock.Now, options...)
	t.Cleanup(r.Stop)
	clock.onAdvance = r.tickClock
	s.mu.Lock()
	s.clock = clock
	s.mu.Unlock()
	return r
}

func TestListSizeLimit(t *testing.T) {
	// The publisher's list is padded with a comment so it is the largest
	// body the pair needs, and the limit decides whether it is read.
	list := testReceiver + "\n#" + strings.Repeat("x", 200) + "\n"
	tests := []struct {
		name         string
		maxListBytes int
		expected     bool
	}{
		{name: "at-the-limit", maxListBytes: len(list), expected: true},
		{name: "over-the-limit", maxListBytes: len(list) - 1, expected: false},
		{name: "default", maxListBytes: 0, expected: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStubServer(t)
			publishPair(s)
			s.set(publisherList, ok(list))
			r := newLimitedTestReader(t, s, WithLimits(tt.maxListBytes, 0))
			require.NoError(t, r.Run())
			assert.Equal(t, tt.expected, r.Paired(testTDL, testReceiver, testPublisher))
		})
	}
}

func TestFetchesPerCycleLimit(t *testing.T) {
	tests := []struct {
		name      string
		maxFetch  int
		expected  bool
		overLimit int64
	}{
		// A pair takes three fetches: the receiver's index and list, and the
		// publisher's list.
		{name: "enough", maxFetch: 3, expected: true},
		{name: "one-short", maxFetch: 2, expected: false},
		{name: "default", maxFetch: 0, expected: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStubServer(t)
			publishPair(s)
			r := newLimitedTestReader(t, s, WithLimits(0, tt.maxFetch))
			require.NoError(t, r.Run())
			assert.Equal(t, tt.expected, r.Paired(testTDL, testReceiver, testPublisher))
		})
	}
}

func TestFetchesPerCycleLimitCountsOnlyFetches(t *testing.T) {
	s := newStubServer(t)
	publishPair(s, "max-age=3600")
	r := newLimitedTestReader(t, s, WithLimits(0, 3))
	require.NoError(t, r.Run())
	require.True(t, r.Paired(testTDL, testReceiver, testPublisher))

	// The copies are within their lifetime, so the next cycle fetches
	// nothing and stays within a limit of three however often it runs.
	require.NoError(t, r.Run())
	require.NoError(t, r.Run())
	assert.True(t, r.Paired(testTDL, testReceiver, testPublisher))
}

// manyPartiesServer publishes, for testTDL, three receivers and three
// publishers that all name each other, with lists that are kept for one
// second, so that a cycle two seconds later fetches them again.
func manyPartiesServer(t *testing.T) (*stubServer, []string, []string) {
	s := newStubServer(t)
	receivers := []string{"r1.example", "r2.example", "r3.example"}
	publishers := []string{"p1.example", "p2.example", "p3.example"}
	path := "/.well-known/tdl-verify/ex.io/eu-ads-v1.txt"
	for _, r := range receivers {
		s.set(r+"/.well-known/tdl-verify/index.txt", ok(testTDL+"\n", "max-age=1"))
		s.set(r+path, ok(strings.Join(publishers, "\n")+"\n", "max-age=1"))
	}
	for _, p := range publishers {
		s.set(p+path, ok(strings.Join(receivers, "\n")+"\n", "max-age=1"))
	}
	return s, receivers, publishers
}

func pairsHeld(r *Reader, receivers, publishers []string) []string {
	var held []string
	for _, receiver := range receivers {
		for _, publisher := range publishers {
			if r.Paired(testTDL, receiver, publisher) {
				held = append(held, receiver+" "+publisher)
			}
		}
	}
	return held
}

func TestFetchLimitLeavesOutTheSameLists(t *testing.T) {
	// 3 indexes, 3 receiver lists and 3 publisher lists: a limit of 7 leaves
	// out 2 publisher lists, the last in sorted order.
	s, receivers, publishers := manyPartiesServer(t)
	clock := &fakeClock{now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	r := newReader(s.client(), func() []string { return receivers }, 24*time.Hour, clock.Now, WithLimits(0, 7))
	t.Cleanup(r.Stop)
	clock.onAdvance = r.tickClock
	var logged []string
	r.logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

	expected := []string{"r1.example p1.example", "r2.example p1.example", "r3.example p1.example"}
	for cycle := 0; cycle < 5; cycle++ {
		require.NoError(t, r.Run())
		assert.Equal(t, expected, pairsHeld(r, receivers, publishers), "cycle %d", cycle)
		clock.advance(2 * time.Second)
	}

	require.Len(t, logged, 5, "the left-out lists are logged once per cycle")
	assert.Contains(t, logged[0], "left out 2 indexes and lists")
	assert.Contains(t, logged[0], "p2.example list for "+testTDL)
	assert.Contains(t, logged[0], "p3.example list for "+testTDL)
	assert.NotContains(t, logged[0], "p1.example")

	// A new reader with the same lists and limit holds the same pairs.
	other := newReader(s.client(), func() []string { return receivers }, 24*time.Hour, clock.Now, WithLimits(0, 7))
	t.Cleanup(other.Stop)
	other.logf = func(string, ...any) {}
	require.NoError(t, other.Run())
	assert.Equal(t, expected, pairsHeld(other, receivers, publishers))
}

func TestNothingLoggedWithinTheFetchLimit(t *testing.T) {
	s, receivers, publishers := manyPartiesServer(t)
	clock := &fakeClock{now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	r := newReader(s.client(), func() []string { return receivers }, 24*time.Hour, clock.Now, WithLimits(0, 9))
	t.Cleanup(r.Stop)
	var logged []string
	r.logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	require.NoError(t, r.Run())
	assert.Len(t, pairsHeld(r, receivers, publishers), 9)
	assert.Empty(t, logged)
}
