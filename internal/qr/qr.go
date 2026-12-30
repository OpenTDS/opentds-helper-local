// Package qr ports src/qr.py: a byte-mode QR encoder with PNG, SVG and HTML output.
package qr

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math/bits"
	"strconv"
	"strings"

	"helperapi/internal/api"
	"helperapi/internal/jsonx"
)

type grp struct{ count, dlen int }

type blockSpec struct {
	ec   int
	spec []grp
}

var eclBits = map[string]int{"L": 1, "M": 0, "Q": 3, "H": 2}
var eclIndex = map[string]int{"L": 0, "M": 1, "Q": 2, "H": 3}

var expT [512]int
var logT [256]int

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		expT[i] = x
		logT[x] = i
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11D
		}
	}
	for i := 255; i < 512; i++ {
		expT[i] = expT[i-255]
	}
}

func gfMul(a, b int) int {
	if a == 0 || b == 0 {
		return 0
	}
	return expT[logT[a]+logT[b]]
}

func genPoly(n int) []int {
	g := []int{1}
	for i := 0; i < n; i++ {
		ng := make([]int, len(g)+1)
		for j, c := range g {
			ng[j] ^= c
			ng[j+1] ^= gfMul(c, expT[i])
		}
		g = ng
	}
	return g
}

func rsEC(data []int, n int) []int {
	g := genPoly(n)
	rem := append(append([]int{}, data...), make([]int, n)...)
	for i := range data {
		c := rem[i]
		if c != 0 {
			for j := range g {
				rem[i+j] ^= gfMul(g[j], c)
			}
		}
	}
	return rem[len(data):]
}

func capacityBits(v int, ecl string) int {
	t := 0
	for _, g := range blocks[v][eclIndex[ecl]].spec {
		t += g.count * g.dlen
	}
	return t * 8
}

func countBits(v int) int {
	if v <= 9 {
		return 8
	}
	return 16
}

func chooseVersion(nbytes int, ecl string, minv int) int {
	if minv < 1 {
		minv = 1
	}
	for v := minv; v <= 40; v++ {
		if 4+countBits(v)+nbytes*8 <= capacityBits(v, ecl) {
			return v
		}
	}
	return 0
}

func encodeData(payload []byte, version int, ecl string) []int {
	var bitsl []int
	put := func(val, n int) {
		for i := n - 1; i >= 0; i-- {
			bitsl = append(bitsl, (val>>i)&1)
		}
	}
	put(0b0100, 4)
	put(len(payload), countBits(version))
	for _, b := range payload {
		put(int(b), 8)
	}
	cp := capacityBits(version, ecl)
	t := cp - len(bitsl)
	if t > 4 {
		t = 4
	}
	put(0, t)
	for len(bitsl)%8 != 0 {
		bitsl = append(bitsl, 0)
	}
	var words []int
	for i := 0; i < len(bitsl); i += 8 {
		w := 0
		for _, b := range bitsl[i:min(i+8, len(bitsl))] {
			w = w<<1 | b
		}
		words = append(words, w)
	}
	nPad := cp/8 - len(words)
	for i := 0; i < nPad; i++ {
		if i%2 == 0 {
			words = append(words, 0xEC)
		} else {
			words = append(words, 0x11)
		}
	}
	bs := blocks[version][eclIndex[ecl]]
	var dblocks, eblocks [][]int
	pos := 0
	for _, g := range bs.spec {
		for k := 0; k < g.count; k++ {
			blk := words[pos : pos+g.dlen]
			pos += g.dlen
			dblocks = append(dblocks, blk)
			eblocks = append(eblocks, rsEC(blk, bs.ec))
		}
	}
	maxLen := 0
	for _, b := range dblocks {
		maxLen = max(maxLen, len(b))
	}
	var out []int
	for i := 0; i < maxLen; i++ {
		for _, b := range dblocks {
			if i < len(b) {
				out = append(out, b[i])
			}
		}
	}
	for i := 0; i < bs.ec; i++ {
		for _, b := range eblocks {
			out = append(out, b[i])
		}
	}
	return out
}

func bitLen(x int) int { return bits.Len(uint(x)) }

