// Package cui は Chargeable-User-Identity（CUI。RFC 4372）の値を作り、IMSI に戻す（MVP の設計概要 §8.7）。
//
// CUI は加入者ごとに「回転」か「固定」のどちらかで返す（加入者の設定。internal/subscriber）。
//
// 固定の値は、テナントの管理者が決めた文字列（1〜64 文字。英数字と . _ - @）をそのまま返す。このパッケージは形を確かめるだけ。
//
// 回転の値は、対応表を持たずに、IMSI をサーバーの鍵で暗号化して作る（仮名と同じ考え方。internal/pseudonym）。
// 同じ加入者・同じ範囲（テナントと Operator-Name の組）・同じ期間なら同じ値になり、範囲か期間が違えば結び付けられない値になる。
// 鍵を持つ者は、値から IMSI と期間を戻せる。鍵のファイルを失うと、それまでの回転の値は戻せなくなる。
//
// 回転の値の形は 23 文字:
//
//	先頭の 1 文字 ~（固定の値に使えない文字）＋ base64url の 22 文字（鍵の印 4 ビット ‖ AES-256 の 1 ブロック 128 ビット）
//
// ブロックの平文は 16 オクテット:
//
//	IMSI 8 オクテット（仮名と同じ詰め方）‖ 期間 4 オクテット（始まりの時刻 22 ビット（Unix 時間の「時」）‖ 長さ 10 ビット（時間））‖ 範囲の印 4 オクテット
//
// 乱数は入れない（同じ期間のあいだ同じ値にするため）。期間の長さを値に入れるので、設定（RADIUS_CUI_PERIOD）を変えた後も、
// 前の値がいつからいつまでのものかを戻せる。期間の区切りは日本時間にそろえる（24 時間なら日本時間の 0 時）。
package cui

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/oyaguma3/aka-radius/internal/pseudonym"
)

const (
	// RotatingPrefix は回転の値の先頭の文字（固定の値には使えない）
	RotatingPrefix = '~'
	// RotatingLength は回転の値の長さ
	RotatingLength = 1 + pseudonym.TaggedLength
	// MaxFixedLength は固定の値の長さの上限
	MaxFixedLength = 64

	// MinPeriod・MaxPeriod は回転の期間の範囲（1 時間の倍数）
	MinPeriod = 2 * time.Hour
	MaxPeriod = 31 * 24 * time.Hour

	// keyInfo は、鍵のファイルの鍵から CUI の鍵を導くときの印（仮名の鍵と同じファイルを置かれても、同じ鍵にならないようにする）
	keyInfo = "aka-radius cui v1"
	// scopeInfo は範囲の印を作るときの頭の文字列
	scopeInfo = "aka-radius cui scope v1"
	// jstOffsetHours は日本時間の進み（期間の区切りを日本時間にそろえる）
	jstOffsetHours = 9
	// futureSkew は、期間の始まりが今より先でも受ける幅（時計のずれの分）
	futureSkew = time.Hour

	startBits  = 22
	lengthBits = 10
)

var (
	// ErrNotRotating は、長さ・先頭の文字・符号が回転の値の形でない。
	ErrNotRotating = errors.New("cui: not in the rotating format")
	// ErrUnknownKey は、鍵の印に当たる鍵がない。
	ErrUnknownKey = errors.New("cui: no key for the key indicator")
	// ErrInvalid は、戻した平文が正しい形でない（改ざん、でたらめな値、違う鍵）。
	ErrInvalid = errors.New("cui: the decrypted block is not valid")
	// ErrNoKeys は、鍵が 1 つもない。
	ErrNoKeys = pseudonym.ErrNoKeys
)

var fixedPattern = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)

// ValidFixed は、固定の値として使える文字列か（1〜64 文字。英数字と . _ - @）を返す。
func ValidFixed(v string) bool { return fixedPattern.MatchString(v) }

// IsRotatingForm は、回転の値の形（先頭が ~ の 23 文字）かを返す。固定の値は ~ を使えないので、形だけで見分けられる。
func IsRotatingForm(v string) bool {
	return len(v) == RotatingLength && v[0] == RotatingPrefix
}

// ValidPeriod は、回転の期間として使える長さ（2 時間〜31 日で、1 時間の倍数）かを返す。
func ValidPeriod(d time.Duration) bool {
	return d >= MinPeriod && d <= MaxPeriod && d%time.Hour == 0
}

// Scope は回転の値の範囲。テナント（刻印）と Operator-Name（RFC 5580。なければ空）の組ごとに、別の値になる。
type Scope struct {
	TenantID     int64
	OperatorName string
}

// tag は範囲の印（4 オクテット）。暗号化するブロックの中に入れるので、外からは見えない。
func (s Scope) tag() [4]byte {
	h := sha256.New()
	_, _ = io.WriteString(h, scopeInfo)
	_, _ = h.Write([]byte{0})
	_, _ = io.WriteString(h, strconv.FormatInt(s.TenantID, 10))
	_, _ = h.Write([]byte{0})
	_, _ = io.WriteString(h, s.OperatorName)
	var out [4]byte
	copy(out[:], h.Sum(nil))
	return out
}

// Period は回転の値の期間（Start 以上、End より前）。
type Period struct {
	Start  time.Time
	Length time.Duration
}

// End は期間の終わり（次の期間の始まり）を返す。
func (p Period) End() time.Time { return p.Start.Add(p.Length) }

