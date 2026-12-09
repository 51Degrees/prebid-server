package tdl

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
)

// labelKey is the key that carries the TDLs of an element, either on the
// element itself or in the element's ext.
const labelKey = "tdl"

// extKey is the key of an element's extension object.
const extKey = "ext"

var (
	quotedLabelKey = []byte(`"tdl"`)
	// A JSON key can spell any of its letters as a \u escape, which a decoder
	// reads as the plain letter, so a tdl key written that way holds one of
	// these.
	escapedLabelLetters = [][]byte{
		[]byte(`t`), []byte(`d`), []byte(`l`), []byte(`l`),
	}
)

// MayHoldLabel reports whether JSON bytes might hold a tdl key, by a byte
// search. It never misses one, so false means the bytes hold no label and
// need no parsing.
func MayHoldLabel(b []byte) bool {
	return mayHoldLabel(b)
}

func mayHoldLabel(b []byte) bool {
	if bytes.Contains(b, quotedLabelKey) {
		return true
	}
	if bytes.IndexByte(b, '\\') < 0 {
		return false
	}
	for _, escaped := range escapedLabelLetters {
		if bytes.Contains(b, escaped) {
			return true
		}
	}
	return false
}

// tdlsOf reads the value of a tdl key, which is an array of TDLs or a single
// TDL. Values that aren't non-empty strings carry no TDL. The TDLs are
// returned sorted, with duplicates removed.
func tdlsOf(raw json.RawMessage) []string {
	var list []any
	if err := json.Unmarshal(raw, &list); err != nil {
		var single string
		if err := json.Unmarshal(raw, &single); err != nil || single == "" {
			return nil
		}
		return []string{single}
	}
	tdls := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok && s != "" {
			tdls = append(tdls, s)
		}
	}
	sort.Strings(tdls)
	return compact(tdls)
}

func compact(sorted []string) []string {
	if len(sorted) < 2 {
		return sorted
	}
	out := sorted[:1]
	for _, s := range sorted[1:] {
		if s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	return out
}

// setKey is the map key of a sorted set of TDLs.
func setKey(tdls []string) string {
	return strings.Join(tdls, "\n")
}
