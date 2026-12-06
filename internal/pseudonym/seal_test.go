package pseudonym

import (
	"bytes"
	"errors"
	"testing"
)

func TestSealAndOpen(t *testing.T) {
	old := ring(t, "3="+keyA)
	both := ring(t, "3="+keyA+"\n4="+keyB)
	secret := []byte("MK and K_encr and K_aut")
	aad := []byte("4abc|440109999200001")

	sealed, err := old.SealSecret(aad, secret)
	if err != nil {
		t.Fatal(err)
	}
	if sealed[0] != 3 || bytes.Contains(sealed, secret) {
		t.Fatalf("sealed = %x", sealed)
	}
	again, _ := old.SealSecret(aad, secret)
	if bytes.Equal(sealed, again) {
		t.Fatal("the same output twice (the nonce was reused)")
	}
	// 新しい世代を足した後も、古い世代で包んだものは開く。新しく包むのは最後の行の世代
	if got, err := both.OpenSecret(aad, sealed); err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("opened = %q, %v", got, err)
	}
	if s, _ := both.SealSecret(aad, secret); s[0] != 4 {
		t.Fatalf("indicator = %d, want 4", s[0])
	}

	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	for name, tt := range map[string]struct {
		k      *Keyring
		aad    []byte
		sealed []byte
	}{
		"付け足しのデータが違う": {old, []byte("4abc|440109999200002"), sealed},
		"1 ビット変えた":    {old, aad, tampered},
		"鍵を外した":       {ring(t, "4="+keyB), aad, sealed},
		"同じ印で鍵が違う":    {ring(t, "3="+keyB), aad, sealed},
		"短い":          {old, aad, sealed[:8]},
		"空":           {old, aad, nil},
		"印が範囲の外":      {old, aad, append([]byte{200}, sealed[1:]...)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := tt.k.OpenSecret(tt.aad, tt.sealed); !errors.Is(err, ErrSealed) {
				t.Fatalf("err = %v, want ErrSealed", err)
			}
		})
	}
}