func bch(data, gen, genBits int) int {
	d := data << genBits
	for bitLen(d) > genBits {
		d ^= gen << (bitLen(d) - bitLen(gen))
	}
	return d
}

func maskAt(k, r, c int) bool {
	switch k {
	case 0:
		return (r+c)%2 == 0
	case 1:
		return r%2 == 0
	case 2:
		return c%3 == 0
	case 3:
		return (r+c)%3 == 0
	case 4:
		return (r/2+c/3)%2 == 0
	case 5:
		return (r*c)%2+(r*c)%3 == 0
	case 6:
		return ((r*c)%2+(r*c)%3)%2 == 0
	default:
		return ((r+c)%2+(r*c)%3)%2 == 0
	}
}

func placeFormat(m [][]int, size int, ecl string, mask int) {
	v := eclBits[ecl]<<3 | mask
	b15 := ((v << 10) | bch(v, 0x537, 10)) ^ 0x5412
	for i := 0; i < 15; i++ {
		b := (b15 >> i) & 1
		switch {
		case i <= 5:
			m[i][8] = b
		case i == 6:
			m[7][8] = b
		case i == 7:
			m[8][8] = b
		case i == 8:
			m[8][7] = b
		default:
			m[8][14-i] = b
		}
		if i <= 7 {
			m[8][size-1-i] = b
		} else {
			m[size-15+i][8] = b
		}
	}
}

func placeVersion(m [][]int, size, version int) {
	b18 := (version << 12) | bch(version, 0x1F25, 12)
	for i := 0; i < 18; i++ {
		b := (b18 >> i) & 1
		m[i/3][size-11+i%3] = b
		m[size-11+i%3][i/3] = b
	}
}

var pat1 = []int{1, 0, 1, 1, 1, 0, 1, 0, 0, 0, 0}
var pat2 = []int{0, 0, 0, 0, 1, 0, 1, 1, 1, 0, 1}

func eq(a, b []int) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func penalty(m [][]int, size int) int {
	total := 0
	line := make([]int, size)
	scan := func() {
		run, prev := 0, -1
		for _, v := range line {
			if v == prev {
				run++
			} else {
				if run >= 5 {
					total += 3 + (run - 5)
				}
				run, prev = 1, v
			}
		}
		if run >= 5 {
			total += 3 + (run - 5)
		}
		for i := 0; i < len(line)-10; i++ {
			if eq(line[i:i+11], pat1) {
				total += 40
			}
			if eq(line[i:i+11], pat2) {
				total += 40
			}
		}
	}
	for r := 0; r < size; r++ {
		copy(line, m[r])
		scan()
	}
	for c := 0; c < size; c++ {
		for r := 0; r < size; r++ {
			line[r] = m[r][c]
		}
		scan()
	}
	for r := 0; r < size-1; r++ {
		for c := 0; c < size-1; c++ {
			b := m[r][c] + m[r][c+1] + m[r+1][c] + m[r+1][c+1]
			if b == 0 || b == 4 {
				total += 3
			}
		}
	}
	dark := 0
	for _, row := range m {
		for _, v := range row {
			dark += v
		}
	}
	d := dark*100/(size*size) - 50
	if d < 0 {
		d = -d
	}
	total += 10 * (d / 5)
	return total
}

