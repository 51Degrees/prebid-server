package tdl

import (
	"bytes"
	"encoding/json"
	"errors"
)

// jsonNode records where the labels are inside a JSON value. Only values
// that hold a label, themselves or below, get a node.
type jsonNode struct {
	// set is the index of the value's own TDL set, or noSet.
	set int
	// mask holds every TDL set in the value, its own included.
	mask bitset
	// object or array is the parsed value, kept so a version needs no
	// second parse.
	object   map[string]json.RawMessage
	array    []json.RawMessage
	children map[string]*jsonNode
	items    map[int]*jsonNode
}

const noSet = -1

var errNotJSON = errors.New("tdl: data that may hold a label is not valid JSON")

// scanJSON finds the labels in a JSON value. An object's own TDLs are those
// in its tdl key and in its ext's tdl key. With asExt, the value is the ext
// of an element, whose tdl key labels the element and not the ext, so it is
// left to the caller.
func (h *HandOff) scanJSON(raw json.RawMessage, asExt bool) (*jsonNode, error) {
	if !mayHoldLabel(raw) {
		return nil, nil
	}
	trimmed := bytes.TrimLeft(raw, " \t\r\n")
	if len(trimmed) == 0 {
		return nil, nil
	}
	switch trimmed[0] {
	case '{':
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil {
			return nil, errNotJSON
		}
		return h.scanObject(object, asExt)
	case '[':
		var array []json.RawMessage
		if err := json.Unmarshal(raw, &array); err != nil {
			return nil, errNotJSON
		}
		n := &jsonNode{set: noSet, array: array}
		for i, item := range array {
			child, err := h.scanJSON(item, false)
			if err != nil {
				return nil, err
			}
			if child != nil {
				if n.items == nil {
					n.items = make(map[int]*jsonNode)
				}
				n.items[i] = child
				n.mask.union(child.mask)
			}
		}
		if n.items == nil {
			return nil, nil
		}
		return n, nil
	default:
		if !json.Valid(raw) {
			return nil, errNotJSON
		}
		return nil, nil
	}
}

func (h *HandOff) scanObject(object map[string]json.RawMessage, asExt bool) (*jsonNode, error) {
	n := &jsonNode{set: noSet, object: object}
	var own []string
	if !asExt {
		if raw, ok := object[labelKey]; ok {
			own = append(own, tdlsOf(raw)...)
		}
	}
	for key, raw := range object {
		// The tdl key holds TDLs, not elements. In an ext it labels the
		// element that holds the ext.
		if key == labelKey {
			continue
		}
		isExt := key == extKey
		if isExt {
			if tdls, ok := extLabel(raw); ok {
				own = append(own, tdls...)
			}
		}
		child, err := h.scanJSON(raw, isExt)
		if err != nil {
			return nil, err
		}
		if child != nil {
			if n.children == nil {
				n.children = make(map[string]*jsonNode)
			}
			n.children[key] = child
			n.mask.union(child.mask)
		}
	}
	if len(own) > 0 {
		n.set = h.setIndex(own)
		n.mask.add(n.set)
	}
	if n.set == noSet && n.children == nil {
		return nil, nil
	}
	return n, nil
}

// extLabel reads the tdl key of an ext, the label of the element that
// holds the ext.
func extLabel(ext json.RawMessage) ([]string, bool) {
	if !mayHoldLabel(ext) {
		return nil, false
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(ext, &object); err != nil {
		return nil, false
	}
	raw, ok := object[labelKey]
	if !ok {
		return nil, false
	}
	tdls := tdlsOf(raw)
	return tdls, len(tdls) > 0
}

// versionJSON gives the value with every element the receiver may not get
// left out. It returns the value itself where nothing is left out, and
// removed where the value is itself such an element.
func (h *HandOff) versionJSON(raw json.RawMessage, n *jsonNode, allowed bitset) (out json.RawMessage, removed bool, err error) {
	if n == nil || n.mask.subsetOf(allowed) {
		return raw, false, nil
	}
	if n.set != noSet && !allowed.has(n.set) {
		return nil, true, nil
	}
	if n.object != nil {
		object := make(map[string]json.RawMessage, len(n.object))
		for key, value := range n.object {
			object[key] = value
		}
		for key, child := range n.children {
			value, gone, err := h.versionJSON(n.object[key], child, allowed)
			if err != nil {
				return nil, false, err
			}
			if gone {
				delete(object, key)
			} else {
				object[key] = value
			}
		}
		h.copies++
		b, err := json.Marshal(object)
		return b, false, err
	}
	array := make([]json.RawMessage, 0, len(n.array))
	for i, value := range n.array {
		if child, ok := n.items[i]; ok {
			kept, gone, err := h.versionJSON(value, child, allowed)
			if err != nil {
				return nil, false, err
			}
			if gone {
				continue
			}
			value = kept
		}
		array = append(array, value)
	}
	h.copies++
	b, err := json.Marshal(array)
	return b, false, err
}
