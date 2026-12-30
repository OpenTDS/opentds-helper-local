package env

import (
	"errors"
	"math/big"
	"sort"

	"helperapi/internal/api"
	"helperapi/internal/ddb"
	"helperapi/internal/jsonx"
)

// Must turns a DynamoDB error into what boto3 raises (botocore ClientError
// carrying the error code), which the last-resort handler reports.
func Must(err error) {
	if err == nil {
		return
	}
	var de *ddb.Error
	if errors.As(err, &de) {
		panic(&api.Internal{Type: "ClientError", Code: de.Code, Err: err})
	}
	panic(&api.Internal{Type: "Exception", Err: err})
}

// MustNode is the AWS SDK v3 equivalent: the error's name is the code.
func MustNode(err error) {
	if err == nil {
		return
	}
	var de *ddb.Error
	if errors.As(err, &de) {
		panic(&api.Internal{Type: de.Code, Code: de.Code, Err: err})
	}
	panic(&api.Internal{Type: "Error", Err: err})
}

// PyNum is what common._default makes of a boto3 Decimal: int when whole, else float.
func PyNum(a *ddb.AV) any {
	d := a.Dec()
	if d.IsInt() {
		r := d.Rat()
		if r.Num().IsInt64() {
			return r.Num().Int64()
		}
		return new(big.Int).Set(r.Num())
	}
	return d.Float64()
}

// Py converts a stored attribute to the value json.dumps(default=_default) prints.
func Py(a *ddb.AV) any {
	if a == nil {
		return nil
	}
	switch a.K {
	case ddb.KS:
		return a.S
	case ddb.KN:
		return PyNum(a)
	case ddb.KBOOL:
		return a.Bool
	case ddb.KNULL:
		return nil
	case ddb.KB:
		return api.B64Std(a.B)
	case ddb.KM:
		return PyMap(a.M)
	case ddb.KL:
		out := make([]any, len(a.L))
		for i, e := range a.L {
			out[i] = Py(e)
		}
		return out
	case ddb.KSS:
		s := append([]string(nil), a.SS...)
		sort.Strings(s)
		out := make([]any, len(s))
		for i, e := range s {
			out[i] = e
		}
		return out
	case ddb.KNS:
		vals := make([]*ddb.AV, len(a.SS))
		for i, e := range a.SS {
			vals[i] = ddb.N(e)
		}
		sort.Slice(vals, func(i, j int) bool { return vals[i].Dec().Cmp(vals[j].Dec()) < 0 })
		out := make([]any, len(vals))
		for i, e := range vals {
			out[i] = PyNum(e)
		}
		return out
	}
	return nil
}

// PyMap converts a whole item.
func PyMap(m *ddb.Map) *jsonx.Obj {
	o := jsonx.O()
	if m == nil {
		return o
	}
	for _, k := range m.Keys() {
		o.Set(k, Py(m.Get(k)))
	}
	return o
}

// Int reads a numeric attribute as int (int(Decimal)), or def when missing.
func Int(m *ddb.Map, name string, def int64) int64 {
	if m == nil {
		return def
	}
	a := m.Get(name)
	if a == nil || a.K != ddb.KN {
		return def
	}
	return a.Dec().Int64()
}

// Str reads a string attribute, or def when missing.
func Str(m *ddb.Map, name, def string) string {
	if m == nil {
		return def
	}
	a := m.Get(name)
	if a == nil || a.K != ddb.KS {
		return def
	}
	return a.S
}
