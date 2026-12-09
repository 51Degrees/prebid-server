package tdl

// bitset is a set of TDL set indexes. Most hand-offs carry a handful of
// distinct TDL sets, so the first 64 fit in one word with no allocation.
type bitset struct {
	low  uint64
	high []uint64
}

func (b *bitset) add(i int) {
	if i < 64 {
		b.low |= 1 << uint(i)
		return
	}
	word := i/64 - 1
	for len(b.high) <= word {
		b.high = append(b.high, 0)
	}
	b.high[word] |= 1 << uint(i%64)
}

func (b bitset) has(i int) bool {
	if i < 64 {
		return b.low&(1<<uint(i)) != 0
	}
	word := i/64 - 1
	return word < len(b.high) && b.high[word]&(1<<uint(i%64)) != 0
}

func (b *bitset) union(o bitset) {
	b.low |= o.low
	for word, v := range o.high {
		for len(b.high) <= word {
			b.high = append(b.high, 0)
		}
		b.high[word] |= v
	}
}

func (b bitset) empty() bool {
	if b.low != 0 {
		return false
	}
	for _, v := range b.high {
		if v != 0 {
			return false
		}
	}
	return true
}

// subsetOf reports whether every index in b is in o.
func (b bitset) subsetOf(o bitset) bool {
	if b.low&^o.low != 0 {
		return false
	}
	for word, v := range b.high {
		var other uint64
		if word < len(o.high) {
			other = o.high[word]
		}
		if v&^other != 0 {
			return false
		}
	}
	return true
}

// intersect returns the indexes in both b and o.
func (b bitset) intersect(o bitset) bitset {
	out := bitset{low: b.low & o.low}
	n := min(len(b.high), len(o.high))
	for word := n - 1; word >= 0; word-- {
		if v := b.high[word] & o.high[word]; v != 0 || out.high != nil {
			if out.high == nil {
				out.high = make([]uint64, word+1)
			}
			out.high[word] = v
		}
	}
	return out
}

// key is a comparable form of the set, for map keys.
type maskKey struct {
	low  uint64
	high string
}

func (b bitset) key() maskKey {
	k := maskKey{low: b.low}
	high := b.high
	for len(high) > 0 && high[len(high)-1] == 0 {
		high = high[:len(high)-1]
	}
	if len(high) > 0 {
		buf := make([]byte, 0, len(high)*8)
		for _, v := range high {
			for shift := 0; shift < 64; shift += 8 {
				buf = append(buf, byte(v>>uint(shift)))
			}
		}
		k.high = string(buf)
	}
	return k
}
