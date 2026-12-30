package passkey

import (
	"encoding/hex"
	"math/big"
	"testing"
)

func TestVectors(t *testing.T) {
	d, _ := new(big.Int).SetString("123456789abcdef123456789abcdef123456789abcdef", 16)
	kp := newKeyPair("es256", d, nil, nil)
	t.Logf("ES %s", hex.EncodeToString(kp.Sign([]byte("hello"))))
	t.Logf("ESP %s", hex.EncodeToString(kp.PKCS8()))
	t.Logf("ESC %s", hex.EncodeToString(kp.cose()))
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i)
	}
	ed := newKeyPair("eddsa", nil, seed, nil)
	t.Logf("ED %s", hex.EncodeToString(ed.Sign([]byte("hello"))))
	t.Logf("EDP %s", hex.EncodeToString(ed.SPKI()))
	k2, err := FromPKCS8(kp.PKCS8())
	if err != nil || k2.ecD.Cmp(d) != 0 {
		t.Fatal(err)
	}
	if !ES256Verify(kp.SPKI(), kp.Sign([]byte("x")), []byte("x")) {
		t.Fatal("verify")
	}
}
