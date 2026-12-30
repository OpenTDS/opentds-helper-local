package ddb

import (
	"encoding/base64"
	"fmt"

	"helperapi/internal/jsonx"
)

// ToWire is the DynamoDB JSON form of a value ({"S": "..."} etc.).
func ToWire(a *AV) *jsonx.Obj {
	switch a.K {
	case KS:
		return jsonx.O("S", a.S)
	case KN:
		return jsonx.O("N", a.S)
	case KB:
		return jsonx.O("B", base64.StdEncoding.EncodeToString(a.B))
	case KBOOL:
		return jsonx.O("BOOL", a.Bool)
	case KNULL:
		return jsonx.O("NULL", true)
	case KM:
		return jsonx.O("M", MapToWire(a.M))
	case KL:
		arr := make([]any, len(a.L))
		for i, x := range a.L {
			arr[i] = ToWire(x)
		}
		return jsonx.O("L", arr)
	case KSS, KNS:
		arr := make([]any, len(a.SS))
		for i, s := range a.SS {
			arr[i] = s
		}
		return jsonx.O(a.K.String(), arr)
	case KBS:
		arr := make([]any, len(a.BS))
		for i, b := range a.BS {
			arr[i] = base64.StdEncoding.EncodeToString(b)
		}
		return jsonx.O("BS", arr)
	}
	return jsonx.O("NULL", true)
}

// MapToWire converts an item.
func MapToWire(m *Map) *jsonx.Obj {
	o := jsonx.O()
	for _, k := range m.keys {
		o.Set(k, ToWire(m.m[k]))
	}
	return o
}

// FromWire parses the DynamoDB JSON form.
func FromWire(v any) (*AV, error) {
	o, ok := v.(*jsonx.Obj)
	if !ok || o.Len() != 1 {
		return nil, fmt.Errorf("attribute value must be an object with one type key")
	}
	t := o.Keys()[0]
	x := o.V(t)
	switch t {
	case "S":
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("S must be a string")
		}
		return S(s), nil
	case "N":
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("N must be a string")
		}
		n, err := NormalizeNumber(s)
		if err != nil {
			return nil, err
		}
		return &AV{K: KN, S: n}, nil
	case "B":
		s, _ := x.(string)
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, err
		}
		return Bin(b), nil
	case "BOOL":
		b, _ := x.(bool)
		return Bool(b), nil
	case "NULL":
		return Null(), nil
	case "M":
		m, err := MapFromWire(x)
		if err != nil {
			return nil, err
		}
		return M(m), nil
	case "L":
		arr, _ := x.([]any)
		out := make([]*AV, 0, len(arr))
		for _, e := range arr {
			a, err := FromWire(e)
			if err != nil {
				return nil, err
			}
			out = append(out, a)
		}
		return L(out...), nil
	case "SS", "NS", "BS":
		arr, _ := x.([]any)
		a := &AV{K: map[string]Kind{"SS": KSS, "NS": KNS, "BS": KBS}[t]}
		for _, e := range arr {
			s, _ := e.(string)
			if t == "BS" {
				b, err := base64.StdEncoding.DecodeString(s)
				if err != nil {
					return nil, err
				}
				a.BS = append(a.BS, b)
			} else {
				a.SS = append(a.SS, s)
			}
		}
		if err := validateValue(a, ""); err != nil {
			return nil, err
		}
		return a, nil
	}
	return nil, fmt.Errorf("unknown attribute type %q", t)
}

// MapFromWire parses an item.
func MapFromWire(v any) (*Map, error) {
	o, ok := v.(*jsonx.Obj)
	if !ok {
		return nil, fmt.Errorf("item must be an object")
	}
	m := NewMap()
	for _, k := range o.Keys() {
		a, err := FromWire(o.V(k))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		m.Set(k, a)
	}
	return m, nil
}

// Export returns every table's items in DynamoDB JSON.
func (db *DB) Export() *jsonx.Obj {
	out := jsonx.O()
	for _, name := range db.TableNames() {
		items, _ := db.Scan(ScanInput{Table: name})
		arr := make([]any, len(items))
		for i, it := range items {
			arr[i] = MapToWire(it)
		}
		out.Set(name, arr)
	}
	return out
}

// Import replaces the items of every table named in data (tables must exist).
func (db *DB) Import(data *jsonx.Obj) error {
	staged := map[string][]*Map{}
	for _, name := range data.Keys() {
		t := db.Table(name)
		if t == nil {
			continue // a table this build does not have
		}
		arr, ok := data.V(name).([]any)
		if !ok {
			return fmt.Errorf("table %s: items must be an array", name)
		}
		for i, raw := range arr {
			it, err := MapFromWire(raw)
			if err != nil {
				return fmt.Errorf("table %s item %d: %w", name, i+1, err)
			}
			if err := t.checkKey(it, false); err != nil {
				return fmt.Errorf("table %s item %d: %v", name, i+1, err)
			}
			staged[name] = append(staged[name], it)
		}
	}
	for _, name := range db.TableNames() {
		items, ok := staged[name]
		if !ok && !data.Has(name) {
			continue
		}
		t := db.Table(name)
		t.mu.Lock()
		t.parts = map[string]*partition{}
		for _, g := range t.gsi {
			g.parts = map[string]*gsiPartition{}
		}
		t.count = 0
		for _, it := range items {
			t.put(it)
		}
		t.mu.Unlock()
	}
	return nil
}

// Clear empties every table.
func (db *DB) Clear() {
	for _, name := range db.TableNames() {
		t := db.Table(name)
		t.mu.Lock()
		t.parts = map[string]*partition{}
		for _, g := range t.gsi {
			g.parts = map[string]*gsiPartition{}
		}
		t.count = 0
		t.mu.Unlock()
	}
}
