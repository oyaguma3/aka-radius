// Package reauth は、高速再認証の文脈（再認証 ID から引く、鍵とカウンター）を Valkey に持つ（MVP の設計概要 §8.6）。
//
//	reauth:{再認証 ID}       Hash   文脈。期限はフル認証からの残りの時間
//	reauth:imsi:{IMSI}       String その IMSI の今の再認証 ID（文脈は IMSI ごとに 1 つ）
//	reauth:index             Sorted Set 文脈のある IMSI（スコアは期限の Unix 秒。数を数えるのに使う）
//
// 再認証 ID は 1 回で使い切る（Take で取り出すと消える）。成功のたびに、次の再認証 ID で新しい文脈を置く。
// 文脈の鍵（EAP-AKA は MK、EAP-AKA' は K_re。あわせて K_encr と K_aut）は、鍵のファイルの鍵から導いた鍵で包んで持つ。
// 加入者の状態・ルール・取得先の変更と削除のときは、同じ Lua の中で文脈を消す（internal/subscriber）。
package reauth

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/oyaguma3/aka-radius/internal/pseudonym"
	"github.com/redis/go-redis/v9"
)

const (
	// KeyPrefix は文脈（Hash）のキーの接頭辞、IMSIKeyPrefix は IMSI から今の再認証 ID を引くキー（String）の接頭辞。
	// 再認証 ID は 4 か 8 で始まるので、2 つのキーはぶつからない
	KeyPrefix     = "reauth:"
	IMSIKeyPrefix = "reauth:imsi:"
	// IndexKey は文脈のある IMSI の索引（Sorted Set。スコアは期限）
	IndexKey = "reauth:index"

	// PrefixAKA・PrefixAKAPrime は再認証 ID の先頭の文字（3GPP TS 23.003）
	PrefixAKA      = '4'
	PrefixAKAPrime = '8'

	// IDLength は再認証 ID（@ より前）の長さ（先頭の 1 文字＋乱数 16 オクテットの base64url 22 文字。仮名と同じ長さ）
	IDLength = 23

	eapTypeAKA      = 23
	eapTypeAKAPrime = 50
)

var (
	// ErrNotFound は、文脈がない（使い切った、期限が切れた、消した、発行していない）。
	ErrNotFound = errors.New("reauth: context not found")
	// ErrUnreadable は、文脈はあったが読めない（包んだ鍵を開けない、形が違う）。文脈は消えている。
	ErrUnreadable = errors.New("reauth: context is unreadable")
)

// Context は高速再認証の文脈。
type Context struct {
	ID      string // 再認証 ID の @ より前
	IMSI    string
	EAPType uint8
	// ReauthKey は再認証の MSK の導出に使う鍵（EAP-AKA は MK 20 オクテット、EAP-AKA' は K_re 32 オクテット）
	ReauthKey []byte
	KEncr     []byte
	KAut      []byte
	// Counter は次の再認証で使うカウンター（フル認証の後は 1。RFC 4187 §5.1）
	Counter uint16
	// Count はフル認証の後に済んだ再認証の回数
	Count int
	// TenantID・RuleIndex はフル認証のときの刻印のテナントと、採ったルールの番号
	TenantID  int64
	RuleIndex int
	// FullAuthAt はフル認証の時刻（期限の起点）
	FullAuthAt time.Time
}

