package verify

import (
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"
)

const benchmarkTDL = "https://ex.io/eu-ads-v1.txt"

// benchmarkReader holds pairs for 8 receivers and 2 TDLs, each receiver
// paired with 1,000 publishers per TDL, as one refresh cycle would leave
// them.
func benchmarkReader() *Reader {
	r := newReader(&http.Client{}, nil, time.Hour, time.Now)
	set := &pairSet{pairs: make(map[pairKey]int64)}
	for _, tdl := range []string{benchmarkTDL, "https://ex.io/eu-meta-v3.txt"} {
		for receiver := 0; receiver < 8; receiver++ {
			for publisher := 0; publisher < 1000; publisher++ {
				key := pairKey{tdl, fmt.Sprintf("bidder%d.example", receiver), fmt.Sprintf("publisher%d.example", publisher)}
				set.pairs[key] = math.MaxInt64
			}
		}
	}
	r.pairs.Store(set)
	return r
}

func BenchmarkPaired(b *testing.B) {
	r := benchmarkReader()
	empty := newReader(&http.Client{}, nil, time.Hour, time.Now)
	cases := []struct {
		name      string
		reader    *Reader
		tdl       string
		receiver  string
		publisher string
	}{
		{name: "paired", reader: r, tdl: benchmarkTDL, receiver: "bidder3.example", publisher: "publisher500.example"},
		{name: "not-paired", reader: r, tdl: benchmarkTDL, receiver: "bidder3.example", publisher: "unknown.example"},
		{name: "upper-case-input", reader: r, tdl: "HTTPS://EX.IO/eu-ads-v1.txt", receiver: "Bidder3.Example", publisher: "Publisher500.Example"},
		{name: "no-pairs-held", reader: empty, tdl: benchmarkTDL, receiver: "bidder3.example", publisher: "publisher500.example"},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				c.reader.Paired(c.tdl, c.receiver, c.publisher)
			}
		})
	}
}

func BenchmarkPairedParallel(b *testing.B) {
	r := benchmarkReader()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			r.Paired(benchmarkTDL, "bidder3.example", "publisher500.example")
		}
	})
}
