// Package pyx holds small ports of CPython behaviour the Python services rely
// on: str methods, repr(), the csv module and the cp1252 codec.
package pyx

import (
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"helperapi/internal/jsonx"
)

// IsSpace is str.isspace() for one character.
func IsSpace(c rune) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680,
		0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return c >= 0x2000 && c <= 0x200a
}

// Strip is str.strip().
func Strip(s string) string { return strings.TrimFunc(s, IsSpace) }

// LStrip is str.lstrip().
func LStrip(s string) string { return strings.TrimLeftFunc(s, IsSpace) }

// Lower is str.lower().
func Lower(s string) string {
	if strings.ContainsRune(s, 'İ') {
		s = strings.ReplaceAll(s, "İ", "i̇")
	}
	return strings.ToLower(s)
}

// Upper is str.upper() for the common special cases.
func Upper(s string) string {
	r := strings.NewReplacer("ß", "SS", "ﬀ", "FF", "ﬁ", "FI", "ﬂ", "FL", "ﬃ", "FFI", "ﬄ", "FFL", "ﬅ", "ST", "ﬆ", "ST")
	return strings.ToUpper(r.Replace(s))
}

// RuneLen is len(str).
func RuneLen(s string) int { return utf8.RuneCountInString(s) }

// Tail is s[-n:] by characters.
func Tail(s string, n int) string {
	r := []rune(s)
	if n >= len(r) {
		return s
	}
	return string(r[len(r)-n:])
}

// SplitLines is str.splitlines().
func SplitLines(s string) []string {
	var out []string
	start := 0
	rs := []rune(s)
	var b strings.Builder
	_ = b
	i := 0
	cur := 0 // byte offset
	offs := make([]int, len(rs)+1)
	for k, r := range rs {
		offs[k] = cur
		cur += utf8.RuneLen(r)
	}
	offs[len(rs)] = cur
	for i < len(rs) {
		r := rs[i]
		switch r {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			out = append(out, s[offs[start]:offs[i]])
			i++
			start = i
		case '\r':
			out = append(out, s[offs[start]:offs[i]])
			i++
			if i < len(rs) && rs[i] == '\n' {
				i++
			}
			start = i
		default:
			i++
		}
	}
	if start < len(rs) {
		out = append(out, s[offs[start]:])
	}
	return out
}

// Repr is repr(str).
func Repr(s string) string {
	q := byte('\'')
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		q = '"'
	}
	var b strings.Builder
	b.WriteByte(q)
	for _, r := range s {
		switch {
		case r == rune(q) || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < 0x7f:
			b.WriteRune(r)
		case isPrintable(r):
			b.WriteRune(r)
		case r <= 0xff:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r <= 0xffff:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteByte(q)
	return b.String()
}

func isPrintable(r rune) bool {
	if r == ' ' {
		return true
	}
	if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Cs, unicode.Co, unicode.Zl, unicode.Zp, unicode.Zs) {
		return false
	}
	return unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S)
}

// Str is str(v) for a value json.loads produced.
func Str(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	case *big.Int:
		return x.String()
	case float64:
		return pyFloatStr(x)
	}
	return jsonx.Marshal(v, jsonx.PyCompact)
}

func pyFloatStr(x float64) string {
	s := jsonx.PyFloat(x)
	switch s {
	case "NaN":
		return "nan"
	case "Infinity":
		return "inf"
	case "-Infinity":
		return "-inf"
	}
	return s
}

// ---------------------------------------------------------------- cp1252

var cp1252 = [32]rune{
	0x20AC, 0xFFFD, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, 0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0xFFFD, 0x017D, 0xFFFD,
	0xFFFD, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, 0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0xFFFD, 0x017E, 0x0178,
}

// CP1252 is bytes.decode('cp1252', errors='replace').
func CP1252(b []byte) string {
	var sb strings.Builder
	for _, c := range b {
		switch {
		case c < 0x80:
			sb.WriteByte(c)
		case c < 0xa0:
			sb.WriteRune(cp1252[c-0x80])
		default:
			sb.WriteRune(rune(c))
		}
	}
	return sb.String()
}

