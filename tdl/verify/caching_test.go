package verify

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestLifetime(t *testing.T) {
	received := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	noHeaders := 24 * time.Hour
	httpDate := func(d time.Duration) string { return received.Add(d).Format(http.TimeFormat) }

	tests := []struct {
		name          string
		header        http.Header
		expectedFresh time.Duration
		expectedStale time.Duration
	}{
		{
			name:          "no-caching-headers",
			header:        http.Header{},
			expectedFresh: 24 * time.Hour,
			expectedStale: 24 * time.Hour,
		},
		{
			name:          "max-age-shorter-than-24-hours",
			header:        http.Header{"Cache-Control": {"max-age=3600"}},
			expectedFresh: time.Hour,
			expectedStale: time.Hour,
		},
		{
			name:          "max-age-longer-than-24-hours",
			header:        http.Header{"Cache-Control": {"public, max-age=172800"}},
			expectedFresh: 48 * time.Hour,
			expectedStale: 48 * time.Hour,
		},
		{
			name:          "cache-control-without-lifetime",
			header:        http.Header{"Cache-Control": {"public"}},
			expectedFresh: 24 * time.Hour,
			expectedStale: 24 * time.Hour,
		},
		{
			name:          "stale-if-error",
			header:        http.Header{"Cache-Control": {"max-age=600, stale-if-error=3600"}},
			expectedFresh: 10 * time.Minute,
			expectedStale: 70 * time.Minute,
		},
		{
			name:          "stale-if-error-without-max-age",
			header:        http.Header{"Cache-Control": {"stale-if-error=60"}},
			expectedFresh: 24 * time.Hour,
			expectedStale: 24*time.Hour + time.Minute,
		},
		{
			name:          "max-age-wins-over-expires",
			header:        http.Header{"Cache-Control": {"max-age=60"}, "Expires": {httpDate(time.Hour)}},
			expectedFresh: time.Minute,
			expectedStale: time.Minute,
		},
		{
			name:          "expires-minus-date",
			header:        http.Header{"Date": {httpDate(-time.Hour)}, "Expires": {httpDate(time.Hour)}},
			expectedFresh: time.Hour,
			expectedStale: time.Hour,
		},
		{
			name:          "expires-without-date",
			header:        http.Header{"Expires": {httpDate(2 * time.Hour)}},
			expectedFresh: 2 * time.Hour,
			expectedStale: 2 * time.Hour,
		},
		{
			name:   "expires-invalid",
			header: http.Header{"Expires": {"0"}},
		},
		{
			name:          "age-counts-against-max-age",
			header:        http.Header{"Cache-Control": {"max-age=3600"}, "Age": {"600"}},
			expectedFresh: 50 * time.Minute,
			expectedStale: 50 * time.Minute,
		},
		{
			name:   "age-beyond-max-age",
			header: http.Header{"Cache-Control": {"max-age=60"}, "Age": {"600"}},
		},
		{
			name:   "no-store",
			header: http.Header{"Cache-Control": {"no-store, stale-if-error=3600"}},
		},
		{
			name:   "no-cache",
			header: http.Header{"Cache-Control": {"no-cache, max-age=3600"}},
		},
		{
			name:   "max-age-invalid",
			header: http.Header{"Cache-Control": {"max-age=soon"}},
		},
		{
			name:          "max-age-first-occurrence",
			header:        http.Header{"Cache-Control": {"max-age=60", "max-age=3600"}},
			expectedFresh: time.Minute,
			expectedStale: time.Minute,
		},
		{
			name:          "max-age-quoted",
			header:        http.Header{"Cache-Control": {`max-age="120"`}},
			expectedFresh: 2 * time.Minute,
			expectedStale: 2 * time.Minute,
		},
		{
			name:          "max-age-overflow",
			header:        http.Header{"Cache-Control": {"max-age=99999999999999999999"}},
			expectedFresh: maxDeltaSeconds * time.Second,
			expectedStale: maxDeltaSeconds * time.Second,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expiresAt, staleUntil := lifetime(tt.header, received, noHeaders)
			assert.Equal(t, tt.expectedFresh, expiresAt.Sub(received), "fresh")
			assert.Equal(t, tt.expectedStale, staleUntil.Sub(received), "stale")
		})
	}
}
