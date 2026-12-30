// Package jsx holds small JavaScript semantics the Node services rely on:
// UTF-16 lengths and slices, String(v), the \s class, Buffer's UTF-8
// decoding, URLSearchParams and the parts of the WHATWG URL parser that
// idp.js reads.
package jsx

import (
	"net"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"helperapi/internal/jsonx"
)

// Len is s.length.
func Len(s string) int { return len(utf16.Encode([]rune(s))) }

// Slice is s.slice(0, n).
func Slice(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if n >= len(u) {
		return s
	}
	return string(utf16.Decode(u[:n]))
}

// Decode is buf.toString('utf8'): invalid bytes become U+FFFD.
func Decode(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		sb.WriteRune(r)
		b = b[n:]
	}
	return sb.String()
}

// IsSpace is JavaScript's \s (and what String.prototype.trim removes).
func IsSpace(c rune) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f' ||
		c == 0xa0 || c == 0xfeff || c == 0x1680 || (c >= 0x2000 && c <= 0x200a) ||
		c == 0x2028 || c == 0x2029 || c == 0x202f || c == 0x205f || c == 0x3000
}

// Trim is s.trim().
func Trim(s string) string { return strings.TrimFunc(s, IsSpace) }

// SplitWS is s.split(/\s+/) (an empty string gives [""]).
func SplitWS(s string) []string {
	var out []string
	start := 0
	inSpace := false
	for i, c := range s {
		if IsSpace(c) {
			if !inSpace {
				out = append(out, s[start:i])
				inSpace = true
			}
		} else if inSpace {
			start = i
			inSpace = false
		}
	}
	if inSpace {
		out = append(out, "")
	} else {
		out = append(out, s[start:])
	}
	return out
}

// String is String(v) for a JSON value.
func String(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		return jsonx.JSNumber(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if e != nil {
				parts[i] = String(e)
			}
		}
		return strings.Join(parts, ",")
	case *jsonx.Obj:
		return "[object Object]"
	}
	return ""
}

// Truthy is JavaScript truthiness of a JSON value.
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case bool:
		return x
	case float64:
		return x != 0 && x == x
	case int64:
		return x != 0
	}
	return true
}

// StrictEq is === between JSON values (objects by identity).
func StrictEq(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case float64:
		switch y := b.(type) {
		case float64:
			return x == y
		case int64:
			return x == float64(y)
		}
		return false
	case int64:
		return StrictEq(float64(x), b)
	case *jsonx.Obj:
		y, ok := b.(*jsonx.Obj)
		return ok && x == y
	}
	return false
}

// Number reads a JSON number.
func Number(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	}
	return 0, false
}

// SortStrings is Array.prototype.sort() on strings (UTF-16 code unit order).
func SortStrings(s []string) {
	sort.SliceStable(s, func(i, j int) bool {
		a, b := utf16.Encode([]rune(s[i])), utf16.Encode([]rune(s[j]))
		for k := 0; k < len(a) && k < len(b); k++ {
			if a[k] != b[k] {
				return a[k] < b[k]
			}
		}
		return len(a) < len(b)
	})
}

// ------------------------------------------------------------------ URLSearchParams

// Pair is one name and value.
type Pair struct{ K, V string }

func unhex(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func percentDecode(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '+' {
			b = append(b, ' ')
			continue
		}
		if c == '%' && i+2 < len(s) {
			if h, l := unhex(s[i+1]), unhex(s[i+2]); h >= 0 && l >= 0 {
				b = append(b, byte(h<<4|l))
				i += 2
				continue
			}
		}
		b = append(b, c)
	}
	return Decode(b)
}

// ParseForm is new URLSearchParams(text) as a list of pairs.
func ParseForm(text string) []Pair {
	var out []Pair
	for _, part := range strings.Split(text, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		out = append(out, Pair{percentDecode(k), percentDecode(v)})
	}
	return out
}