// DecodeUTF8Sig is bytes.decode('utf-8-sig'); ok=false on invalid UTF-8.
func DecodeUTF8Sig(b []byte) (string, bool) {
	if !utf8.Valid(b) {
		return "", false
	}
	s := string(b)
	return strings.TrimPrefix(s, "\ufeff"), true
}

// ---------------------------------------------------------------- csv

// ErrFieldLimit is csv.Error('field larger than field limit (131072)').
var ErrFieldLimit = errors.New("field larger than field limit (131072)")

// CSVRead is list(csv.reader(io.StringIO(text), delimiter=delim)) with the
// excel dialect (doublequote, no escapechar, strict off).
func CSVRead(text string, delim rune) ([][]string, error) {
	const (
		startRecord = iota
		startField
		inField
		inQuoted
		quoteInQuoted
		eatCRNL
		afterEscapedCRNL
	)
	var rows [][]string
	var fields []string
	var field []rune
	fieldLen := 0
	state := startRecord
	add := func(c rune) error {
		if fieldLen >= 131072 {
			return ErrFieldLimit
		}
		field = append(field, c)
		fieldLen++
		return nil
	}
	saveField := func() {
		fields = append(fields, string(field))
		field = field[:0]
		fieldLen = 0
	}
	// StringIO yields lines split after '\n'; the reader processes each line
	// then an end-of-line marker.
	lines := splitKeepNL(text)
	for _, line := range lines {
		for _, c := range line {
			if c == 0 {
				return nil, errors.New("line contains NUL")
			}
			switch state {
			case startRecord:
				if c == '\n' || c == '\r' {
					state = eatCRNL
					break
				}
				state = startField
				fallthrough
			case startField:
				switch {
				case c == '\n' || c == '\r':
					saveField()
					if c == '\n' {
						// handled at end of line
					}
					state = eatCRNL
				case c == '"':
					state = inQuoted
				case c == delim:
					saveField()
				default:
					if err := add(c); err != nil {
						return nil, err
					}
					state = inField
				}
			case inField:
				switch {
				case c == '\n' || c == '\r':
					saveField()
					state = eatCRNL
				case c == delim:
					saveField()
					state = startField
				default:
					if err := add(c); err != nil {
						return nil, err
					}
				}
			case inQuoted:
				if c == '"' {
					state = quoteInQuoted
				} else if err := add(c); err != nil {
					return nil, err
				}
			case quoteInQuoted:
				switch {
				case c == '"':
					if err := add(c); err != nil {
						return nil, err
					}
					state = inQuoted
				case c == delim:
					saveField()
					state = startField
				case c == '\n' || c == '\r':
					saveField()
					state = eatCRNL
				default:
					if err := add(c); err != nil {
						return nil, err
					}
					state = inField
				}
			case eatCRNL:
				if c == '\n' || c == '\r' {
					break
				}
				return nil, errors.New("new-line character seen in unquoted field - do you need to open the file with newline=''?")
			}
		}
		// end of this line: EOL marker
		switch state {
		case inQuoted:
			// a newline inside quotes stays in the field: it was added above
			continue
		case eatCRNL, startRecord:
			rows = append(rows, fields)
			fields = nil
			state = startRecord
		case startField, inField, quoteInQuoted:
			saveField()
			rows = append(rows, fields)
			fields = nil
			state = startRecord
		}
	}
	if state == inQuoted {
		// strict off: the unterminated field is ended at EOF
		saveField()
		rows = append(rows, fields)
	} else if state != startRecord {
		saveField()
		rows = append(rows, fields)
	}
	return rows, nil
}

func splitKeepNL(s string) []string {
	var out []string
	for len(s) > 0 {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:i+1])
		s = s[i+1:]
	}
	return out
}