// PeriodAt は、now を含む長さ length の期間を返す。区切りは日本時間にそろえる。length は ValidPeriod を満たすこと。
func PeriodAt(now time.Time, length time.Duration) Period {
	l := int64(length / time.Hour)
	// 日本時間の「時」で数えて、長さの倍数に切り捨てる
	h := now.Unix()/3600 + jstOffsetHours
	if now.Unix() < 0 && now.Unix()%3600 != 0 {
		h-- // 負の時刻の切り捨て（使わないが、正しく切り捨てておく）
	}
	start := h - h%l - jstOffsetHours
	return Period{Start: time.Unix(start*3600, 0).UTC(), Length: length}
}

// Keyring は CUI の鍵の組（世代つき）。読み直しのときは新しい Keyring に差し替える（中身は変えない）。
type Keyring struct {
	blocks  [pseudonym.MaxIndicators]cipher.Block
	issuing int
	count   int
}

// LoadFile は鍵のファイルを読む。形は仮名の鍵のファイルと同じ（1 行に「<鍵の印 0〜15>=<64 桁の 16 進>」。最後の行の鍵で作る）。
func LoadFile(path string) (*Keyring, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Parse(f)
}

// Parse は鍵のファイルの中身を読む。鍵の値は誤りの文に出さない。
func Parse(r io.Reader) (*Keyring, error) {
	set, err := pseudonym.ParseKeyLines(r, "cui keys")
	if err != nil {
		return nil, err
	}
	k := &Keyring{issuing: set.Issuing, count: set.Count}
	for i, key := range set.Keys {
		if key == nil {
			continue
		}
		derived, err := hkdf.Key(sha256.New, key, nil, keyInfo, pseudonym.KeySize)
		if err != nil {
			return nil, fmt.Errorf("cui keys: key indicator %d: %w", i, err)
		}
		if k.blocks[i], err = aes.NewCipher(derived); err != nil {
			return nil, fmt.Errorf("cui keys: key indicator %d: %w", i, err)
		}
	}
	return k, nil
}

// Count は鍵の数、Issuing は値を作るのに使う鍵の印を返す（起動と読み直しのログ用）。
func (k *Keyring) Count() int   { return k.count }
func (k *Keyring) Issuing() int { return k.issuing }

// Rotating は、imsi の now の時点の回転の値と、その期間を返す。乱数を含まないので、同じ期間・同じ範囲なら同じ値になる。
func (k *Keyring) Rotating(imsi string, scope Scope, now time.Time, length time.Duration) (string, Period, error) {
	if !ValidPeriod(length) {
		return "", Period{}, fmt.Errorf("cui: the period must be %s to %s in whole hours", MinPeriod, MaxPeriod)
	}
	p := PeriodAt(now, length)
	startHours := p.Start.Unix() / 3600
	if startHours < 0 || startHours >= 1<<startBits {
		return "", Period{}, errors.New("cui: the time is out of range")
	}
	var block [aes.BlockSize]byte
	if err := pseudonym.PackIMSI(block[:8], imsi); err != nil {
		return "", Period{}, err
	}
	packed := uint32(startHours)<<lengthBits | uint32(length/time.Hour)
	block[8], block[9], block[10], block[11] = byte(packed>>24), byte(packed>>16), byte(packed>>8), byte(packed)
	tag := scope.tag()
	copy(block[12:], tag[:])
	k.blocks[k.issuing].Encrypt(block[:], block[:])
	return string(RotatingPrefix) + pseudonym.EncodeTagged(k.issuing, block), p, nil
}

// Decoded は回転の値を戻した結果。
type Decoded struct {
	IMSI   string
	Period Period
	// Indicator は鍵の印
	Indicator int
	tag       [4]byte
}

// InScope は、戻した値がその範囲（テナントと Operator-Name の組）に向けて作った値かを返す。
func (d Decoded) InScope(s Scope) bool { return d.tag == s.tag() }

// Decode は回転の値を IMSI と期間に戻す。期間が過ぎているかは見ない（過去の値を調べるために使う）。
// 期間の始まりが now より 1 時間を超えて先なら ErrInvalid にする。
func (k *Keyring) Decode(value string, now time.Time) (Decoded, error) {
	if !IsRotatingForm(value) {
		return Decoded{}, ErrNotRotating
	}
	ind, block, ok := pseudonym.DecodeTagged(value[1:])
	if !ok {
		return Decoded{}, ErrNotRotating
	}
	if k.blocks[ind] == nil {
		return Decoded{}, ErrUnknownKey
	}
	k.blocks[ind].Decrypt(block[:], block[:])

	imsi, ok := pseudonym.UnpackIMSI(block[:8])
	if !ok {
		return Decoded{}, ErrInvalid
	}
	packed := uint32(block[8])<<24 | uint32(block[9])<<16 | uint32(block[10])<<8 | uint32(block[11])
	startHours := int64(packed >> lengthBits)
	length := time.Duration(packed&(1<<lengthBits-1)) * time.Hour
	// 長さの範囲と、区切りが日本時間の長さの倍数にそろっていることを確かめる（でたらめな値と違う鍵を見分ける）
	if !ValidPeriod(length) || (startHours+jstOffsetHours)%int64(length/time.Hour) != 0 {
		return Decoded{}, ErrInvalid
	}
	start := time.Unix(startHours*3600, 0).UTC()
	if start.After(now.Add(futureSkew)) {
		return Decoded{}, ErrInvalid
	}
	d := Decoded{IMSI: imsi, Period: Period{Start: start, Length: length}, Indicator: ind}
	copy(d.tag[:], block[12:])
	return d, nil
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
