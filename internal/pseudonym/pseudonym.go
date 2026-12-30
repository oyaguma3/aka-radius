// Package pseudonym は、仮名（EAP-AKA・EAP-AKA' の pseudonym の ID）を作り、IMSI に戻す。
//
// 「仮名 → IMSI」の対応表は持たない。IMSI をサーバーの鍵で暗号化したものを仮名にする（3GPP TS 33.234 §6.4 と同じ考え方）。
// 対応表を持たないので、Valkey を戻しても発行済みの仮名は読める。鍵のファイルを失うと、発行済みの仮名はすべて読めなくなる。
//
// 仮名（@ より前）の形は 23 文字:
//
//	先頭の 1 文字（EAP-AKA は 2、EAP-AKA' は 7）＋ base64url の 22 文字（鍵の印 4 ビット ‖ AES-256 の 1 ブロック 128 ビット）
//
// ブロックの平文は 16 オクテット:
//
//	IMSI 8 オクテット（1 桁 4 ビット。15 桁の上の 4 ビットは 1 で埋める）‖ 発行の時刻 3 オクテット（Unix 時間の「時」）‖ 乱数 5 オクテット
//
// TS 33.234 と違うのは、鍵が AES-256 であること、発行の時刻を入れること（期限を鍵の入れ替えと切り離す）、文字が base64url であること。
// 改ざんとでたらめな値は、戻した平文の形（埋め、数字、発行の時刻）で見分ける。仮名は認証の材料ではない（この後に EAP-AKA の認証がある）。
package pseudonym

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// PrefixAKA・PrefixAKAPrime は仮名の先頭の文字（3GPP TS 23.003）
	PrefixAKA      = '2'
	PrefixAKAPrime = '7'

	// Length は仮名（@ より前）の長さ
	Length = 23

	keySize       = 32 // AES-256
	maxIndicators = 16 // 鍵の印は 4 ビット
	imsiDigits    = 15
	// futureSkew は、発行の時刻が今より先でも受ける幅（発行の時刻は「時」に切り捨てるので、時計のずれの分だけ見ればよい）
	futureSkew = time.Hour
)

var (
	// ErrNotPseudonym は、長さ・先頭の文字・符号が仮名の形でない。
	ErrNotPseudonym = errors.New("pseudonym: not in the pseudonym format")
	// ErrUnknownKey は、鍵の印に当たる鍵がない（鍵を捨てた後の古い仮名か、でたらめな値）。
	ErrUnknownKey = errors.New("pseudonym: no key for the key indicator")
	// ErrInvalid は、戻した平文が IMSI の形でない（改ざん、でたらめな値、違う鍵）。
	ErrInvalid = errors.New("pseudonym: the decrypted block is not valid")
	// ErrExpired は、発行から期限を過ぎている。
	ErrExpired = errors.New("pseudonym: expired")
	// ErrNoKeys は、鍵が 1 つもない。
	ErrNoKeys = errors.New("pseudonym: no keys")
)

// Keyring は仮名の鍵の組（世代つき）。読み直しのときは新しい Keyring に差し替える（中身は変えない）。
type Keyring struct {
	blocks  [maxIndicators]cipher.Block
	aeads   [maxIndicators]cipher.AEAD // 再認証の文脈の鍵を包む鍵（seal.go。仮名の鍵から導く）
	issuing int                        // 発行に使う鍵の印。鍵がなければ -1
	count   int
	random  io.Reader
}

// LoadFile は鍵のファイルを読む。
//
// 1 行に 1 つ、「<鍵の印 0〜15>=<64 桁の 16 進>」。# で始まる行と空の行は読み飛ばす。最後の行の鍵で発行し、ほかの鍵は読むだけに使う。
func LoadFile(path string) (*Keyring, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Parse(f)
}

// Parse は鍵のファイルの中身を読む（形は LoadFile と同じ）。鍵の値は誤りの文に出さない。
func Parse(r io.Reader) (*Keyring, error) {
	set, err := ParseKeyLines(r, "pseudonym keys")
	if err != nil {
		return nil, err
	}
	k := &Keyring{issuing: set.Issuing, count: set.Count, random: rand.Reader}
	for i, key := range set.Keys {
		if key == nil {
			continue
		}
		if k.blocks[i], err = aes.NewCipher(key); err != nil {
			return nil, fmt.Errorf("pseudonym keys: key indicator %d: %w", i, err)
		}
		if k.aeads[i], err = newSealer(key); err != nil {
			return nil, fmt.Errorf("pseudonym keys: key indicator %d: %w", i, err)
		}
	}
	return k, nil
}

