package health

import "strings"

// pick returns a copy of v that keeps only the listed paths.
// A path is dot-separated keys; "items[].name" applies to every element of an
// array. A path that names an object or an array keeps all of it. A key that
// is absent is skipped, a key that is present with null is kept as null, and
// when v itself is an array the paths apply to every element.
//
// The value is read as encoding/json decodes it (objects of map[string]any,
// arrays of []any), which is what fetch keeps: json.Number survives the
// projection, so an identifier above 2^53 comes back digit for digit.
func pick(v any, paths ...string) any {
	mask := parseProjection(paths)
	if list, ok := v.([]any); ok {
		out := make([]any, len(list))
		for i, element := range list {
			out[i] = mask.projectElement(element)
		}
		return out
	}
	if kept, ok := mask.project(v); ok {
		return kept
	}
	// Nothing of the listed paths is there: the copy keeps nothing.
	return map[string]any{}
}

// projection is what the paths of one tool keep below a key: the whole value,
// the listed keys of an object, or the listed keys of every element of an
// array.
type projection struct {
	whole bool                   // keep the value as it is
	array bool                   // the value is an array; items apply to each element
	items map[string]*projection // keys kept from an object, or from each element
}

// parseProjection builds the mask the paths of one tool share. A path that is
// empty or has an empty segment names no key and is ignored, so that a bad
// declaration keeps nothing instead of keeping everything.
func parseProjection(paths []string) *projection {
	root := &projection{}
	for _, path := range paths {
		root.add(path)
	}
	return root
}

// add records one path below p.
func (p *projection) add(path string) {
	current := p
	segments := strings.Split(path, ".")
	for i, segment := range segments {
		key, array := strings.CutSuffix(segment, "[]")
		if key == "" {
			return
		}
		if current.items == nil {
			current.items = make(map[string]*projection, len(segments))
		}
		child, ok := current.items[key]
		if !ok {
			child = &projection{}
			current.items[key] = child
		}
		child.array = child.array || array
		if i == len(segments)-1 {
			// The path names this key itself: keep whatever is under it.
			child.whole = true
			return
		}
		current = child
	}
}

// elements is the projection of one element of an array.
func (p *projection) elements() *projection {
	return &projection{items: p.items}
}

// project returns the part of v this projection keeps, and false when v holds
// none of it.
func (p *projection) project(v any) (any, bool) {
	if p.whole {
		return copyValue(v), true
	}
	if p.array {
		list, ok := v.([]any)
		if !ok {
			return nil, false
		}
		element := p.elements()
		out := make([]any, len(list))
		for i, item := range list {
			out[i] = element.projectElement(item)
		}
		return out, true
	}
	object, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	out := make(map[string]any, len(p.items))
	kept := false
	for key, child := range p.items {
		value, present := object[key]
		if !present {
			continue
		}
		if value == nil {
			// A key that is present with null is kept as null, also when
			// the path goes on below it: there is nothing below a null.
			out[key] = nil
			kept = true
			continue
		}
		if projected, ok := child.project(value); ok {
			out[key] = projected
			kept = true
		}
	}
	return out, kept
}

// projectElement is project for one element of an array. An element keeps its
// place even when it holds none of the listed keys, so that a projected list
// has as many items as the portal sent and total stays true.
func (p *projection) projectElement(v any) any {
	if kept, ok := p.project(v); ok {
		return kept
	}
	return map[string]any{}
}

// copyValue returns a deep copy of a value as encoding/json decodes it. A path
// that keeps an object or an array whole shares no map and no slice with the
// input, so that changing the result cannot change the operation's data.
// Scalars are returned as they are: a json.Number is a string and carries the
// digits the portal wrote.
func copyValue(v any) any {
	switch node := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(node))
		for key, value := range node {
			out[key] = copyValue(value)
		}
		return out
	case []any:
		out := make([]any, len(node))
		for i, value := range node {
			out[i] = copyValue(value)
		}
		return out
	default:
		return v
	}
}
