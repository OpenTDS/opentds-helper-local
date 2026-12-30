// Package blob is an in-memory stand-in for the S3 buckets the services use:
// objects with a content type and a last-modified time, prefix listing in key
// order, and lifecycle expiry rules.
package blob

import (
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"helperapi/internal/jsonx"
)

// Object is one stored object.
type Object struct {
	Key          string
	Data         []byte
	ContentType  string
	LastModified time.Time
}

// Rule expires objects under Prefix after Days.
type Rule struct {
	Prefix string
	Days   int
}

// Bucket is one bucket.
type Bucket struct {
	Name  string
	mu    sync.RWMutex
	objs  map[string]*Object
	rules []Rule
}

// Store holds every bucket.
type Store struct {
	mu      sync.RWMutex
	buckets map[string]*Bucket
	Now     func() time.Time
}

// New makes an empty store.
func New() *Store { return &Store{buckets: map[string]*Bucket{}, Now: time.Now} }

// Bucket returns (creating) a bucket.
func (s *Store) Bucket(name string, rules ...Rule) *Bucket {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[name]
	if !ok {
		b = &Bucket{Name: name, objs: map[string]*Object{}, rules: rules}
		s.buckets[name] = b
	}
	return b
}

// Put stores an object.
func (b *Bucket) Put(key string, data []byte, contentType string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objs[key] = &Object{Key: key, Data: append([]byte(nil), data...), ContentType: contentType, LastModified: now}
}

// Get returns an object or nil.
func (b *Bucket) Get(key string) *Object {
	b.mu.RLock()
	defer b.mu.RUnlock()
	o := b.objs[key]
	if o == nil {
		return nil
	}
	c := *o
	return &c
}

// Delete removes an object.
func (b *Bucket) Delete(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.objs, key)
}

// List returns the objects under prefix in key (UTF-8 byte) order.
func (b *Bucket) List(prefix string) []*Object {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []*Object
	for k, o := range b.objs {
		if strings.HasPrefix(k, prefix) {
			c := *o
			out = append(out, &c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Sweep applies the lifecycle rules.
func (s *Store) Sweep() {
	now := s.Now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, b := range s.buckets {
		b.mu.Lock()
		for k, o := range b.objs {
			for _, r := range b.rules {
				if strings.HasPrefix(k, r.Prefix) && now.Sub(o.LastModified) > time.Duration(r.Days)*24*time.Hour {
					delete(b.objs, k)
					break
				}
			}
		}
		b.mu.Unlock()
	}
}

// Export returns every object (base64 bodies).
func (s *Store) Export() *jsonx.Obj {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := jsonx.O()
	var names []string
	for n := range s.buckets {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		var arr []any
		for _, o := range s.buckets[n].List("") {
			arr = append(arr, jsonx.O("key", o.Key, "contentType", o.ContentType,
				"lastModified", o.LastModified.UTC().Format(time.RFC3339Nano),
				"data", base64.StdEncoding.EncodeToString(o.Data)))
		}
		if arr == nil {
			arr = []any{}
		}
		out.Set(n, arr)
	}
	return out
}

// Import replaces the objects of the buckets named in data.
func (s *Store) Import(data *jsonx.Obj) error {
	staged := map[string]map[string]*Object{}
	for _, n := range data.Keys() {
		arr, ok := data.V(n).([]any)
		if !ok {
			return fmt.Errorf("bucket %s: objects must be an array", n)
		}
		m := map[string]*Object{}
		for i, raw := range arr {
			o, ok := raw.(*jsonx.Obj)
			if !ok {
				return fmt.Errorf("bucket %s object %d: not an object", n, i+1)
			}
			key, _ := o.V("key").(string)
			ct, _ := o.V("contentType").(string)
			lm, _ := o.V("lastModified").(string)
			d, _ := o.V("data").(string)
			body, err := base64.StdEncoding.DecodeString(d)
			if err != nil {
				return fmt.Errorf("bucket %s object %s: %v", n, key, err)
			}
			t, err := time.Parse(time.RFC3339Nano, lm)
			if err != nil {
				t = s.Now()
			}
			m[key] = &Object{Key: key, Data: body, ContentType: ct, LastModified: t}
		}
		staged[n] = m
	}
	for n, m := range staged {
		b := s.Bucket(n)
		b.mu.Lock()
		b.objs = m
		b.mu.Unlock()
	}
	return nil
}

// Clear empties every bucket.
func (s *Store) Clear() {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, b := range s.buckets {
		b.mu.Lock()
		b.objs = map[string]*Object{}
		b.mu.Unlock()
	}
}

// Count is the number of objects in every bucket.
func (s *Store) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, b := range s.buckets {
		b.mu.RLock()
		n += len(b.objs)
		b.mu.RUnlock()
	}
	return n
}
