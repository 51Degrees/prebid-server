package verify

import (
	"bufio"
	"bytes"
	"net/url"
	"strings"

	"golang.org/x/net/idna"
)

// wellKnownPath is where TDL Verify places a party's index and lists.
const wellKnownPath = "/.well-known/tdl-verify/"

// indexFileName is the name of a party's index under wellKnownPath. A TDL
// whose host is this name has no list, so no list's address meets the index.
const indexFileName = "index.txt"

const httpsPrefix = "https://"

// dotSegments are the path segments a client removes or rewrites before it
// sends a request, which could move a list's address out of wellKnownPath.
// They are compared in lower case.
var dotSegments = map[string]struct{}{
	".": {}, "..": {}, "%2e": {}, "%2e%2e": {}, ".%2e": {}, "%2e.": {},
}

// isDomainName reports whether s is a domain name a party can publish lists
// on, written in lower case ASCII with two or more labels, no port and no
// trailing dot. An internationalized name is written in its xn-- form.
func isDomainName(s string) bool {
	if len(s) == 0 || len(s) > 253 {
		return false
	}
	labels := 0
	for start := 0; start <= len(s); {
		end := strings.IndexByte(s[start:], '.')
		if end < 0 {
			end = len(s)
		} else {
			end += start
		}
		if !isLabel(s[start:end]) {
			return false
		}
		labels++
		start = end + 1
	}
	return labels >= 2
}

func isLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 {
		return false
	}
	for i := 0; i < len(label); i++ {
		c := label[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '-' && i > 0 && i < len(label)-1:
		default:
			return false
		}
	}
	return true
}

// canonicalTDL returns the TDL with its host in lower case and the rest as
// written, and false where the TDL has no list. Only an https URL with no
// user name, password, query or fragment, whose host is not index.txt, and
// with no dot segment in its path, has a list. The raw text is checked
// before parsing, because a URL parser drops or rewrites characters that
// could move a list's address out of the well-known path.
func canonicalTDL(raw string) (string, bool) {
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c == '\\' || c <= ' ' || c == 0x7f {
			return "", false
		}
	}
	if len(raw) <= len(httpsPrefix) ||
		!strings.EqualFold(raw[:len(httpsPrefix)], httpsPrefix) ||
		strings.ContainsAny(raw, "?#") {
		return "", false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil {
		return "", false
	}
	rest := raw[len(httpsPrefix):]
	rawHost, path := rest, ""
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		rawHost, path = rest[:slash], rest[slash:]
	}
	if rawHost == "" {
		return "", false
	}
	for _, segment := range strings.Split(path, "/") {
		if _, dot := dotSegments[strings.ToLower(segment)]; dot {
			return "", false
		}
	}
	host := strings.ToLower(rawHost)
	if !isASCII(rawHost) {
		ascii, err := idna.Lookup.ToASCII(parsed.Hostname())
		if err != nil {
			return "", false
		}
		host = ascii
		if port := parsed.Port(); port != "" {
			host += ":" + port
		}
	}
	if host == indexFileName {
		return "", false
	}
	return httpsPrefix + host + path, true
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// indexURL is the address of a party's index.
func indexURL(domain string) string {
	return httpsPrefix + domain + wellKnownPath + indexFileName
}

// listURL is the address of a party's list for a TDL already made
// canonical by canonicalTDL.
func listURL(domain, tdl string) string {
	return httpsPrefix + domain + wellKnownPath + tdl[len(httpsPrefix):]
}

// parseList returns the domains a list names, in lower case and without
// repeats. Blank lines, anything from a # to the end of a line, white space
// around a line, and any line that is not a domain name are ignored.
func parseList(body []byte) []string {
	return parseLines(body, func(line string) (string, bool) {
		line = strings.ToLower(line)
		return line, isDomainName(line)
	})
}

// parseIndex returns the TDLs an index names, in canonical form and without
// repeats, up to maxTDLsPerIndex. It ignores what parseList ignores, and
// any line that is not a TDL that has a list.
func parseIndex(body []byte) []string {
	tdls := parseLines(body, canonicalTDL)
	if len(tdls) > maxTDLsPerIndex {
		tdls = tdls[:maxTDLsPerIndex]
	}
	return tdls
}

func parseLines(body []byte, accept func(string) (string, bool)) []string {
	var out []string
	seen := make(map[string]struct{})
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 4096), maxBodyBytes)
	for scanner.Scan() {
		line := scanner.Text()
		if hash := strings.IndexByte(line, '#'); hash >= 0 {
			line = line[:hash]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		value, ok := accept(line)
		if !ok {
			continue
		}
		if _, repeat := seen[value]; repeat {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}
