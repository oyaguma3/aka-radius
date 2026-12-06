package pseudonym

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"io"
)

// 再認証の文脈に持つ鍵（MK・K_re・K_encr・K_aut）を、Valkey に書く前に包む（MVP の設計概要 §8.6）。
// 包む鍵は、仮名の鍵から HKDF-SHA256 で導いた AES-256-GCM の鍵（仮名の鍵そのものは使わない）。
// 鍵のファイルは Valkey のバックアップと別に保管するので、Valkey のバックアップだけでは文脈の鍵を取り出せない。

// sealInfo は HKDF の info（用途の印。変えると前に包んだものは開けない）
const sealInfo = "aka-radius reauth context v1"

// ErrSealed は、包んだものを開けない（鍵の印に当たる鍵がない、壊れている、付け足しのデータが違う）。
var ErrSealed = errors.New("pseudonym: cannot open the sealed secret")

func newSealer(key []byte) (cipher.AEAD, error) {
	derived, err := hkdf.Key(sha256.New, key, nil, sealInfo, keySize)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// SealSecret は plaintext を、発行に使う世代の鍵で包む。aad は付け足しのデータ（開けるときに同じ値が要る）。
// 出力は、鍵の印 1 オクテット ‖ ノンス 12 オクテット ‖ 暗号文とタグ。
func (k *Keyring) SealSecret(aad, plaintext []byte) ([]byte, error) {
	aead := k.aeads[k.issuing]
	out := make([]byte, 1+aead.NonceSize(), 1+aead.NonceSize()+len(plaintext)+aead.Overhead())
	out[0] = byte(k.issuing)
	if _, err := io.ReadFull(k.random, out[1:]); err != nil {
		return nil, err
	}
	return aead.Seal(out, out[1:], plaintext, aad), nil
}

// OpenSecret は SealSecret で包んだものを開ける。開けなければ ErrSealed。
func (k *Keyring) OpenSecret(aad, sealed []byte) ([]byte, error) {
	if len(sealed) < 1 || int(sealed[0]) >= maxIndicators || k.aeads[sealed[0]] == nil {
		return nil, ErrSealed
	}
	aead := k.aeads[sealed[0]]
	if len(sealed) < 1+aead.NonceSize()+aead.Overhead() {
		return nil, ErrSealed
	}
	nonce, ciphertext := sealed[1:1+aead.NonceSize()], sealed[1+aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, ErrSealed
	}
	return plaintext, nil
}