// MaxIndicators は鍵の印の数（0〜15）、KeySize は鍵の長さ（オクテット）。
const (
	MaxIndicators = maxIndicators
	KeySize       = keySize
)

// KeySet は、鍵のファイルから読んだ鍵（鍵の印ごと。ない印は nil）。Issuing は最後の行の鍵の印、Count は鍵の数。
type KeySet struct {
	Keys    [maxIndicators][]byte
	Issuing int
	Count   int
}

// ParseKeyLines は、鍵のファイルの形（1 行に「<鍵の印 0〜15>=<64 桁の 16 進>」。# で始まる行と空の行は読み飛ばす）を読む。
// 仮名の鍵のファイルと、同じ形のほかの鍵のファイル（CUI の鍵）で使う。label は誤りの文の頭に付ける名前。
// 鍵が 1 つもなければ ErrNoKeys を返す。鍵の値は誤りの文に出さない。
func ParseKeyLines(r io.Reader, label string) (KeySet, error) {
	set := KeySet{Issuing: -1}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		ind, hexKey, ok := strings.Cut(line, "=")
		if !ok {
			return KeySet{}, fmt.Errorf("%s: line %d: want <indicator>=<64 hex digits>", label, n)
		}
		i, err := strconv.Atoi(strings.TrimSpace(ind))
		if err != nil || i < 0 || i >= maxIndicators {
			return KeySet{}, fmt.Errorf("%s: line %d: the key indicator must be 0 to %d", label, n, maxIndicators-1)
		}
		key, err := hex.DecodeString(strings.TrimSpace(hexKey))
		if err != nil || len(key) != keySize {
			return KeySet{}, fmt.Errorf("%s: line %d: the key must be %d hex digits", label, n, keySize*2)
		}
		if set.Keys[i] != nil {
			return KeySet{}, fmt.Errorf("%s: line %d: the key indicator %d appears twice", label, n, i)
		}
		set.Keys[i] = key
		set.Issuing = i
		set.Count++
	}
	if err := sc.Err(); err != nil {
		return KeySet{}, fmt.Errorf("%s: %w", label, err)
	}
	if set.Count == 0 {
		return KeySet{}, ErrNoKeys
	}
	return set, nil
}

// GenerateLine は、鍵のファイルに足す 1 行（新しい鍵）を作る。
func GenerateLine(indicator int) (string, error) {
	if indicator < 0 || indicator >= maxIndicators {
		return "", fmt.Errorf("the key indicator must be 0 to %d", maxIndicators-1)
	}
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return "", err
	}
	return strconv.Itoa(indicator) + "=" + hex.EncodeToString(key), nil
}

// Count は鍵の数、Issuing は発行に使う鍵の印を返す（起動と読み直しのログ用）。
func (k *Keyring) Count() int   { return k.count }
func (k *Keyring) Issuing() int { return k.issuing }

// Issue は imsi の新しい仮名（@ より前の 23 文字）を作る。prefix は PrefixAKA か PrefixAKAPrime。
// 乱数を含むので、同じ IMSI でも呼ぶたびに違う値になる。
func (k *Keyring) Issue(prefix byte, imsi string, now time.Time) (string, error) {
	if prefix != PrefixAKA && prefix != PrefixAKAPrime {
		return "", fmt.Errorf("pseudonym: unsupported prefix %q", prefix)
	}
	var block [aes.BlockSize]byte
	if err := packIMSI(block[:8], imsi); err != nil {
		return "", err
	}
	hours := now.Unix() / 3600
	if hours < 0 || hours >= 1<<24 {
		return "", errors.New("pseudonym: the time is out of range")
	}
	block[8], block[9], block[10] = byte(hours>>16), byte(hours>>8), byte(hours)
	if _, err := io.ReadFull(k.random, block[11:]); err != nil {
		return "", err
	}
	k.blocks[k.issuing].Encrypt(block[:], block[:])

	return string(prefix) + EncodeTagged(k.issuing, block), nil
}

// TaggedLength は EncodeTagged の結果の長さ（文字）。
const TaggedLength = Length - 1

// EncodeTagged は「鍵の印 4 ビット ‖ ブロック 128 ビット」（132 ビット）を base64url の 22 文字にする
// （17 オクテットに左詰めにし、先頭の 22 文字を取る）。仮名と CUI の値で同じ形を使う。
func EncodeTagged(indicator int, block [aes.BlockSize]byte) string {
	var buf [17]byte
	buf[0] = byte(indicator) << 4
	for i, b := range block {
		buf[i] |= b >> 4
		buf[i+1] = b << 4
	}
	return base64.RawURLEncoding.EncodeToString(buf[:])[:TaggedLength]
}

