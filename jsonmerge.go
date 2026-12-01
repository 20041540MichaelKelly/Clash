package clash

import (
	"bytes"
	"encoding/json"
	"reflect"
)

type missing struct{}

// merge3 merges JSON values three ways. Objects merge key by key; anything
// else must be changed on at most one side, or changed identically.
func merge3(b, l, r any) (any, bool) {
	switch {
	case reflect.DeepEqual(l, r):
		return l, true
	case reflect.DeepEqual(b, l):
		return r, true
	case reflect.DeepEqual(b, r):
		return l, true
	}
	bm, ok1 := b.(map[string]any)
	lm, ok2 := l.(map[string]any)
	rm, ok3 := r.(map[string]any)
	if !(ok1 && ok2 && ok3) {
		return nil, false
	}
	out := map[string]any{}
	keys := map[string]bool{}
	for _, m := range []map[string]any{bm, lm, rm} {
		for k := range m {
			keys[k] = true
		}
	}
	get := func(m map[string]any, k string) any {
		if v, ok := m[k]; ok {
			return v
		}
		return missing{}
	}
	for k := range keys {
		v, ok := merge3(get(bm, k), get(lm, k), get(rm, k))
		if !ok {
			return nil, false
		}
		if _, gone := v.(missing); !gone {
			out[k] = v
		}
	}
	return out, true
}

// MergeJSON three-way merges JSON documents such as package.json. It
// succeeds when the branches changed different keys (for example, bumped
// different dependencies), which git reports as a conflict whenever the
// lines happen to be neighbours.
func MergeJSON(base, left, right []byte) ([]byte, bool) {
	var b, l, r any
	for _, x := range []struct {
		src []byte
		dst *any
	}{{base, &b}, {left, &l}, {right, &r}} {
		d := json.NewDecoder(bytes.NewReader(x.src))
		d.UseNumber()
		if d.Decode(x.dst) != nil {
			return nil, false
		}
	}
	m, ok := merge3(b, l, r)
	if !ok {
		return nil, false
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, false
	}
	return append(out, '\n'), true
}
