package tdl

import (
	"bytes"
	"encoding/json"
)

// MergeJSON merges the changes a receiver made to its version of JSON data
// back into the data, keeping every element the version left out where it
// is. data is the data, which the hand-off has scanned or scans now, and
// changed is the receiver's version, from VersionJSON, after the receiver's
// changes.
//
// A change to a part that holds no left-out element is taken as it is. A
// change beside a left-out element is merged around it. Where the receiver
// replaced or deleted a container that holds a left-out element, the
// left-out element is kept in the receiver's result, the rest of the change
// is applied, and the merge counts a conflict. The result is valid JSON.
func MergeJSON(r *Receiver, data, changed []byte) (merged []byte, conflicts int, err error) {
	h := r.h
	n, err := h.scanJSONRoot(data)
	if err != nil {
		return nil, 0, err
	}
	allowed := r.allowedSets()
	if n == nil || n.mask.subsetOf(allowed) {
		return changed, 0, nil
	}
	if n.set != noSet && !allowed.has(n.set) {
		return data, 1, nil
	}
	base, removed, err := h.versionJSON(data, n, allowed)
	if err != nil {
		return nil, 0, err
	}
	if removed {
		return data, 1, nil
	}
	m := merger{h: h, allowed: allowed}
	out := m.merge(data, n, base, changed)
	return out, m.conflicts, nil
}

type merger struct {
	h         *HandOff
	allowed   bitset
	conflicts int
}

// leftOut reports whether the value of a node is itself an element the
// receiver may not get.
func (m *merger) leftOut(n *jsonNode) bool {
	return n != nil && n.set != noSet && !m.allowed.has(n.set)
}

// holdsLeftOut reports whether a node's value holds an element the
// receiver may not get, itself or below.
func (m *merger) holdsLeftOut(n *jsonNode) bool {
	return n != nil && !n.mask.subsetOf(m.allowed)
}

func (m *merger) merge(orig json.RawMessage, n *jsonNode, base, mine json.RawMessage) json.RawMessage {
	if !m.holdsLeftOut(n) {
		return mine
	}
	switch {
	case n.object != nil:
		var mineObject map[string]json.RawMessage
		if json.Unmarshal(mine, &mineObject) != nil || mineObject == nil {
			m.conflicts++
			return m.remnant(orig, n)
		}
		var baseObject map[string]json.RawMessage
		_ = json.Unmarshal(base, &baseObject)
		return m.mergeObject(n, baseObject, mineObject)
	case n.array != nil:
		var mineArray []json.RawMessage
		if json.Unmarshal(mine, &mineArray) != nil || mineArray == nil {
			m.conflicts++
			return m.remnant(orig, n)
		}
		var baseArray []json.RawMessage
		_ = json.Unmarshal(base, &baseArray)
		return m.mergeArray(n, baseArray, mineArray)
	}
	return mine
}

func (m *merger) mergeObject(n *jsonNode, base, mine map[string]json.RawMessage) json.RawMessage {
	out := make(map[string]json.RawMessage, len(mine))
	for key, value := range mine {
		out[key] = value
	}
	for key, child := range n.children {
		if !m.holdsLeftOut(child) {
			continue
		}
		origValue := n.object[key]
		if m.leftOut(child) {
			// The key isn't in the receiver's version. A key the receiver
			// added in its place can't be kept beside it.
			if _, added := mine[key]; added {
				m.conflicts++
			}
			out[key] = origValue
			continue
		}
		mineValue, kept := mine[key]
		if !kept {
			// An array whose key is gone was emptied, since an encoder that
			// omits empty values writes no key for it, and its left-out items
			// stay in it. An object whose key is gone was deleted, which the
			// left-out elements in it don't allow.
			if child.array == nil {
				m.conflicts++
			}
			out[key] = m.remnant(origValue, child)
			continue
		}
		out[key] = m.merge(origValue, child, base[key], mineValue)
	}
	h := m.h
	h.copies++
	b, _ := json.Marshal(out)
	return b
}