// NewID は新しい再認証 ID（@ より前）を作る。prefix は PrefixAKA か PrefixAKAPrime。
func NewID(prefix byte, random io.Reader) (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(random, b[:]); err != nil {
		return "", err
	}
	return string(prefix) + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// Key は文脈のキーを返す。
func Key(id string) string { return KeyPrefix + id }

// IMSIKey は、IMSI から今の再認証 ID を引くキーを返す。
func IMSIKey(imsi string) string { return IMSIKeyPrefix + imsi }

// DropScript は、Lua の中でその IMSI の文脈を消す断片を返す（加入者の変更の Lua に足す）。
// imsiKey は reauth:imsi:{IMSI} を指す式（例 KEYS[2]）、prefix は KeyPrefix を指す式（例 ARGV[5]）。
func DropScript(imsiKey, prefix string) string {
	// IMSI のキーは <prefix>imsi:<IMSI>、索引は <prefix>index
	return `
do
  local rid = redis.call('GET', ` + imsiKey + `)
  if rid then
    redis.call('DEL', ` + imsiKey + `, ` + prefix + ` .. rid)
    redis.call('ZREM', ` + prefix + ` .. 'index', string.sub(` + imsiKey + `, string.len(` + prefix + `) + 6))
  end
end
`
}

// Store は文脈の読み書き。
type Store struct {
	rdb  redis.Cmdable
	keys *pseudonym.Holder
}

// NewStore は Store を作る。keys は文脈の鍵を包む鍵の入れ物（鍵のファイル）。
func NewStore(rdb redis.Cmdable, keys *pseudonym.Holder) *Store {
	return &Store{rdb: rdb, keys: keys}
}

// putScript は文脈を置く。その IMSI の前の文脈は消す（IMSI ごとに 1 つ）。
// KEYS[1] 文脈、KEYS[2] IMSI のキー、KEYS[3] 索引。
// ARGV[1] 期限（秒）、ARGV[2] 再認証 ID、ARGV[3] KeyPrefix、ARGV[4] 期限の時刻（Unix 秒）、ARGV[5] IMSI、ARGV[6]〜 項目と値。
var putScript = redis.NewScript(`
local old = redis.call('GET', KEYS[2])
if old and old ~= ARGV[2] then redis.call('DEL', ARGV[3] .. old) end
redis.call('DEL', KEYS[1])
redis.call('HSET', KEYS[1], unpack(ARGV, 6))
redis.call('EXPIRE', KEYS[1], ARGV[1])
redis.call('SET', KEYS[2], ARGV[2], 'EX', ARGV[1])
redis.call('ZADD', KEYS[3], ARGV[4], ARGV[5])
return 1
`)

// Put は文脈を置く。ttl は残りの期限（1 秒に満たなければ置かない）。now は索引の期限の計算に使う今の時刻。
func (s *Store) Put(ctx context.Context, c Context, ttl time.Duration, now time.Time) error {
	secs := int64(ttl / time.Second)
	if secs < 1 {
		return nil
	}
	keys := s.keys.Current()
	if keys == nil {
		return pseudonym.ErrNoKeys
	}
	if err := checkKeys(c); err != nil {
		return err
	}
	secret := make([]byte, 0, len(c.ReauthKey)+len(c.KEncr)+len(c.KAut))
	secret = append(append(append(secret, c.ReauthKey...), c.KEncr...), c.KAut...)
	sealed, err := keys.SealSecret(aad(c.ID, c.IMSI), secret)
	if err != nil {
		return fmt.Errorf("put reauth context: %w", err)
	}
	err = putScript.Run(ctx, s.rdb, []string{Key(c.ID), IMSIKey(c.IMSI), IndexKey}, secs, c.ID, KeyPrefix, now.Unix()+secs, c.IMSI,
		"imsi", c.IMSI,
		"eap_type", int(c.EAPType),
		"keys", base64.RawStdEncoding.EncodeToString(sealed),
		"counter", int(c.Counter),
		"count", c.Count,
		"tenant_id", c.TenantID,
		"rule_index", c.RuleIndex,
		"full_auth_at", c.FullAuthAt.Unix(),
	).Err()
	if err != nil {
		return fmt.Errorf("put reauth context: %w", err)
	}
	return nil
}

// takeScript は文脈を取り出して消す（1 回で使い切り）。なければ空を返す。
// KEYS[1] 文脈、KEYS[2] 索引。ARGV[1] IMSIKeyPrefix、ARGV[2] 再認証 ID。
var takeScript = redis.NewScript(`
local f = redis.call('HGETALL', KEYS[1])
if #f == 0 then return f end
redis.call('DEL', KEYS[1])
local imsi = false
for i = 1, #f, 2 do
  if f[i] == 'imsi' then imsi = f[i + 1] end
end
if imsi and redis.call('GET', ARGV[1] .. imsi) == ARGV[2] then
  redis.call('DEL', ARGV[1] .. imsi)
  redis.call('ZREM', KEYS[2], imsi)
end
return f
`)

// Take は文脈を取り出して消す。なければ ErrNotFound、読めなければ ErrUnreadable（どちらの場合も文脈は残らない）。
func (s *Store) Take(ctx context.Context, id string) (Context, error) {
	res, err := takeScript.Run(ctx, s.rdb, []string{Key(id), IndexKey}, IMSIKeyPrefix, id).StringSlice()
	if err != nil {
		return Context{}, fmt.Errorf("take reauth context: %w", err)
	}
	if len(res) == 0 {
		return Context{}, ErrNotFound
	}
	f := make(map[string]string, len(res)/2)
	for i := 0; i+1 < len(res); i += 2 {
		f[res[i]] = res[i+1]
	}
	c := Context{ID: id, IMSI: f["imsi"]}
	eapType, err1 := strconv.ParseUint(f["eap_type"], 10, 8)
	counter, err2 := strconv.ParseUint(f["counter"], 10, 16)
	count, err3 := strconv.Atoi(f["count"])
	tenant, err4 := strconv.ParseInt(f["tenant_id"], 10, 64)
	rule, err5 := strconv.Atoi(f["rule_index"])
	at, err6 := strconv.ParseInt(f["full_auth_at"], 10, 64)
	sealed, err7 := base64.RawStdEncoding.DecodeString(f["keys"])
	if err := errors.Join(err1, err2, err3, err4, err5, err6, err7); err != nil || c.IMSI == "" {
		return Context{}, ErrUnreadable
	}
	c.EAPType, c.Counter, c.Count, c.TenantID, c.RuleIndex = uint8(eapType), uint16(counter), count, tenant, rule
	c.FullAuthAt = time.Unix(at, 0)

	keys := s.keys.Current()
	if keys == nil {
		return Context{}, ErrUnreadable
	}
	secret, err := keys.OpenSecret(aad(id, c.IMSI), sealed)
	if err != nil {
		return Context{}, ErrUnreadable
	}
	n, ok := reauthKeyLen(c.EAPType)
	if !ok || len(secret) != n+16+kAutLen(c.EAPType) {
		return Context{}, ErrUnreadable
	}
	c.ReauthKey, c.KEncr, c.KAut = secret[:n], secret[n:n+16], secret[n+16:]
	return c, nil
}

// dropScript は IMSI の文脈を消す。消したら 1、なければ 0。KEYS[1] IMSI のキー、KEYS[2] 索引。ARGV[1] KeyPrefix、ARGV[2] IMSI。
var dropScript = redis.NewScript(`
local rid = redis.call('GET', KEYS[1])
if not rid then return 0 end
redis.call('DEL', KEYS[1], ARGV[1] .. rid)
redis.call('ZREM', KEYS[2], ARGV[2])
return 1
`)

// DeleteByIMSI はその IMSI の文脈を消す。消したかどうかを返す。
func (s *Store) DeleteByIMSI(ctx context.Context, imsi string) (bool, error) {
	n, err := dropScript.Run(ctx, s.rdb, []string{IMSIKey(imsi), IndexKey}, KeyPrefix, imsi).Int()
	if err != nil {
		return false, fmt.Errorf("delete reauth context: %w", err)
	}
	return n == 1, nil
}

// Count は文脈のある IMSI の数を返す（期限が切れた IMSI を索引から外してから数える）。
func (s *Store) Count(ctx context.Context, now time.Time) (int64, error) {
	pipe := s.rdb.TxPipeline()
	pipe.ZRemRangeByScore(ctx, IndexKey, "-inf", strconv.FormatInt(now.Unix(), 10))
	card := pipe.ZCard(ctx, IndexKey)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, fmt.Errorf("count reauth contexts: %w", err)
	}
	return card.Val(), nil
}

// aad は、包んだ鍵に結び付けるデータ（別の再認証 ID や IMSI の文脈に写しても開けない）。
func aad(id, imsi string) []byte { return []byte(id + "|" + imsi) }

func reauthKeyLen(eapType uint8) (int, bool) {
	switch eapType {
	case eapTypeAKA:
		return 20, true
	case eapTypeAKAPrime:
		return 32, true
	}
	return 0, false
}

func kAutLen(eapType uint8) int {
	if eapType == eapTypeAKAPrime {
		return 32
	}
	return 16
}

func checkKeys(c Context) error {
	n, ok := reauthKeyLen(c.EAPType)
	if !ok || len(c.ReauthKey) != n || len(c.KEncr) != 16 || len(c.KAut) != kAutLen(c.EAPType) {
		return errors.New("put reauth context: unexpected key lengths")
	}
	return nil
}
