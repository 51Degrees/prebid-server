package tdl

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMergeJSON(t *testing.T) {
	const data = `{"site":{"page":"p","publisher":{"domain":"publisher.example"}},` +
		`"user":{"id":"u","eids":[{"source":"51degrees.com","ext":{"tdl":["https://ex.io/a.txt"]}},{"source":"id5-sync.com"}]}}`

	testCases := []struct {
		name              string
		change            func(version string) string
		expected          string
		expectedConflicts int
	}{
		{
			name: "plain-change",
			change: func(string) string {
				return `{"site":{"page":"changed","publisher":{"domain":"publisher.example"}},"user":{"id":"u","eids":[{"source":"id5-sync.com"}]}}`
			},
			expected: `{"site":{"page":"changed","publisher":{"domain":"publisher.example"}},` +
				`"user":{"id":"u","eids":[{"source":"51degrees.com","ext":{"tdl":["https://ex.io/a.txt"]}},{"source":"id5-sync.com"}]}}`,
		},
		{
			name: "change-beside-a-left-out-element",
			change: func(string) string {
				return `{"site":{"page":"p","publisher":{"domain":"publisher.example"}},"user":{"id":"u","eids":[{"source":"id5-sync.com","uids":[{"id":"y"}]},{"source":"new.example"}]}}`
			},
			expected: `{"site":{"page":"p","publisher":{"domain":"publisher.example"}},` +
				`"user":{"id":"u","eids":[{"source":"51degrees.com","ext":{"tdl":["https://ex.io/a.txt"]}},{"source":"id5-sync.com","uids":[{"id":"y"}]},{"source":"new.example"}]}}`,
		},
		{
			name: "user-replaced-without-its-eids-array",
			change: func(string) string {
				return `{"site":{"page":"p","publisher":{"domain":"publisher.example"}},"user":{"id":"new"}}`
			},
			expected: `{"site":{"page":"p","publisher":{"domain":"publisher.example"}},` +
				`"user":{"id":"new","eids":[{"source":"51degrees.com","ext":{"tdl":["https://ex.io/a.txt"]}}]}}`,
		},
		{
			name: "deletion-beside-a-left-out-element",
			change: func(string) string {
				return `{"site":{"page":"p","publisher":{"domain":"publisher.example"}},"user":{"id":"u","eids":[]}}`
			},
			expected: `{"site":{"page":"p","publisher":{"domain":"publisher.example"}},` +
				`"user":{"id":"u","eids":[{"source":"51degrees.com","ext":{"tdl":["https://ex.io/a.txt"]}}]}}`,
		},
		{
			name: "array-emptied-and-its-key-omitted",
			change: func(string) string {
				return `{"site":{"page":"p","publisher":{"domain":"publisher.example"}},"user":{"id":"u"}}`
			},
			expected: `{"site":{"page":"p","publisher":{"domain":"publisher.example"}},` +
				`"user":{"id":"u","eids":[{"source":"51degrees.com","ext":{"tdl":["https://ex.io/a.txt"]}}]}}`,
		},
		{
			name: "deletion-of-a-container-holding-a-left-out-element",
			change: func(string) string {
				return `{"site":{"page":"p","publisher":{"domain":"publisher.example"}}}`
			},
			expected: `{"site":{"page":"p","publisher":{"domain":"publisher.example"}},` +
				`"user":{"eids":[{"source":"51degrees.com","ext":{"tdl":["https://ex.io/a.txt"]}}]}}`,
			expectedConflicts: 1,
		},
		{
			name:     "no-change",
			change:   func(version string) string { return version },
			expected: data,
		},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			h := NewHandOff(stubPairs{}, publisher)
			r := h.Receiver(otherSSP)
			version, err := VersionJSON(r, []byte(data))
			require.NoError(t, err)
			require.NotContains(t, string(version), "51degrees.com")

			merged, conflicts, err := MergeJSON(r, []byte(data), []byte(test.change(string(version))))
			require.NoError(t, err)
			assert.JSONEq(t, test.expected, string(merged))
			assert.Equal(t, test.expectedConflicts, conflicts)
		})
	}
}

func TestMergeJSONPairedReceiverTakesChange(t *testing.T) {
	data := []byte(`{"user":{"eids":[{"source":"a","ext":{"tdl":["` + tdlA + `"]}}]}}`)
	changed := []byte(`{"user":{"eids":[]}}`)
	h := NewHandOff(stubPairs{tdlA: {pairedSSP}}, publisher)

	merged, conflicts, err := MergeJSON(h.Receiver(pairedSSP), data, changed)
	require.NoError(t, err)
	assert.Equal(t, changed, merged)
	assert.Zero(t, conflicts)
}

func TestMergeJSONReplacedContainer(t *testing.T) {
	data := []byte(`{"site":{"publisher":{"domain":"publisher.example"}},` +
		`"user":{"ext":{"data":{"seg":{"id":"1","ext":{"tdl":["` + tdlA + `"]}},"keep":1}}}}`)
	h := NewHandOff(stubPairs{}, publisher)
	r := h.Receiver(otherSSP)
	version, err := VersionJSON(r, data)
	require.NoError(t, err)
	assert.JSONEq(t, `{"site":{"publisher":{"domain":"publisher.example"}},"user":{"ext":{"data":{"keep":1}}}}`, string(version))

	// The module replaces user.ext, whose data object holds the left-out
	// segment. The segment is kept and the rest of the change applied.
	changed := []byte(`{"site":{"publisher":{"domain":"publisher.example"}},"user":{"ext":{"replaced":true}}}`)
	merged, conflicts, err := MergeJSON(r, data, changed)
	require.NoError(t, err)
	assert.JSONEq(t, `{"site":{"publisher":{"domain":"publisher.example"}},`+
		`"user":{"ext":{"replaced":true,"data":{"seg":{"id":"1","ext":{"tdl":["`+tdlA+`"]}}}}}}`, string(merged))
	assert.Equal(t, 1, conflicts)
}