// mergeArray merges the receiver's changes to an array. The items of the
// version are the items of the data that aren't left out, in order. The
// version and the receiver's array are aligned on equal items, the items
// left out go back beside their neighbors, and an item that holds a
// left-out element and was changed is merged with the receiver's item in
// its place.
func (m *merger) mergeArray(n *jsonNode, base, mine []json.RawMessage) json.RawMessage {
	// origIndex maps each item of the version to its item in the data.
	origIndex := make([]int, 0, len(base))
	for i := range n.array {
		if !m.leftOut(n.items[i]) {
			origIndex = append(origIndex, i)
		}
	}
	if len(origIndex) != len(base) {
		m.conflicts++
		return m.remnantArrayWith(n, mine)
	}

	match := align(base, mine)
	out := make([]json.RawMessage, 0, len(mine)+len(n.array)-len(base))
	next := 0 // the next item of mine to emit
	emitMineUpTo := func(j int) {
		for ; next < j; next++ {
			out = append(out, mine[next])
		}
	}
	b := 0 // the next item of the version
	for i, value := range n.array {
		child := n.items[i]
		if m.leftOut(child) {
			out = append(out, value)
			continue
		}
		j := match[b]
		switch {
		case j >= 0:
			emitMineUpTo(j)
			// The receiver kept the item unchanged, so the data's item,
			// with what was left out of it, goes in its place.
			out = append(out, value)
			next = j + 1
		case m.holdsLeftOut(child):
			// The item was changed or deleted. Where the receiver has an
			// unmatched item in the same place, the two are merged.
			if next < len(mine) && unmatched(match, next) && sameGap(match, b, next) {
				out = append(out, m.merge(value, child, base[b], mine[next]))
				next++
			} else {
				m.conflicts++
				out = append(out, m.remnant(value, child))
			}
		}
		b++
	}
	emitMineUpTo(len(mine))
	m.h.copies++
	result, _ := json.Marshal(out)
	return result
}

// remnantArrayWith keeps the receiver's array and adds back every left-out
// item, for an array the merge can't align.
func (m *merger) remnantArrayWith(n *jsonNode, mine []json.RawMessage) json.RawMessage {
	out := append([]json.RawMessage(nil), mine...)
	for i, value := range n.array {
		if child := n.items[i]; m.holdsLeftOut(child) {
			out = append(out, m.remnant(value, child))
		}
	}
	b, _ := json.Marshal(out)
	return b
}

// remnant is what is kept of a value the receiver replaced or deleted: the
// elements left out of the receiver's version, in the containers that hold
// them.
func (m *merger) remnant(value json.RawMessage, n *jsonNode) json.RawMessage {
	if m.leftOut(n) {
		return value
	}
	switch {
	case n.object != nil:
		out := make(map[string]json.RawMessage)
		for key, child := range n.children {
			if m.holdsLeftOut(child) {
				out[key] = m.remnant(n.object[key], child)
			}
		}
		b, _ := json.Marshal(out)
		return b
	case n.array != nil:
		out := make([]json.RawMessage, 0)
		for i, child := range n.items {
			if m.holdsLeftOut(child) {
				out = append(out, m.remnant(n.array[i], child))
			}
		}
		b, _ := json.Marshal(out)
		return b
	}
	return value
}

// align matches the items of a to equal items of b, keeping their order,
// with the longest common subsequence. It returns, for each item of a, the
// index of its match in b, or -1.
func align(a, b []json.RawMessage) []int {
	ca := compactAll(a)
	cb := compactAll(b)
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if bytes.Equal(ca[i], cb[j]) {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	match := make([]int, len(a))
	for i := range match {
		match[i] = -1
	}
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case bytes.Equal(ca[i], cb[j]):
			match[i] = j
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			i++
		default:
			j++
		}
	}
	return match
}

func compactAll(items []json.RawMessage) [][]byte {
	out := make([][]byte, len(items))
	for i, item := range items {
		var buf bytes.Buffer
		if json.Compact(&buf, item) == nil {
			out[i] = buf.Bytes()
		} else {
			out[i] = item
		}
	}
	return out
}

// unmatched reports whether item j of the receiver's array matches no item
// of the version.
func unmatched(match []int, j int) bool {
	for _, m := range match {
		if m == j {
			return false
		}
	}
	return true
}

// sameGap reports whether item j of the receiver's array lies between the
// matches of the version's items before and after item b, so the two stand
// in the same place.
func sameGap(match []int, b, j int) bool {
	for i := b - 1; i >= 0; i-- {
		if match[i] >= 0 {
			if match[i] >= j {
				return false
			}
			break
		}
	}
	for i := b + 1; i < len(match); i++ {
		if match[i] >= 0 {
			return match[i] > j
		}
	}
	return true
}
