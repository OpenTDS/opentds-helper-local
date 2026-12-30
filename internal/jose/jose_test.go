package jose

import (
	"encoding/hex"
	"testing"
)

// RFC 7914 section 12, and Node's crypto.scryptSync('pw', 'salt', 32, {N: 4096}).
func TestScrypt(t *testing.T) {
	k, _ := Scrypt([]byte("password"), []byte("NaCl"), 1024, 8, 16, 64)
	want := "fdbabe1c9d3472007856e7190d01e9fe7c6ad7cbc8237830e77376634b3731622eaf30d92e22a3886ff109279d9830dac727afb94a83ee6d8360cbdfa2cc0640"
	if hex.EncodeToString(k) != want {
		t.Fatalf("scrypt: %x", k)
	}
}

func TestB64Lenient(t *testing.T) {
	if got := hex.EncodeToString(B64Lenient("ab!c*d=ef")); got != "69b71d" {
		t.Fatal(got)
	}
	if got := hex.EncodeToString(B64Lenient("a-b_c+d/e")); got != "6be6ff73e77f" {
		t.Fatal(got)
	}
}