// CSVWriteRow is csv.writer(lineterminator='\n').writerow(row) (QUOTE_MINIMAL).
func CSVWriteRow(b *strings.Builder, row []string) {
	for i, f := range row {
		if i > 0 {
			b.WriteByte(',')
		}
		need := strings.ContainsAny(f, ",\"\r\n")
		if len(row) == 1 && f == "" {
			need = true
		}
		if need {
			b.WriteByte('"')
			b.WriteString(strings.ReplaceAll(f, `"`, `""`))
			b.WriteByte('"')
		} else {
			b.WriteString(f)
		}
	}
	b.WriteByte('\n')
}

// Truthy is bool(v) for a value json.loads produced.
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int64:
		return x != 0
	case int:
		return x != 0
	case *big.Int:
		return x.Sign() != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case *jsonx.Obj:
		return x.Len() > 0
	}
	return true
}

// Or is Python's `a or b or ...`: the first truthy value, else the last.
func Or(vals ...any) any {
	for _, v := range vals {
		if Truthy(v) {
			return v
		}
	}
	if len(vals) == 0 {
		return nil
	}
	return vals[len(vals)-1]
}

// ReprValue is repr(v) for a value json.loads produced.
func ReprValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return Repr(x)
	case bool, int64, int, *big.Int, float64:
		return Str(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = ReprValue(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *jsonx.Obj:
		parts := make([]string, 0, x.Len())
		for _, k := range x.Keys() {
			parts = append(parts, Repr(k)+": "+ReprValue(x.V(k)))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return fmt.Sprint(v)
}

// NumEq is Python == between two JSON numbers (or other values).
func NumEq(a, b any) bool {
	fa, oka := numF(a)
	fb, okb := numF(b)
	if oka && okb {
		return fa == fb
	}
	if sa, ok := a.(string); ok {
		sb, ok := b.(string)
		return ok && sa == sb
	}
	return a == nil && b == nil
}

func numF(v any) (float64, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case float64:
		return x, true
	case *big.Int:
		f, _ := new(big.Float).SetInt(x).Float64()
		return f, true
	}
	return 0, false
}

// URL is what urllib.parse.urlsplit returns (the parts used here).
type URL struct {
	Scheme, Netloc, Path, Query, Fragment string
	HasHost                               bool
	Hostname                              string
}

// URLSplit is urllib.parse.urlsplit(s); an error is the ValueError it raises.
func URLSplit(s string) (URL, error) {
	s = strings.TrimLeftFunc(s, func(c rune) bool { return c <= ' ' })
	s = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(s)
	var u URL
	if i := strings.IndexByte(s, ':'); i > 0 && isAlpha(s[0]) {
		ok := true
		for j := 0; j < i; j++ {
			c := s[j]
			if !(isAlpha(c) || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.') {
				ok = false
				break
			}
		}
		if ok {
			u.Scheme = strings.ToLower(s[:i])
			s = s[i+1:]
		}
	}
	if strings.HasPrefix(s, "//") {
		rest := s[2:]
		end := len(rest)
		for _, d := range "/?#" {
			if k := strings.IndexRune(rest, d); k >= 0 && k < end {
				end = k
			}
		}
		u.Netloc, s = rest[:end], rest[end:]
		if strings.Contains(u.Netloc, "[") != strings.Contains(u.Netloc, "]") {
			return u, errors.New("Invalid IPv6 URL")
		}
	}
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s, u.Fragment = s[:i], s[i+1:]
	}
	if i := strings.IndexByte(s, '?'); i >= 0 {
		s, u.Query = s[:i], s[i+1:]
	}
	u.Path = s
	host := u.Netloc
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		host = host[i+1:]
	}
	if i := strings.IndexByte(host, '['); i >= 0 {
		host = host[i+1:]
		if j := strings.IndexByte(host, ']'); j >= 0 {
			host = host[:j]
		}
	} else if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	if host != "" {
		u.HasHost = true
		u.Hostname = Lower(host)
	}
	return u, nil
}

func isAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