func buildMatrix(version int, ecl string, codewords []int) ([][]int, int, int) {
	size := version*4 + 17
	m := make([][]int, size)
	for i := range m {
		m[i] = make([]int, size)
		for j := range m[i] {
			m[i][j] = -1
		}
	}
	in := func(a, b int, x ...int) bool {
		for _, v := range x {
			if a == v || b == v {
				return true
			}
		}
		return false
	}
	finder := func(r, c int) {
		for dr := -1; dr < 8; dr++ {
			for dc := -1; dc < 8; dc++ {
				rr, cc := r+dr, c+dc
				if rr >= 0 && rr < size && cc >= 0 && cc < size {
					inring := in(dr, dc, 0, 6)
					core := dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4
					outside := in(dr, dc, -1, 7)
					if outside {
						m[rr][cc] = 0
					} else if inring || core {
						m[rr][cc] = 1
					} else {
						m[rr][cc] = 0
					}
				}
			}
		}
	}
	finder(0, 0)
	finder(0, size-7)
	finder(size-7, 0)
	for i := 0; i < size; i++ {
		if m[6][i] == -1 {
			m[6][i] = 1 - i%2
		}
		if m[i][6] == -1 {
			m[i][6] = 1 - i%2
		}
	}
	if coords := align[version]; len(coords) > 0 {
		last := coords[len(coords)-1]
		for _, r := range coords {
			for _, c := range coords {
				if (r == 6 && c == 6) || (r == 6 && c == last) || (r == last && c == 6) {
					continue
				}
				for dr := -2; dr <= 2; dr++ {
					for dc := -2; dc <= 2; dc++ {
						if max(abs(dr), abs(dc)) != 1 {
							m[r+dr][c+dc] = 1
						} else {
							m[r+dr][c+dc] = 0
						}
					}
				}
			}
		}
	}
	m[size-8][8] = 1
	reserved := make([][]bool, size)
	for r := range reserved {
		reserved[r] = make([]bool, size)
		for c := range reserved[r] {
			reserved[r][c] = m[r][c] != -1
		}
	}
	for i := 0; i < 9; i++ {
		reserved[8][i] = true
		reserved[i][8] = true
	}
	for i := 0; i < 8; i++ {
		reserved[8][size-1-i] = true
		reserved[size-1-i][8] = true
	}
	if version >= 7 {
		for i := 0; i < 6; i++ {
			for j := 0; j < 3; j++ {
				reserved[size-11+j][i] = true
				reserved[i][size-11+j] = true
			}
		}
	}
	var bitsl []int
	for _, w := range codewords {
		for i := 0; i < 8; i++ {
			bitsl = append(bitsl, (w>>(7-i))&1)
		}
	}
	idx, up, col := 0, true, size-1
	for col > 0 {
		if col == 6 {
			col--
		}
		for k := 0; k < size; k++ {
			r := k
			if up {
				r = size - 1 - k
			}
			for _, c := range []int{col, col - 1} {
				if !reserved[r][c] {
					if idx < len(bitsl) {
						m[r][c] = bitsl[idx]
					} else {
						m[r][c] = 0
					}
					idx++
				}
			}
		}
		up = !up
		col -= 2
	}
	bestP, bestMask := -1, 0
	var best [][]int
	for mk := 0; mk < 8; mk++ {
		cand := make([][]int, size)
		for r := range m {
			cand[r] = append([]int{}, m[r]...)
		}
		for r := 0; r < size; r++ {
			for c := 0; c < size; c++ {
				if !reserved[r][c] && maskAt(mk, r, c) {
					cand[r][c] ^= 1
				}
			}
		}
		placeFormat(cand, size, ecl, mk)
		if version >= 7 {
			placeVersion(cand, size, version)
		}
		p := penalty(cand, size)
		if best == nil || p < bestP {
			bestP, bestMask, best = p, mk, cand
		}
	}
	return best, bestMask, size
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// PNG is png() in qr.py: 8-bit greyscale. (zlib output may differ in bytes
// from CPython's zlib; the decoded image is identical.)
func PNG(matrix [][]int, size, scale, border int) []byte {
	dim := (size + border*2) * scale
	var rows bytes.Buffer
	blank := bytes.Repeat([]byte{255}, dim)
	for i := 0; i < border*scale; i++ {
		rows.WriteByte(0)
		rows.Write(blank)
	}
	for r := 0; r < size; r++ {
		var line bytes.Buffer
		line.Write(bytes.Repeat([]byte{255}, border*scale))
		for c := 0; c < size; c++ {
			v := byte(255)
			if matrix[r][c] != 0 {
				v = 0
			}
			line.Write(bytes.Repeat([]byte{v}, scale))
		}
		line.Write(bytes.Repeat([]byte{255}, border*scale))
		for i := 0; i < scale; i++ {
			rows.WriteByte(0)
			rows.Write(line.Bytes())
		}
	}
	for i := 0; i < border*scale; i++ {
		rows.WriteByte(0)
		rows.Write(blank)
	}
	chunk := func(tag string, data []byte) []byte {
		var b bytes.Buffer
		binary.Write(&b, binary.BigEndian, uint32(len(data)))
		b.WriteString(tag)
		b.Write(data)
		binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(append([]byte(tag), data...)))
		return b.Bytes()
	}
	var z bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&z, zlib.BestCompression)
	zw.Write(rows.Bytes())
	zw.Close()
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], uint32(dim))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(dim))
	ihdr[8] = 8
	var out bytes.Buffer
	out.WriteString("\x89PNG\r\n\x1a\n")
	out.Write(chunk("IHDR", ihdr))
	out.Write(chunk("IDAT", z.Bytes()))
	out.Write(chunk("IEND", nil))
	return out.Bytes()
}

