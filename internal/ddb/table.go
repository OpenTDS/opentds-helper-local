package ddb

import (
	"bytes"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// KeyDef is one key attribute.
type KeyDef struct {
	Name string
	Type Kind // KS, KN or KB
}

// IndexDef is a global secondary index (projection ALL).
type IndexDef struct {
	Name  string
	Hash  KeyDef
	Range *KeyDef
}

// TableDef describes a table.
type TableDef struct {
	Name    string
	Hash    KeyDef
	Range   *KeyDef
	Indexes []IndexDef
	TTLAttr string
}

// DB holds every table.
type DB struct {
	mu     sync.RWMutex
	tables map[string]*Table
	Now    func() time.Time
}

// New makes an empty database.
func New() *DB {
	return &DB{tables: map[string]*Table{}, Now: time.Now}
}

// CreateTable adds a table (idempotent).
func (db *DB) CreateTable(def TableDef) *Table {
	db.mu.Lock()
	defer db.mu.Unlock()
	if t, ok := db.tables[def.Name]; ok {
		return t
	}
	t := &Table{def: def, parts: map[string]*partition{}, gsi: map[string]*gsiStore{}}
	for _, ix := range def.Indexes {
		t.gsi[ix.Name] = &gsiStore{def: ix, parts: map[string]*gsiPartition{}}
	}
	db.tables[def.Name] = t
	return t
}

// Table returns a table or nil.
func (db *DB) Table(name string) *Table {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.tables[name]
}

// TableNames lists the tables.
func (db *DB) TableNames() []string {
	db.mu.RLock()
	defer db.mu.RUnlock()
	var out []string
	for k := range db.tables {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (db *DB) table(name string) (*Table, error) {
	t := db.Table(name)
	if t == nil {
		return nil, &Error{Code: "ResourceNotFoundException", Message: "Requested resource not found"}
	}
	return t, nil
}

// Table is one table.
type Table struct {
	mu    sync.Mutex
	def   TableDef
	parts map[string]*partition
	gsi   map[string]*gsiStore
	count int
}

// Def returns the table definition.
func (t *Table) Def() TableDef { return t.def }

type partition struct {
	items []*Map // sorted by range key (one item when the table has no range key)
}

type gsiStore struct {
	def   IndexDef
	parts map[string]*gsiPartition
}

type gsiPartition struct {
	items []*Map // sorted by index range key, then table key
}

func keyString(a *AV) string {
	switch a.K {
	case KS:
		return "S" + a.S
	case KN:
		return "N" + a.S
	case KB:
		return "B" + string(a.B)
	}
	return "?"
}

func (t *Table) checkKey(key *Map, exact bool) error {
	h := key.Get(t.def.Hash.Name)
	if h == nil || h.K != t.def.Hash.Type {
		return validation("The provided key element does not match the schema")
	}
	if t.def.Range != nil {
		r := key.Get(t.def.Range.Name)
		if r == nil || r.K != t.def.Range.Type {
			return validation("The provided key element does not match the schema")
		}
	}
	if exact {
		n := 1
		if t.def.Range != nil {
			n = 2
		}
		if key.Len() != n {
			return validation("The provided key element does not match the schema")
		}
	}
	if h.K == KS && h.S == "" {
		return validation("One or more parameter values are not valid. The AttributeValue for a key attribute cannot contain an empty string value. Key: %s", t.def.Hash.Name)
	}
	return nil
}

func (t *Table) rangeCmp(a, b *Map) int {
	if t.def.Range == nil {
		return 0
	}
	c, _ := compareScalar(a.Get(t.def.Range.Name), b.Get(t.def.Range.Name))
	return c
}

// find returns the partition and index of key (found=false: insertion point).
func (t *Table) find(key *Map) (*partition, int, bool) {
	p := t.parts[keyString(key.Get(t.def.Hash.Name))]
	if p == nil {
		return nil, 0, false
	}
	if t.def.Range == nil {
		return p, 0, len(p.items) > 0
	}
	rk := key.Get(t.def.Range.Name)
	i := sort.Search(len(p.items), func(i int) bool {
		c, _ := compareScalar(p.items[i].Get(t.def.Range.Name), rk)
		return c >= 0
	})
	if i < len(p.items) {
		c, _ := compareScalar(p.items[i].Get(t.def.Range.Name), rk)
		return p, i, c == 0
	}
	return p, i, false
}

func (t *Table) get(key *Map) *Map {
	p, i, ok := t.find(key)
	if !ok {
		return nil
	}
	return p.items[i]
}

// put stores item (replacing any with the same key) and maintains indexes.
func (t *Table) put(item *Map) {
	old := t.get(item)
	if old != nil {
		t.unindex(old)
	}
	hk := keyString(item.Get(t.def.Hash.Name))
	p := t.parts[hk]
	if p == nil {
		p = &partition{}
		t.parts[hk] = p
	}
	if t.def.Range == nil {
		if len(p.items) == 0 {
			t.count++
		}
		p.items = []*Map{item}
	} else {
		_, i, found := t.find(item)
		if found {
			p.items[i] = item
		} else {
			p.items = append(p.items, nil)
			copy(p.items[i+1:], p.items[i:])
			p.items[i] = item
			t.count++
		}
	}
	t.index(item)
}

func (t *Table) remove(key *Map) *Map {
	p, i, ok := t.find(key)
	if !ok {
		return nil
	}
	old := p.items[i]
	p.items = append(p.items[:i], p.items[i+1:]...)
	if len(p.items) == 0 {
		delete(t.parts, keyString(key.Get(t.def.Hash.Name)))
	}
	t.count--
	t.unindex(old)
	return old
}

func (t *Table) gsiLess(g *gsiStore, a, b *Map) int {
	if g.def.Range != nil {
		c, _ := compareScalar(a.Get(g.def.Range.Name), b.Get(g.def.Range.Name))
		if c != 0 {
			return c
		}
	}
	c, _ := compareScalar(a.Get(t.def.Hash.Name), b.Get(t.def.Hash.Name))
	if c != 0 {
		return c
	}
	return t.rangeCmp(a, b)
}

func (t *Table) inIndex(g *gsiStore, item *Map) bool {
	h := item.Get(g.def.Hash.Name)
	if h == nil || h.K != g.def.Hash.Type {
		return false
	}
	if g.def.Range != nil {
		r := item.Get(g.def.Range.Name)
		if r == nil || r.K != g.def.Range.Type {
			return false
		}
	}
	return true
}

func (t *Table) index(item *Map) {
	for _, g := range t.gsi {
		if !t.inIndex(g, item) {
			continue
		}
		hk := keyString(item.Get(g.def.Hash.Name))
		p := g.parts[hk]
		if p == nil {
			p = &gsiPartition{}
			g.parts[hk] = p
		}
		i := sort.Search(len(p.items), func(i int) bool { return t.gsiLess(g, p.items[i], item) >= 0 })
		p.items = append(p.items, nil)
		copy(p.items[i+1:], p.items[i:])
		p.items[i] = item
	}
}

func (t *Table) unindex(item *Map) {
	for _, g := range t.gsi {
		if !t.inIndex(g, item) {
			continue
		}
		hk := keyString(item.Get(g.def.Hash.Name))
		p := g.parts[hk]
		if p == nil {
			continue
		}
		for i, x := range p.items {
			if x == item {
				p.items = append(p.items[:i], p.items[i+1:]...)
				break
			}
		}
		if len(p.items) == 0 {
			delete(g.parts, hk)
		}
	}
}

func (t *Table) keyOf(item *Map) *Map {
	k := NewMap(t.def.Hash.Name, item.Get(t.def.Hash.Name).Clone())
	if t.def.Range != nil {
		k.Set(t.def.Range.Name, item.Get(t.def.Range.Name).Clone())
	}
	return k
}

// ---------------------------------------------------------------- operations

// Expr carries the expression attribute names and values of one request.
type Expr struct {
	Names  map[string]string
	Values map[string]*AV
}

// GetInput is GetItem.
type GetInput struct {
	Table      string
	Key        *Map
	Projection string
	Expr
	ConsistentRead bool
}

// GetItem reads one item (a copy), or nil.
func (db *DB) GetItem(in GetInput) (*Map, error) {
	t, err := db.table(in.Table)
	if err != nil {
		return nil, err
	}
	if err := t.checkKey(in.Key, true); err != nil {
		return nil, err
	}
	var proj []path
	if in.Projection != "" {
		ctx := newCtx(in.Names, in.Values)
		proj, err = parseProjection(in.Projection, ctx)
		if err != nil {
			return nil, err
		}
		if err := ctx.unused(); err != nil {
			return nil, err
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	it := t.get(in.Key)
	if it == nil {
		return nil, nil
	}
	if proj != nil {
		return project(it, proj), nil
	}
	return it.Clone(), nil
}

// PutInput is PutItem.
type PutInput struct {
	Table     string
	Item      *Map
	Condition string
	Expr
	ReturnValues string // NONE | ALL_OLD
}

// PutItem writes an item. Returns the old item with ReturnValues ALL_OLD.
func (db *DB) PutItem(in PutInput) (*Map, error) {
	t, err := db.table(in.Table)
	if err != nil {
		return nil, err
	}
	if err := t.checkKey(in.Item, false); err != nil {
		return nil, err
	}
	for _, k := range in.Item.keys {
		if err := validateValue(in.Item.m[k], k); err != nil {
			return nil, err
		}
	}
	if itemSize(in.Item) > MaxItemBytes {
		return nil, validation("Item size has exceeded the maximum allowed size")
	}
	var c cond
	ctx := newCtx(in.Names, in.Values)
	if in.Condition != "" {
		if c, err = parseCondition(in.Condition, "ConditionExpression", ctx); err != nil {
			return nil, err
		}
	}
	if err := ctx.unused(); err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	old := t.get(in.Item)
	if c != nil {
		ok, err := evalCond(old, c)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &Error{Code: "ConditionalCheckFailedException", Message: "The conditional request failed"}
		}
	}
	t.put(in.Item.Clone())
	if in.ReturnValues == "ALL_OLD" && old != nil {
		return old.Clone(), nil
	}
	return nil, nil
}

// UpdateInput is UpdateItem.
type UpdateInput struct {
	Table     string
	Key       *Map
	Update    string
	Condition string
	Expr
	ReturnValues string // NONE | ALL_OLD | UPDATED_OLD | ALL_NEW | UPDATED_NEW
}

// UpdateItem applies an update expression atomically.
func (db *DB) UpdateItem(in UpdateInput) (*Map, error) {
	t, err := db.table(in.Table)
	if err != nil {
		return nil, err
	}
	if err := t.checkKey(in.Key, true); err != nil {
		return nil, err
	}
	for k, v := range in.Values {
		if err := validateValue(v, k); err != nil {
			return nil, err
		}
	}
	ctx := newCtx(in.Names, in.Values)
	u, err := parseUpdate(in.Update, ctx)
	if err != nil {
		return nil, err
	}
	var c cond
	if in.Condition != "" {
		if c, err = parseCondition(in.Condition, "ConditionExpression", ctx); err != nil {
			return nil, err
		}
	}
	if err := ctx.unused(); err != nil {
		return nil, err
	}
	for _, p := range allPaths(u) {
		if p[0].name == t.def.Hash.Name || (t.def.Range != nil && p[0].name == t.def.Range.Name) {
			return nil, validation("One or more parameter values were invalid: Cannot update attribute %s. This attribute is part of the key", p[0].name)
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	old := t.get(in.Key)
	if c != nil {
		ok, err := evalCond(old, c)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &Error{Code: "ConditionalCheckFailedException", Message: "The conditional request failed"}
		}
	}
	base := old
	if base == nil {
		base = in.Key.Clone()
	}
	nu, touched, err := applyUpdate(base, u)
	if err != nil {
		return nil, err
	}
	if itemSize(nu) > MaxItemBytes {
		return nil, validation("Item size to update has exceeded the maximum allowed size")
	}
	t.put(nu)
	switch in.ReturnValues {
	case "ALL_OLD":
		if old == nil {
			return nil, nil
		}
		return old.Clone(), nil
	case "ALL_NEW":
		return nu.Clone(), nil
	case "UPDATED_OLD", "UPDATED_NEW":
		out := NewMap()
		seen := map[string]bool{}
		for _, name := range touched {
			if seen[name] {
				continue
			}
			seen[name] = true
			var before, after *AV
			if old != nil {
				before = old.Get(name)
			}
			after = nu.Get(name)
			changed := (before == nil) != (after == nil) || (before != nil && !Equal(before, after))
			if !changed {
				continue
			}
			if in.ReturnValues == "UPDATED_OLD" && before != nil {
				out.Set(name, before.Clone())
			}
			if in.ReturnValues == "UPDATED_NEW" && after != nil {
				out.Set(name, after.Clone())
			}
		}
		if out.Len() == 0 {
			return nil, nil
		}
		return out, nil
	}
	return nil, nil
}

func allPaths(u *updateExpr) []path {
	var out []path
	for _, s := range u.set {
		out = append(out, s.p)
	}
	out = append(out, u.remove...)
	for _, a := range u.add {
		out = append(out, a.p)
	}
	for _, d := range u.del {
		out = append(out, d.p)
	}
	return out
}

// DeleteInput is DeleteItem.
type DeleteInput struct {
	Table     string
	Key       *Map
	Condition string
	Expr
	ReturnValues string // NONE | ALL_OLD
}

// DeleteItem removes an item.
func (db *DB) DeleteItem(in DeleteInput) (*Map, error) {
	t, err := db.table(in.Table)
	if err != nil {
		return nil, err
	}
	if err := t.checkKey(in.Key, true); err != nil {
		return nil, err
	}
	var c cond
	ctx := newCtx(in.Names, in.Values)
	if in.Condition != "" {
		if c, err = parseCondition(in.Condition, "ConditionExpression", ctx); err != nil {
			return nil, err
		}
	}
	if err := ctx.unused(); err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	old := t.get(in.Key)
	if c != nil {
		ok, err := evalCond(old, c)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &Error{Code: "ConditionalCheckFailedException", Message: "The conditional request failed"}
		}
	}
	if old != nil {
		t.remove(in.Key)
	}
	if in.ReturnValues == "ALL_OLD" && old != nil {
		return old.Clone(), nil
	}
	return nil, nil
}

// QueryInput is Query.
type QueryInput struct {
	Table        string
	Index        string
	KeyCondition string
	Filter       string
	Projection   string
	Expr
	ScanForward       *bool // nil = true
	Limit             int
	ExclusiveStartKey *Map
	Select            string // "" | COUNT
	ConsistentRead    bool
}

// QueryOutput is the Query result.
type QueryOutput struct {
	Items            []*Map
	Count            int
	ScannedCount     int
	LastEvaluatedKey *Map
}

// PageBytes is DynamoDB's 1 MB page.
const PageBytes = 1024 * 1024

// Query reads one partition (of the table or of an index).
func (db *DB) Query(in QueryInput) (*QueryOutput, error) {
	t, err := db.table(in.Table)
	if err != nil {
		return nil, err
	}
	ctx := newCtx(in.Names, in.Values)
	kc, err := parseCondition(in.KeyCondition, "KeyConditionExpression", ctx)
	if err != nil {
		return nil, err
	}
	var filter cond
	if in.Filter != "" {
		if filter, err = parseCondition(in.Filter, "FilterExpression", ctx); err != nil {
			return nil, err
		}
	}
	var proj []path
	if in.Projection != "" {
		if proj, err = parseProjection(in.Projection, ctx); err != nil {
			return nil, err
		}
	}
	if err := ctx.unused(); err != nil {
		return nil, err
	}
	hashName, rangeName := t.def.Hash.Name, ""
	if t.def.Range != nil {
		rangeName = t.def.Range.Name
	}
	var g *gsiStore
	if in.Index != "" {
		g = t.gsi[in.Index]
		if g == nil {
			return nil, validation("The table does not have the specified index: %s", in.Index)
		}
		hashName = g.def.Hash.Name
		rangeName = ""
		if g.def.Range != nil {
			rangeName = g.def.Range.Name
		}
	}
	hv, rc, err := splitKeyCond(kc, hashName, rangeName)
	if err != nil {
		return nil, err
	}
	forward := in.ScanForward == nil || *in.ScanForward

	t.mu.Lock()
	defer t.mu.Unlock()
	var items []*Map
	if g != nil {
		if p := g.parts[keyString(hv)]; p != nil {
			items = p.items
		}
	} else if p := t.parts[keyString(hv)]; p != nil {
		items = p.items
	}
	// Narrow to the range condition's bounds (items are sorted on the range key).
	lo, hi := 0, len(items)
	if rc != nil && rangeName != "" {
		lo, hi = rangeBounds(items, rangeName, rc)
	}
	window := items[lo:hi]
	start := 0
	if in.ExclusiveStartKey != nil {
		start = len(window)
		if forward {
			for i, it := range window {
				if t.afterKey(g, it, in.ExclusiveStartKey) > 0 {
					start = i
					break
				}
			}
		} else {
			for i := len(window) - 1; i >= 0; i-- {
				if t.afterKey(g, window[i], in.ExclusiveStartKey) < 0 {
					start = len(window) - 1 - i
					break
				}
			}
		}
	}
	out := &QueryOutput{}
	used := 0
	n := len(window)
	var last *Map
	for k := start; k < n; k++ {
		it := window[k]
		if !forward {
			it = window[n-1-k]
		}
		if rc != nil && rangeName != "" {
			ok, err := evalCond(it, rc)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		out.ScannedCount++
		used += itemSize(it)
		last = it
		keep := true
		if filter != nil {
			if keep, err = evalCond(it, filter); err != nil {
				return nil, err
			}
		}
		if keep {
			out.Count++
			if in.Select != "COUNT" {
				if proj != nil {
					out.Items = append(out.Items, project(it, proj))
				} else {
					out.Items = append(out.Items, it.Clone())
				}
			}
		}
		more := k+1 < n
		if more && ((in.Limit > 0 && out.ScannedCount >= in.Limit) || used >= PageBytes) {
			out.LastEvaluatedKey = t.lek(g, last)
			break
		}
		if !more && in.Limit > 0 && out.ScannedCount >= in.Limit {
			// DynamoDB stops at Limit without looking ahead.
			out.LastEvaluatedKey = t.lek(g, last)
		}
	}
	return out, nil
}

// afterKey compares item with an exclusive start key in the scan order of
// the table or index (>0: item sorts after the key).
func (t *Table) afterKey(g *gsiStore, it, key *Map) int {
	if g != nil {
		probe := key
		return t.gsiLess(g, it, probe)
	}
	return t.rangeCmp(it, key)
}

func (t *Table) lek(g *gsiStore, it *Map) *Map {
	k := t.keyOf(it)
	if g != nil {
		k.Set(g.def.Hash.Name, it.Get(g.def.Hash.Name).Clone())
		if g.def.Range != nil {
			k.Set(g.def.Range.Name, it.Get(g.def.Range.Name).Clone())
		}
	}
	return k
}

// splitKeyCond takes "hash = :v [AND <range condition>]".
func splitKeyCond(c cond, hashName, rangeName string) (*AV, cond, error) {
	var parts []cond
	var flat func(c cond)
	flat = func(c cond) {
		if a, ok := c.(cAnd); ok {
			flat(a.a)
			flat(a.b)
			return
		}
		parts = append(parts, c)
	}
	flat(c)
	var hv *AV
	var rc cond
	isPath := func(o operand, name string) bool {
		p, ok := o.(opPath)
		return ok && len(p.p) == 1 && p.p[0].name == name
	}
	for _, p := range parts {
		switch x := p.(type) {
		case cCmp:
			if x.op == "=" && isPath(x.a, hashName) {
				if v, ok := x.b.(opValue); ok && hv == nil {
					hv = v.v
					continue
				}
			}
			if rangeName != "" && isPath(x.a, rangeName) && x.op != "<>" && rc == nil {
				if _, ok := x.b.(opValue); ok {
					rc = x
					continue
				}
			}
		case cBetween:
			if rangeName != "" && isPath(x.x, rangeName) && rc == nil {
				rc = x
				continue
			}
		case cFn:
			if x.name == "begins_with" && rangeName != "" && isPath(x.args[0], rangeName) && rc == nil {
				rc = x
				continue
			}
		}
		return nil, nil, validation("Query key condition not supported")
	}
	if hv == nil {
		return nil, nil, validation("Query condition missed key schema element: %s", hashName)
	}
	return hv, rc, nil
}

// rangeBounds narrows a sorted slice to the items the range condition can match.
func rangeBounds(items []*Map, name string, rc cond) (int, int) {
	cmpAt := func(i int, v *AV) int {
		c, _ := compareScalar(items[i].Get(name), v)
		return c
	}
	lowerGE := func(v *AV) int { return sort.Search(len(items), func(i int) bool { return cmpAt(i, v) >= 0 }) }
	lowerGT := func(v *AV) int { return sort.Search(len(items), func(i int) bool { return cmpAt(i, v) > 0 }) }
	switch x := rc.(type) {
	case cCmp:
		v := x.b.(opValue).v
		switch x.op {
		case "=":
			return lowerGE(v), lowerGT(v)
		case "<":
			return 0, lowerGE(v)
		case "<=":
			return 0, lowerGT(v)
		case ">":
			return lowerGT(v), len(items)
		case ">=":
			return lowerGE(v), len(items)
		}
	case cBetween:
		lo, ok1 := x.lo.(opValue)
		hi, ok2 := x.hi.(opValue)
		if ok1 && ok2 {
			a, b := lowerGE(lo.v), lowerGT(hi.v)
			if b < a {
				b = a
			}
			return a, b
		}
	case cFn:
		if v, ok := x.args[1].(opValue); ok {
			a := lowerGE(v.v)
			b := a
			for b < len(items) {
				it := items[b].Get(name)
				if it == nil {
					break
				}
				if v.v.K == KS && it.K == KS && strings.HasPrefix(it.S, v.v.S) {
					b++
					continue
				}
				if v.v.K == KB && it.K == KB && bytes.HasPrefix(it.B, v.v.B) {
					b++
					continue
				}
				break
			}
			return a, b
		}
	}
	return 0, len(items)
}

// ScanInput is Scan (whole table).
type ScanInput struct {
	Table  string
	Filter string
	Expr
}

// Scan returns every item (no paging; used by export and housekeeping).
func (db *DB) Scan(in ScanInput) ([]*Map, error) {
	t, err := db.table(in.Table)
	if err != nil {
		return nil, err
	}
	var filter cond
	if in.Filter != "" {
		ctx := newCtx(in.Names, in.Values)
		if filter, err = parseCondition(in.Filter, "FilterExpression", ctx); err != nil {
			return nil, err
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []*Map
	keys := make([]string, 0, len(t.parts))
	for k := range t.parts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, it := range t.parts[k].items {
			if filter != nil {
				ok, err := evalCond(it, filter)
				if err != nil {
					return nil, err
				}
				if !ok {
					continue
				}
			}
			out = append(out, it.Clone())
		}
	}
	return out, nil
}

// WriteRequest is one BatchWriteItem entry: Put (an item) or Delete (a key).
type WriteRequest struct {
	Put    *Map
	Delete *Map
}

// BatchWriteItem writes up to 25 items to one table. Never leaves
// UnprocessedItems (there is no throttling in memory).
func (db *DB) BatchWriteItem(table string, reqs []WriteRequest) error {
	if len(reqs) > 25 {
		return validation("Too many items requested for the BatchWriteItem call")
	}
	t, err := db.table(table)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, r := range reqs {
		k := r.Put
		if k == nil {
			k = r.Delete
		}
		if err := t.checkKey(k, r.Delete != nil); err != nil {
			return err
		}
		id := keyString(k.Get(t.def.Hash.Name))
		if t.def.Range != nil {
			id += "\x00" + keyString(k.Get(t.def.Range.Name))
		}
		if seen[id] {
			return validation("Provided list of item keys contains duplicates")
		}
		seen[id] = true
		if r.Put != nil {
			for _, name := range r.Put.keys {
				if err := validateValue(r.Put.m[name], name); err != nil {
					return err
				}
			}
			if itemSize(r.Put) > MaxItemBytes {
				return validation("Item size has exceeded the maximum allowed size")
			}
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range reqs {
		if r.Put != nil {
			t.put(r.Put.Clone())
		} else {
			t.remove(r.Delete)
		}
	}
	return nil
}

// BatchGetItem reads up to 100 keys from one table, in request order.
func (db *DB) BatchGetItem(table string, keys []*Map) ([]*Map, error) {
	if len(keys) > 100 {
		return nil, validation("Too many items requested for the BatchGetItem call")
	}
	t, err := db.table(table)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []*Map
	for _, k := range keys {
		if err := t.checkKey(k, true); err != nil {
			return nil, err
		}
		if it := t.get(k); it != nil {
			out = append(out, it.Clone())
		}
	}
	return out, nil
}

// SweepTTL deletes items whose TTL attribute has passed (DynamoDB ignores
// TTL values more than five years in the past, and non-numbers).
func (db *DB) SweepTTL() int {
	now := db.Now().Unix()
	n := 0
	for _, name := range db.TableNames() {
		t := db.Table(name)
		if t.def.TTLAttr == "" {
			continue
		}
		n += t.sweepTTL(now)
	}
	return n
}

// sweepChunk is how many items one sweep step looks at while holding the
// table lock. The sweep runs in the background next to live traffic, so it
// takes the lock in short steps instead of holding it for a whole table: a
// table of a few hundred thousand items would otherwise stall every request
// to it for a second or more.
const sweepChunk = 512

func (t *Table) expired(it *Map, now int64) bool {
	v := it.Get(t.def.TTLAttr)
	if v == nil || v.K != KN {
		return false
	}
	exp := v.Int64()
	return exp <= now && exp > now-5*365*86400
}

func (t *Table) sweepTTL(now int64) int {
	t.mu.Lock()
	keys := make([]string, 0, len(t.parts))
	for hk := range t.parts {
		keys = append(keys, hk)
	}
	t.mu.Unlock()
	n := 0
	k, pos := 0, 0 // the partition being swept, and the next item in it
	for k < len(keys) {
		t.mu.Lock()
		budget := sweepChunk
		for budget > 0 && k < len(keys) {
			p := t.parts[keys[k]]
			if p == nil || pos >= len(p.items) {
				k, pos = k+1, 0
				budget--
				continue
			}
			end := pos + budget
			if end > len(p.items) {
				end = len(p.items)
			}
			// Compact the expired items out of this step's window, then
			// close the gap with one copy (removing them one by one would
			// shift the rest of a big partition once per item).
			w := pos
			for _, it := range p.items[pos:end] {
				if t.expired(it, now) {
					t.unindex(it)
					t.count--
					n++
					continue
				}
				p.items[w] = it
				w++
			}
			budget -= end - pos
			if w < end {
				tail := copy(p.items[w:], p.items[end:])
				for i := w + tail; i < len(p.items); i++ {
					p.items[i] = nil
				}
				p.items = p.items[:w+tail]
			}
			pos = w
			if len(p.items) == 0 {
				delete(t.parts, keys[k])
			}
		}
		t.mu.Unlock()
		runtime.Gosched()
	}
	return n
}

// ItemCount is the number of items in a table.
func (t *Table) ItemCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.count
}