// FromEntries is Object.fromEntries(pairs): the last value of a name wins,
// at the place the name first appeared.
func FromEntries(pairs []Pair) (map[string]string, []string) {
	m := map[string]string{}
	var order []string
	for _, p := range pairs {
		if _, ok := m[p.K]; !ok {
			order = append(order, p.K)
		}
		m[p.K] = p.V
	}
	return m, order
}

func formEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ':
			b.WriteByte('+')
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '*' || c == '-' || c == '.' || c == '_':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte("0123456789ABCDEF"[c>>4])
			b.WriteByte("0123456789ABCDEF"[c&15])
		}
	}
	return b.String()
}

// FormString is new URLSearchParams(pairs).toString().
func FormString(pairs []Pair) string {
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = formEscape(toWellFormed(p.K)) + "=" + formEscape(toWellFormed(p.V))
	}
	return strings.Join(parts, "&")
}

func toWellFormed(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }

// DecodeURIComponent is decodeURIComponent(s); ok=false where it would throw.
func DecodeURIComponent(s string) (string, bool) {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			b = append(b, s[i])
			continue
		}
		if i+2 >= len(s) {
			return "", false
		}
		h, l := unhex(s[i+1]), unhex(s[i+2])
		if h < 0 || l < 0 {
			return "", false
		}
		b = append(b, byte(h<<4|l))
		i += 2
	}
	if !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}

// ------------------------------------------------------------------ URL

// URL is what idp.js reads of new URL(s).
type URL struct {
	Protocol string // "https:"
	Username string
	Password string
	Hostname string
	Port     string
}

// Host is url.host.
func (u *URL) Host() string {
	if u.Port != "" {
		return u.Hostname + ":" + u.Port
	}
	return u.Hostname
}

var special = map[string]string{"http:": "80", "https:": "443", "ws:": "80", "wss:": "443", "ftp:": "21", "file:": ""}

func isSchemeChar(c byte, first bool) bool {
	alpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
	if first {
		return alpha
	}
	return alpha || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'
}

// ParseURL is new URL(s) for an absolute address; ok=false where it throws.
// It covers what the client addresses of idp need: printable ASCII text.
func ParseURL(s string) (*URL, bool) {
	s = strings.TrimFunc(s, func(r rune) bool { return r <= 0x20 })
	s = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, s)
	i := 0
	for i < len(s) && isSchemeChar(s[i], i == 0) {
		i++
	}
	if i == 0 || i >= len(s) || s[i] != ':' {
		return nil, false
	}
	u := &URL{Protocol: strings.ToLower(s[:i]) + ":"}
	rest := s[i+1:]
	defPort, isSpecial := special[u.Protocol]
	if isSpecial {
		rest = strings.TrimLeft(rest, "/\\")
	} else {
		if !strings.HasPrefix(rest, "//") {
			return u, true // an opaque or path-only address: no host
		}
		rest = rest[2:]
	}
	end := len(rest)
	for j := 0; j < len(rest); j++ {
		c := rest[j]
		if c == '/' || c == '?' || c == '#' || (isSpecial && c == '\\') {
			end = j
			break
		}
	}
	auth := rest[:end]
	if at := strings.LastIndex(auth, "@"); at >= 0 {
		info := auth[:at]
		auth = auth[at+1:]
		user, pass, _ := strings.Cut(info, ":")
		u.Username, u.Password = user, pass
		if isSpecial && auth == "" {
			return nil, false
		}
	}
	host, port := auth, ""
	if strings.HasPrefix(host, "[") {
		close := strings.Index(host, "]")
		if close < 0 {
			return nil, false
		}
		if after := host[close+1:]; after != "" {
			if after[0] != ':' {
				return nil, false
			}
			port = after[1:]
		}
		ip := net.ParseIP(host[1:close])
		if ip == nil || ip.To4() != nil && !strings.Contains(host[1:close], ":") {
			return nil, false
		}
		host = "[" + ipv6String(ip) + "]"
	} else if c := strings.LastIndex(host, ":"); c >= 0 {
		host, port = host[:c], host[c+1:]
	}
	if port != "" {
		for _, c := range port {
			if c < '0' || c > '9' {
				return nil, false
			}
		}
		n, err := strconv.Atoi(port)
		if err != nil || n > 65535 {
			return nil, false
		}
		port = strconv.Itoa(n)
		if port == defPort {
			port = ""
		}
	}
	if isSpecial {
		if host == "" && u.Protocol != "file:" {
			return nil, false
		}
		if !strings.HasPrefix(host, "[") {
			h, ok := DecodeURIComponentLoose(host)
			if !ok {
				return nil, false
			}
			h = strings.ToLower(h)
			if strings.ContainsAny(h, " #%/:<>?@[\\]^|\x00") {
				return nil, false
			}
			if v4, isNum, ok := parseIPv4(h); isNum {
				if !ok {
					return nil, false
				}
				h = v4
			}
			host = h
		}
	} else if strings.ContainsAny(host, " #/<>?@[\\]^|") {
		return nil, false
	}
	u.Hostname, u.Port = host, port
	return u, true
}