// Make is make() in qr.py.
func Make(text, ecl string, minv int) ([][]int, int, int, int, error) {
	payload := []byte(text)
	version := chooseVersion(len(payload), ecl, minv)
	if version == 0 {
		return nil, 0, 0, 0, fmt.Errorf("too much data for a QR code at this error level")
	}
	words := encodeData(payload, version, ecl)
	matrix, mask, size := buildMatrix(version, ecl, words)
	return matrix, size, version, mask, nil
}

// SVG is svg() in qr.py.
func SVG(matrix [][]int, size, scale, border int) string {
	span := size + border*2
	dim := span * scale
	var d strings.Builder
	for r := 0; r < size; r++ {
		c := 0
		for c < size {
			if matrix[r][c] != 0 {
				start := c
				for c < size && matrix[r][c] != 0 {
					c++
				}
				fmt.Fprintf(&d, "M%d %dh%dv1h-%dz", border+start, border+r, c-start, c-start)
			} else {
				c++
			}
		}
	}
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" `+
		`viewBox="0 0 %d %d" shape-rendering="crispEdges" role="img">`+
		`<rect width="%d" height="%d" fill="#fff"/>`+
		`<path fill="#000" d="%s"/></svg>`, dim, dim, span, span, span, span, d.String())
}

// ---------------------------------------------------------------- HTTP layer

const maxText = 2900
const eccHint = "L recovers ~7% damage, M ~15%, Q ~25%, H ~30% - higher costs capacity"
const textHint = "qr/get?text=hello%20world , or text64=BASE64 for anything containing + & % or #"

var eccPct = map[string]string{"L": "~7% recoverable", "M": "~15% recoverable", "Q": "~25% recoverable", "H": "~30% recoverable"}

// Esc is esc() in qr.py.
func Esc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;").Replace(s)
}

type built struct {
	matrix [][]int
	size   int
	png    []byte
	meta   *jsonx.Obj
	text   string
	ecc    string
	ver    int
	mask   int
	scale  int
	border int
}

func readParams(req *api.Req) (string, string, int, int, int) {
	t, _ := req.Get("text")
	t64, _ := req.Get("text64")
	if t != "" && t64 != "" {
		api.Fail(400, "Send either 'text' or 'text64', not both.")
	}
	text, _, ok := req.TextOr64("text", false)
	if !ok || text == "" {
		api.Fail(400, "Missing required query parameter 'text' (or 'text64').", "hint", textHint)
	}
	if n := len(text); n > maxText {
		api.Fail(400, "Text is too long for a QR code.", "bytes", n, "maximum", maxText,
			"hint", "the limit falls as the error-correction level rises; ecc=L holds the most")
	}
	ecc := upper(req.TextOr("ecc", "M"))
	if _, ok := eclIndex[ecc]; !ok {
		api.Fail(400, "'ecc' must be one of L, M, Q, H.", "received", ecc,
			"allowed", []any{"L", "M", "Q", "H"}, "hint", eccHint)
	}
	scale, _ := req.Integer("scale", api.IntOpts{Default: 8, Lo: api.I64(1), Hi: api.I64(40)})
	border, _ := req.Integer("border", api.IntOpts{Default: 4, Lo: api.I64(0), Hi: api.I64(16)})
	minv, _ := req.Integer("version", api.IntOpts{Default: 1, Lo: api.I64(1), Hi: api.I64(40)})
	return text, ecc, int(scale), int(border), int(minv)
}

