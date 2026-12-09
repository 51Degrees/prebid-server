package tdl

import (
	"encoding/json"
	"reflect"
	"sync"
)

// The request is held as openrtb2 structs, in which a label can live only
// in the raw JSON of an ext (see representation_test.go). A plan lists, for
// one struct type, its ext field and the fields that can hold further
// structs, so the walk visits nothing else. Plans are built once per type.

type fieldKind int

const (
	pointerToStruct fieldKind = iota
	structValue
	sliceOfStructs
	sliceOfPointers
)

type childField struct {
	index int
	kind  fieldKind
}

type typePlan struct {
	ext      int
	children []childField
}

var (
	rawMessageType = reflect.TypeOf(json.RawMessage(nil))
	plans          sync.Map
)

func planFor(t reflect.Type) *typePlan {
	if p, ok := plans.Load(t); ok {
		return p.(*typePlan)
	}
	p := &typePlan{ext: -1}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		switch {
		case f.Name == "Ext" && f.Type == rawMessageType:
			p.ext = i
		case f.Type.Kind() == reflect.Pointer && f.Type.Elem().Kind() == reflect.Struct:
			p.children = append(p.children, childField{index: i, kind: pointerToStruct})
		case f.Type.Kind() == reflect.Struct:
			p.children = append(p.children, childField{index: i, kind: structValue})
		case f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.Struct:
			p.children = append(p.children, childField{index: i, kind: sliceOfStructs})
		case f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.Pointer &&
			f.Type.Elem().Elem().Kind() == reflect.Struct:
			p.children = append(p.children, childField{index: i, kind: sliceOfPointers})
		}
	}
	actual, _ := plans.LoadOrStore(t, p)
	return actual.(*typePlan)
}

// node records where the labels are inside a struct. Only structs that hold
// a label, themselves or below, get a node.
type node struct {
	// set is the index of the struct's own TDL set, from its ext.tdl, or
	// noSet.
	set int
	// mask holds every TDL set in the struct, its own included.
	mask bitset
	// ext records the labels nested inside the struct's ext.
	ext    *jsonNode
	fields []fieldNode
}

type fieldNode struct {
	index int
	kind  fieldKind
	// child is the node of a pointer or struct value field.
	child *node
	// slice is the node of a slice field.
	slice *sliceNode
}

type sliceNode struct {
	mask  bitset
	items map[int]*node
}

// identity names a pointer or a slice by its address, so a container that
// two parts of the data share is walked and copied once.
type identity struct {
	pointer uintptr
	length  int
	typ     reflect.Type
}

func (h *HandOff) scanStruct(v reflect.Value) (*node, error) {
	plan := planFor(v.Type())
	// The node is a value until the struct is found to hold a label, so a
	// struct with none costs no allocation.
	n := node{set: noSet}
	if plan.ext >= 0 {
		ext := json.RawMessage(v.Field(plan.ext).Bytes())
		if mayHoldLabel(ext) {
			if tdls, ok := extLabel(ext); ok {
				n.set = h.setIndex(tdls)
				n.mask.add(n.set)
			}
			child, err := h.scanJSON(ext, true)
			if err != nil {
				return nil, err
			}
			if child != nil {
				n.ext = child
				n.mask.union(child.mask)
			}
		}
	}
	for _, f := range plan.children {
		field := v.Field(f.index)
		fn := fieldNode{index: f.index, kind: f.kind}
		var err error
		switch f.kind {
		case pointerToStruct:
			fn.child, err = h.scanPointer(field)
		case structValue:
			fn.child, err = h.scanStruct(field)
		case sliceOfStructs, sliceOfPointers:
			fn.slice, err = h.scanSlice(field, f.kind)
		}
		if err != nil {
			return nil, err
		}
		switch {
		case fn.child != nil:
			n.mask.union(fn.child.mask)
		case fn.slice != nil:
			n.mask.union(fn.slice.mask)
		default:
			continue
		}
		n.fields = append(n.fields, fn)
	}
	if n.set == noSet && n.ext == nil && n.fields == nil {
		return nil, nil
	}
	out := new(node)
	*out = n
	return out, nil
}

func (h *HandOff) scanPointer(p reflect.Value) (*node, error) {
	if p.IsNil() {
		return nil, nil
	}
	id := identity{pointer: p.Pointer(), typ: p.Type()}
	if n, ok := h.scanned[id]; ok {
		return n, nil
	}
	n, err := h.scanStruct(p.Elem())
	if err != nil {
		return nil, err
	}
	if n != nil {
		h.remember(id, n)
	}
	return n, nil
}