// DecodeURIComponentLoose percent-decodes, leaving bad escapes as they are.
func DecodeURIComponentLoose(s string) (string, bool) {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if h, l := unhex(s[i+1]), unhex(s[i+2]); h >= 0 && l >= 0 {
				b = append(b, byte(h<<4|l))
				i += 2
				continue
			}
		}
		b = append(b, s[i])
	}
	return string(b), utf8.Valid(b)
}

// parseIPv4 is the WHATWG IPv4 parser: isNum when the last label is a number.
func parseIPv4(h string) (string, bool, bool) {
	parts := strings.Split(h, ".")
	if parts[len(parts)-1] == "" && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	last := parts[len(parts)-1]
	if _, ok := ipv4Number(last); !ok {
		allDigits := last != ""
		for _, c := range last {
			if c < '0' || c > '9' {
				allDigits = false
			}
		}
		if !allDigits {
			return "", false, false
		}
	}
	if len(parts) > 4 {
		return "", true, false
	}
	var nums []uint64
	for _, p := range parts {
		n, ok := ipv4Number(p)
		if !ok {
			return "", true, false
		}
		nums = append(nums, n)
	}
	for _, n := range nums[:len(nums)-1] {
		if n > 255 {
			return "", true, false
		}
	}
	lastN := nums[len(nums)-1]
	if lastN >= 1<<(8*(5-len(nums))) {
		return "", true, false
	}
	v := lastN
	for i, n := range nums[:len(nums)-1] {
		v += n << (8 * (3 - i))
	}
	return strconv.Itoa(int(v>>24)) + "." + strconv.Itoa(int(v>>16&255)) + "." + strconv.Itoa(int(v>>8&255)) + "." + strconv.Itoa(int(v&255)), true, true
}

func ipv4Number(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	base := 10
	if len(s) >= 2 && (s[:2] == "0x" || s[:2] == "0X") {
		base, s = 16, s[2:]
	} else if len(s) >= 2 && s[0] == '0' {
		base, s = 8, s[1:]
	}
	if s == "" {
		return 0, true
	}
	n, err := strconv.ParseUint(s, base, 64)
	return n, err == nil
}

func ipv6String(ip net.IP) string {
	ip = ip.To16()
	var p [8]uint16
	for i := range p {
		p[i] = uint16(ip[2*i])<<8 | uint16(ip[2*i+1])
	}
	best, bestLen := -1, 1
	for i := 0; i < 8; {
		if p[i] != 0 {
			i++
			continue
		}
		j := i
		for j < 8 && p[j] == 0 {
			j++
		}
		if j-i > bestLen {
			best, bestLen = i, j-i
		}
		i = j
	}
	var b strings.Builder
	for i := 0; i < 8; i++ {
		if i == best {
			b.WriteString("::")
			i += bestLen - 1
			continue
		}
		if b.Len() > 0 && !strings.HasSuffix(b.String(), ":") {
			b.WriteByte(':')
		}
		b.WriteString(strconv.FormatUint(uint64(p[i]), 16))
	}
	return b.String()
}