func upper(s string) string {
	return strings.ToUpper(strings.ReplaceAll(s, "ß", "SS"))
}

func build(text, ecc string, scale, border, minv int) *built {
	matrix, size, version, mask, err := Make(text, ecc, minv)
	if err != nil {
		api.Fail(400, err.Error(), "bytes", len(text), "ecc", ecc, "hint", "use a lower ecc level or shorter text")
	}
	data := PNG(matrix, size, scale, border)
	meta := jsonx.O("text", text, "bytes", len(text), "ecc", ecc, "version", version, "modules", size,
		"mask", mask, "scale", scale, "border", border, "pixels", (size+border*2)*scale, "pngBytes", len(data))
	return &built{matrix, size, data, meta, text, ecc, version, mask, scale, border}
}

func renderPage(b *built, action string) string {
	b64 := base64.StdEncoding.EncodeToString(b.png)
	hidden := `<input type="hidden" name="format" value="html">`
	for _, nv := range [][2]string{{"ecc", b.ecc}, {"scale", strconv.Itoa(b.scale)}, {"border", strconv.Itoa(b.border)}} {
		hidden += fmt.Sprintf(`<input type="hidden" name="%s" value="%s">`, nv[0], Esc(nv[1]))
	}
	alt := b.text
	if r := []rune(alt); len(r) > 120 {
		alt = string(r[:120])
	}
	out := page
	for _, tv := range [][2]string{
		{"__B64__", b64}, {"__ALT__", Esc(alt)}, {"__TEXT__", Esc(b.text)},
		{"__PX__", strconv.Itoa((b.size + b.border*2) * b.scale)}, {"__VER__", strconv.Itoa(b.ver)},
		{"__MOD__", strconv.Itoa(b.size)}, {"__ECC__", b.ecc}, {"__ECCPCT__", eccPct[b.ecc]},
		{"__BYTES__", strconv.Itoa(len(b.text))}, {"__MASK__", strconv.Itoa(b.mask)},
		{"__PNGB__", strconv.Itoa(len(b.png))}, {"__ACTION__", Esc(action)}, {"__HIDDEN__", hidden},
	} {
		out = strings.ReplaceAll(out, tv[0], tv[1])
	}
	return out
}

func doGet(req *api.Req) (resp *api.Response) {
	fmtName := strings.ToLower(req.TextOr("format", "json"))
	if fmtName != "json" && fmtName != "svg" && fmtName != "html" {
		api.Fail(400, "'format' must be json, svg or html.", "received", fmtName, "allowed", []any{"json", "svg", "html"})
	}
	action := req.Event.BaseURL + "/qr/get"
	var b *built
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				e, ok := rec.(*api.ApiError)
				if !ok || fmtName != "html" {
					panic(rec)
				}
				example := action + "?format=html&text=hello%20world"
				hint := ""
				if h, ok := e.Extra.Get("hint"); ok {
					hint = fmt.Sprint(h)
				}
				body := fmt.Sprintf(errorPage, Esc(e.Message), Esc(hint), Esc(example), Esc(example))
				resp = api.Raw(e.Status, []byte(body), "text/html; charset=utf-8")
			}
		}()
		text, ecc, scale, border, minv := readParams(req)
		b = build(text, ecc, scale, border, minv)
	}()
	if resp != nil {
		return resp
	}
	switch fmtName {
	case "svg":
		return api.Raw(200, []byte(SVG(b.matrix, b.size, b.scale, b.border)), "image/svg+xml; charset=utf-8")
	case "html":
		return api.Raw(200, []byte(renderPage(b, action)), "text/html; charset=utf-8")
	}
	out := b.meta.Copy()
	p := base64.StdEncoding.EncodeToString(b.png)
	out.Set("png", p)
	out.Set("dataUri", "data:image/png;base64,"+p)
	return api.RespondPy(200, out)
}

// New is the qr service.
func New() *api.Service {
	return &api.Service{Name: "qr", Flavor: api.Python,
		Routes: map[string]api.Handler{"get": doGet},
		Index: func() *jsonx.Obj {
			return jsonx.O("description", "QR codes from text: JSON (PNG as base64), SVG, or an HTML page.")
		}}
}
