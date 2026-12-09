package verify

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxDeltaSeconds is the value RFC 9111 section 1.2.2 has a cache use for
// a delta-seconds value too large to represent.
const maxDeltaSeconds = 1 << 31

// cacheControl holds the Cache-Control directives the reader acts on. A
// directive that is absent has a negative value.
type cacheControl struct {
	noStore             bool
	noCache             bool
	invalid             bool
	maxAgeSeconds       int64
	staleIfErrorSeconds int64
}

// lifetime works out until when a copy received at receivedAt may be used,
// and until when it may stand in after a failed fetch. It follows RFC 9111
// section 4.2 for a private cache: max-age, else Expires minus Date, less
// the copy's age. A response with neither keeps the copy for
// noHeadersLifetime. no-store and no-cache allow no reuse, and a
// stale-if-error directive (RFC 5861 section 4) extends the stand-in time
// past expiry.
func lifetime(header http.Header, receivedAt time.Time, noHeadersLifetime time.Duration) (expiresAt, staleUntil time.Time) {
	control := parseCacheControl(header.Values("Cache-Control"))
	if control.noStore || control.noCache || control.invalid {
		return receivedAt, receivedAt
	}

	date := receivedAt
	if parsed, err := http.ParseTime(header.Get("Date")); err == nil {
		date = parsed
	}

	var fresh time.Duration
	switch expires := header.Values("Expires"); {
	case control.maxAgeSeconds >= 0:
		fresh = seconds(control.maxAgeSeconds)
	case len(expires) > 0:
		// An Expires that is not a valid date is a time in the past, as
		// RFC 9111 section 5.3 requires.
		parsed, err := http.ParseTime(expires[0])
		if err != nil {
			return receivedAt, receivedAt
		}
		fresh = parsed.Sub(date)
	default:
		fresh = noHeadersLifetime
	}

	// The copy's age when received is the larger of the Age header and the
	// time since Date, as in RFC 9111 section 4.2.3.
	age := receivedAt.Sub(date)
	if ageValue, ok := parseDeltaSeconds(header.Get("Age")); ok && seconds(ageValue) > age {
		age = seconds(ageValue)
	}
	if age < 0 {
		age = 0
	}

	expiresAt = receivedAt.Add(fresh - age)
	if expiresAt.Before(receivedAt) {
		expiresAt = receivedAt
	}
	staleUntil = expiresAt
	if control.staleIfErrorSeconds > 0 {
		staleUntil = expiresAt.Add(seconds(control.staleIfErrorSeconds))
	}
	return expiresAt, staleUntil
}

func parseCacheControl(values []string) cacheControl {
	control := cacheControl{maxAgeSeconds: -1, staleIfErrorSeconds: -1}
	for _, value := range values {
		for _, directive := range strings.Split(value, ",") {
			name, argument, _ := strings.Cut(strings.TrimSpace(directive), "=")
			name = strings.ToLower(strings.TrimSpace(name))
			argument = strings.Trim(strings.TrimSpace(argument), `"`)
			switch name {
			case "no-store":
				control.noStore = true
			case "no-cache":
				control.noCache = true
			case "max-age":
				// The first occurrence is used, and one that is not a
				// delta-seconds value makes the copy stale, as RFC 9111
				// section 4.2.1 advises.
				if control.maxAgeSeconds < 0 {
					parsed, ok := parseDeltaSeconds(argument)
					control.maxAgeSeconds = parsed
					control.invalid = control.invalid || !ok
				}
			case "stale-if-error":
				if control.staleIfErrorSeconds < 0 {
					if parsed, ok := parseDeltaSeconds(argument); ok {
						control.staleIfErrorSeconds = parsed
					}
				}
			}
		}
	}
	return control
}

// parseDeltaSeconds reads a delta-seconds value (RFC 9111 section 1.2.2),
// taking a value too large to represent as maxDeltaSeconds.
func parseDeltaSeconds(s string) (int64, bool) {
	if s == "" {
		return -1, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return -1, false
		}
	}
	parsed, err := strconv.ParseInt(s, 10, 64)
	if err != nil || parsed > maxDeltaSeconds {
		return maxDeltaSeconds, true
	}
	return parsed, true
}

func seconds(n int64) time.Duration {
	return time.Duration(n) * time.Second
}