func (h *HandOff) scanSlice(s reflect.Value, kind fieldKind) (*sliceNode, error) {
	if s.Len() == 0 {
		return nil, nil
	}
	id := identity{pointer: s.Pointer(), length: s.Len(), typ: s.Type()}
	if sn, ok := h.scannedSlices[id]; ok {
		return sn, nil
	}
	var sn *sliceNode
	for i := 0; i < s.Len(); i++ {
		var child *node
		var err error
		if kind == sliceOfPointers {
			child, err = h.scanPointer(s.Index(i))
		} else {
			child, err = h.scanStruct(s.Index(i))
		}
		if err != nil {
			return nil, err
		}
		if child != nil {
			if sn == nil {
				sn = &sliceNode{items: make(map[int]*node)}
			}
			sn.items[i] = child
			sn.mask.union(child.mask)
		}
	}
	if sn != nil {
		if h.scannedSlices == nil {
			h.scannedSlices = make(map[identity]*sliceNode)
		}
		h.scannedSlices[id] = sn
	}
	return sn, nil
}

// versionKey names a container's version for the TDL sets a receiver may
// get, counting only the sets the container holds, so receivers that differ
// only in what lies elsewhere share the version.
type versionKey struct {
	id   identity
	mask maskKey
}

// versionStruct gives the struct with every element the receiver may not
// get left out, copying only the struct and the containers on the path to
// each element left out. It returns removed where the struct is itself such
// an element, and the struct itself where nothing is left out.
func (h *HandOff) versionStruct(v reflect.Value, n *node, allowed bitset) (out reflect.Value, removed bool, err error) {
	if n == nil || n.mask.subsetOf(allowed) {
		return v, false, nil
	}
	if n.set != noSet && !allowed.has(n.set) {
		return reflect.Value{}, true, nil
	}
	plan := planFor(v.Type())
	copied := reflect.New(v.Type()).Elem()
	copied.Set(v)
	h.copies++
	if n.ext != nil && !n.ext.mask.subsetOf(allowed) {
		field := copied.Field(plan.ext)
		ext, _, err := h.versionJSON(json.RawMessage(field.Bytes()), n.ext, allowed)
		if err != nil {
			return reflect.Value{}, false, err
		}
		field.SetBytes(ext)
	}
	for _, fn := range n.fields {
		field := copied.Field(fn.index)
		switch fn.kind {
		case pointerToStruct:
			p, err := h.versionPointer(field, fn.child, allowed)
			if err != nil {
				return reflect.Value{}, false, err
			}
			field.Set(p)
		case structValue:
			s, gone, err := h.versionStruct(field, fn.child, allowed)
			if err != nil {
				return reflect.Value{}, false, err
			}
			if gone {
				field.SetZero()
			} else {
				field.Set(s)
			}
		case sliceOfStructs, sliceOfPointers:
			s, err := h.versionSlice(field, fn.slice, fn.kind, allowed)
			if err != nil {
				return reflect.Value{}, false, err
			}
			field.Set(s)
		}
	}
	return copied, false, nil
}

// versionPointer gives the receiver's version of a pointer to a struct, nil
// where the struct is left out. A struct that several parts of the data
// share gets one version for each set of TDL sets allowed.
func (h *HandOff) versionPointer(p reflect.Value, n *node, allowed bitset) (reflect.Value, error) {
	if p.IsNil() || n == nil || n.mask.subsetOf(allowed) {
		return p, nil
	}
	key := versionKey{
		id:   identity{pointer: p.Pointer(), typ: p.Type()},
		mask: allowed.intersect(n.mask).key(),
	}
	if out, ok := h.versions[key]; ok {
		return out, nil
	}
	if h.versions == nil {
		h.versions = make(map[versionKey]reflect.Value)
	}
	s, gone, err := h.versionStruct(p.Elem(), n, allowed)
	if err != nil {
		return reflect.Value{}, err
	}
	out := reflect.Zero(p.Type())
	if !gone {
		out = s.Addr()
	}
	h.versions[key] = out
	return out, nil
}

func (h *HandOff) versionSlice(s reflect.Value, sn *sliceNode, kind fieldKind, allowed bitset) (reflect.Value, error) {
	if sn == nil || sn.mask.subsetOf(allowed) {
		return s, nil
	}
	key := versionKey{
		id:   identity{pointer: s.Pointer(), length: s.Len(), typ: s.Type()},
		mask: allowed.intersect(sn.mask).key(),
	}
	if out, ok := h.versions[key]; ok {
		return out, nil
	}
	if h.versions == nil {
		h.versions = make(map[versionKey]reflect.Value)
	}
	out := reflect.MakeSlice(s.Type(), 0, s.Len())
	h.copies++
	for i := 0; i < s.Len(); i++ {
		item := s.Index(i)
		if child, ok := sn.items[i]; ok {
			if kind == sliceOfPointers {
				p, err := h.versionPointer(item, child, allowed)
				if err != nil {
					return reflect.Value{}, err
				}
				if p.IsNil() {
					continue
				}
				item = p
			} else {
				v, gone, err := h.versionStruct(item, child, allowed)
				if err != nil {
					return reflect.Value{}, err
				}
				if gone {
					continue
				}
				item = v
			}
		}
		out = reflect.Append(out, item)
	}
	if out.Len() == 0 {
		out = reflect.Zero(s.Type())
	}
	h.versions[key] = out
	return out, nil
}

func (h *HandOff) remember(id identity, n *node) {
	if h.scanned == nil {
		h.scanned = make(map[identity]*node)
	}
	h.scanned[id] = n
}