// DecodeTagged は EncodeTagged の逆。22 文字の base64url でなければ false を返す。
func DecodeTagged(s string) (indicator int, block [aes.BlockSize]byte, ok bool) {
	if len(s) != TaggedLength {
		return 0, block, false
	}
	// 22 文字は 132 ビット。23 文字目に 0 の 6 ビット（A）を足すと 17 オクテットと余りの 2 ビットになる
	buf, err := base64.RawURLEncoding.Strict().DecodeString(s + "A")
	if err != nil || len(buf) != 17 || buf[16]&0x0f != 0 {
		return 0, block, false
	}
	for i := range block {
		block[i] = buf[i]<<4 | buf[i+1]>>4
	}
	return int(buf[0] >> 4), block, true
}

// Opened は仮名を戻した結果。
type Opened struct {
	IMSI      string
	IssuedAt  time.Time // 「時」に切り捨てた発行の時刻
	Indicator int       // 鍵の印
}

// Open は仮名（@ より前）を IMSI に戻す。maxAge が 0 より大きければ、発行から maxAge を過ぎた仮名を ErrExpired にする。
// ErrExpired のときも、戻した結果を返す（ログに残すため。呼び出した側は認証に使わない）。
func (k *Keyring) Open(username string, now time.Time, maxAge time.Duration) (Opened, error) {
	if len(username) != Length || (username[0] != PrefixAKA && username[0] != PrefixAKAPrime) {
		return Opened{}, ErrNotPseudonym
	}
	ind, block, ok := DecodeTagged(username[1:])
	if !ok {
		return Opened{}, ErrNotPseudonym
	}
	if k.blocks[ind] == nil {
		return Opened{}, ErrUnknownKey
	}
	k.blocks[ind].Decrypt(block[:], block[:])

	imsi, ok := unpackIMSI(block[:8])
	if !ok {
		return Opened{}, ErrInvalid
	}
	issued := time.Unix((int64(block[8])<<16|int64(block[9])<<8|int64(block[10]))*3600, 0)
	if issued.After(now.Add(futureSkew)) {
		return Opened{}, ErrInvalid
	}
	opened := Opened{IMSI: imsi, IssuedAt: issued, Indicator: ind}
	if maxAge > 0 && now.Sub(issued) > maxAge {
		return opened, ErrExpired
	}
	return opened, nil
}

// PackIMSI は 15 桁の IMSI を 8 オクテットに詰める（packIMSI。CUI の値でも同じ詰め方を使う）。
func PackIMSI(dst []byte, imsi string) error { return packIMSI(dst, imsi) }

// UnpackIMSI は PackIMSI の逆。埋めと数字の形が合わなければ false を返す。
func UnpackIMSI(src []byte) (string, bool) { return unpackIMSI(src) }

// packIMSI は 15 桁の IMSI を 8 オクテットに詰める（上の 4 ビットは 1。TS 33.234 §6.4.1 の Compressed IMSI）。
func packIMSI(dst []byte, imsi string) error {
	if len(imsi) != imsiDigits {
		return fmt.Errorf("pseudonym: the IMSI must be %d digits", imsiDigits)
	}
	nibbles := [16]byte{0x0f}
	for i := range imsiDigits {
		c := imsi[i]
		if c < '0' || c > '9' {
			return fmt.Errorf("pseudonym: the IMSI must be %d digits", imsiDigits)
		}
		nibbles[i+1] = c - '0'
	}
	for i := range 8 {
		dst[i] = nibbles[2*i]<<4 | nibbles[2*i+1]
	}
	return nil
}

func unpackIMSI(src []byte) (string, bool) {
	if src[0]>>4 != 0x0f {
		return "", false
	}
	digits := make([]byte, 0, imsiDigits)
	for i := 1; i < 16; i++ {
		n := src[i/2]
		if i%2 == 0 {
			n >>= 4
		}
		n &= 0x0f
		if n > 9 {
			return "", false
		}
		digits = append(digits, '0'+n)
	}
	return string(digits), true
}

// Holder は今の Keyring の入れ物。読み直しのときに Store で差し替える。nil の Holder と、何も入れていない Holder は nil を返す。
type Holder struct {
	p atomic.Pointer[Keyring]
}

// Current は今の Keyring を返す（なければ nil）。
func (h *Holder) Current() *Keyring {
	if h == nil {
		return nil
	}
	return h.p.Load()
}

// Store は Keyring を差し替える。
func (h *Holder) Store(k *Keyring) { h.p.Store(k) }
