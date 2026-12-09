package verify

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCanonicalTDL(t *testing.T) {
	tests := []struct {
		name     string
		tdl      string
		expected string
		hasList  bool
	}{
		{name: "plain", tdl: "https://ex.io/eu-ads-v1.txt", expected: "https://ex.io/eu-ads-v1.txt", hasList: true},
		{name: "host-lowered-path-kept", tdl: "HTTPS://Ex.IO/EU-ads.txt", expected: "https://ex.io/EU-ads.txt", hasList: true},
		{name: "port-kept", tdl: "https://ex.io:8443/a.txt", expected: "https://ex.io:8443/a.txt", hasList: true},
		{name: "idn-host", tdl: "https://exämple.io/a.txt", expected: "https://xn--exmple-cua.io/a.txt", hasList: true},
		{name: "http", tdl: "http://ex.io/a.txt"},
		{name: "user", tdl: "https://u:p@ex.io/a.txt"},
		{name: "query", tdl: "https://ex.io/a.txt?v=1"},
		{name: "fragment", tdl: "https://ex.io/a.txt#x"},
		{name: "index-host", tdl: "https://index.txt/a.txt"},
		{name: "dot-segment", tdl: "https://ex.io/./a.txt"},
		{name: "dot-dot-segment", tdl: "https://ex.io/../a.txt"},
		{name: "encoded-dot-dot", tdl: "https://ex.io/%2E%2e/a.txt"},
		{name: "backslash", tdl: `https://ex.io\..\a.txt`},
		{name: "space", tdl: "https://ex.io/a b.txt"},
		{name: "no-host", tdl: "https:///a.txt"},
		{name: "empty", tdl: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			canonical, hasList := canonicalTDL(tt.tdl)
			assert.Equal(t, tt.hasList, hasList)
			assert.Equal(t, tt.expected, canonical)
		})
	}
}

func TestListAndIndexURL(t *testing.T) {
	assert.Equal(t, "https://ssp.example/.well-known/tdl-verify/ex.io/eu-ads-v1.txt",
		listURL("ssp.example", "https://ex.io/eu-ads-v1.txt"))
	assert.Equal(t, "https://ssp.example/.well-known/tdl-verify/index.txt", indexURL("ssp.example"))
}

func TestParseList(t *testing.T) {
	body := []byte("# parties\n" +
		"ssp.example\n" +
		"  Exchange.Example  # trailing comment\r\n" +
		"\n" +
		"not a domain\n" +
		"localhost\n" +
		"ssp.example:443\n" +
		"trailing.example.\n" +
		"xn--exmple-cua.io\n" +
		"ssp.example\n")
	assert.Equal(t, []string{"ssp.example", "exchange.example", "xn--exmple-cua.io"}, parseList(body))
}

func TestParseIndex(t *testing.T) {
	body := []byte("# TDLs\n" +
		"https://ex.io/eu-ads-v1.txt\n" +
		"https://Ex.io/eu-meta-v3.txt   # comment\n" +
		"http://ex.io/plain.txt\n" +
		"https://ex.io/eu-ads-v1.txt\n" +
		"nonsense\n")
	assert.Equal(t, []string{"https://ex.io/eu-ads-v1.txt", "https://ex.io/eu-meta-v3.txt"}, parseIndex(body))
}

func TestParseIndexLimit(t *testing.T) {
	var body []byte
	for i := 0; i < maxTDLsPerIndex+5; i++ {
		body = append(body, []byte("https://ex.io/"+string(rune('a'+i%26))+string(rune('a'+i/26))+".txt\n")...)
	}
	assert.Len(t, parseIndex(body), maxTDLsPerIndex)
}

func TestIsDomainName(t *testing.T) {
	tests := []struct {
		domain   string
		expected bool
	}{
		{"ssp.example", true},
		{"a.b.c.example", true},
		{"xn--exmple-cua.io", true},
		{"example", false},
		{"Ssp.example", false},
		{"ssp.example.", false},
		{"-ssp.example", false},
		{"ssp-.example", false},
		{"ssp..example", false},
		{"ssp.example:80", false},
		{"", false},
	}
	for _, tt := range tests {
		t.Run(tt.domain, func(t *testing.T) {
			assert.Equal(t, tt.expected, isDomainName(tt.domain))
		})
	}
}
