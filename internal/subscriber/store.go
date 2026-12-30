package subscriber

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/oyaguma3/aka-radius/internal/reauth"
	"github.com/redis/go-redis/v9"
)

// Valkey のキー（MVP の設計概要 §6.1）。
const (
	// KeyPrefix は加入者（Hash）のキーの接頭辞
	KeyPrefix = "sub:"
	// KeyIndex は IMSI の索引（Sorted Set。スコアはすべて 0 で、辞書順にたどる）
	KeyIndex = "subs"
	// KeyPrefixSourceCount は取得先ごとの加入者の数（String）のキーの接頭辞
	KeyPrefixSourceCount = "cnt:src:"
	// KeyPrefixCUIFixed は、固定の CUI の値から加入者を引く索引（Set。メンバーは IMSI）のキーの接頭辞。
	// 同じ値を複数の加入者に付けられる（1 人が複数の端末を持つ場合）。テナントは持たない（呼び出し側が絞る）
	KeyPrefixCUIFixed = "cui:fixed:"
)

// Key は加入者のキーを返す。
func Key(imsi string) string { return KeyPrefix + imsi }

// SourceCountKey は取得先ごとの加入者の数のキーを返す。
func SourceCountKey(sourceID string) string { return KeyPrefixSourceCount + sourceID }

// CUIFixedKey は、固定の CUI の値の索引のキーを返す。
func CUIFixedKey(value string) string { return KeyPrefixCUIFixed + value }

// Store は加入者の読み書き。登録・変更・状態の変更・削除は Lua で、加入者と索引と取得先ごとの数を一度に書き換える。
// Lua の中で取得先ごとの数のキーを組み立てるので、Valkey は単一ノードで使う（本PoC と同じ）。
type Store struct {
	rdb redis.Cmdable
	// now は現在時刻を返す（試験用）。
	now func() time.Time
}

// NewStore は Store を作る。
func NewStore(rdb redis.Cmdable) *Store {
	return &Store{rdb: rdb, now: time.Now}
}

func (s *Store) timestamp() string {
	return s.now().UTC().Truncate(time.Second).Format(time.RFC3339)
}

// Get は加入者を返す。いなければ ErrNotFound、形が違えば ErrInvalid を返す。
func (s *Store) Get(ctx context.Context, imsi string) (Subscriber, error) {
	fields, err := s.rdb.HGetAll(ctx, Key(imsi)).Result()
	if err != nil {
		return Subscriber{}, fmt.Errorf("get subscriber: %w", err)
	}
	if len(fields) == 0 {
		return Subscriber{}, ErrNotFound
	}
	return fromHash(imsi, fields)
}

// GetMany は、いる加入者を返す（いない IMSI は結果に含めない）。形の違う加入者があれば ErrInvalid を返す。
func (s *Store) GetMany(ctx context.Context, imsis []string) ([]Subscriber, error) {
	if len(imsis) == 0 {
		return nil, nil
	}
	cmds := make([]*redis.MapStringStringCmd, len(imsis))
	if _, err := s.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for i, imsi := range imsis {
			cmds[i] = p.HGetAll(ctx, Key(imsi))
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("get subscribers: %w", err)
	}
	out := make([]Subscriber, 0, len(imsis))
	for i, cmd := range cmds {
		fields := cmd.Val()
		if len(fields) == 0 {
			continue
		}
		sub, err := fromHash(imsis[i], fields)
		if err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, nil
}

func fromHash(imsi string, f map[string]string) (Subscriber, error) {
	sub := Subscriber{IMSI: imsi, State: State(f["state"]), SourceID: f["source_id"]}
	if !sub.State.Valid() || sub.SourceID == "" {
		return Subscriber{}, fmt.Errorf("%w: %s has no valid state or source_id", ErrInvalid, Key(imsi))
	}
	if err := json.Unmarshal([]byte(f["rules"]), &sub.Rules); err != nil {
		return Subscriber{}, fmt.Errorf("%w: %s rules: %v", ErrInvalid, Key(imsi), err)
	}
	// CUI の設定のない加入者（この項目を足す前の加入者を含む）は rotate
	sub.CUI = CUI{Mode: CUIRotate}
	if f["cui_mode"] == string(CUIFixed) && f["cui_value"] != "" {
		sub.CUI = CUI{Mode: CUIFixed, Value: f["cui_value"]}
	}
	sub.StateChangedAt, _ = time.Parse(time.RFC3339, f["state_changed_at"])
	sub.CreatedAt, _ = time.Parse(time.RFC3339, f["created_at"])
	sub.UpdatedAt, _ = time.Parse(time.RFC3339, f["updated_at"])
	return sub, nil
}

// createScript は加入者を登録する。既にいれば 0、登録したら 1 を返す。
var createScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 then return 0 end
redis.call('HSET', KEYS[1], 'state', ARGV[2], 'state_changed_at', ARGV[5], 'source_id', ARGV[3],
  'rules', ARGV[4], 'created_at', ARGV[5], 'updated_at', ARGV[5])
redis.call('ZADD', KEYS[2], 0, ARGV[1])
redis.call('INCR', ARGV[6] .. ARGV[3])
return 1
`)

// Create は加入者を登録する。既にいれば ErrExists を返す。状態・取得先・ルールの正しさは呼び出し側で確かめる。
func (s *Store) Create(ctx context.Context, sub Subscriber) error {
	rules, err := json.Marshal(sub.Rules)
	if err != nil {
		return fmt.Errorf("create subscriber: %w", err)
	}
	n, err := createScript.Run(ctx, s.rdb, []string{Key(sub.IMSI), KeyIndex},
		sub.IMSI, string(sub.State), sub.SourceID, string(rules), s.timestamp(), KeyPrefixSourceCount).Int()
	if err != nil {
		return fmt.Errorf("create subscriber: %w", err)
	}
	if n == 0 {
		return ErrExists
	}
	return nil
}

// Patch は加入者の変更（nil の項目は変えない）。
type Patch struct {
	SourceID *string
	Rules    *[]Rule
	// CUI は CUI の設定（rotate か、fixed と値）。値の形は呼び出し側で確かめる
	CUI *CUI
}

// updateScript は取得先・ルール・CUI の設定を変える。いなければ 0、terminated なら -1、変えたら 1 を返す。
// 取得先を変えたら、取得先ごとの数を付け替える。取得先かルールを変えたら、高速再認証の文脈を消す（次の認証はフル認証になる）。
// CUI の設定だけを変えたときは文脈を消さない（次の認証から新しい設定の値を返す。高速再認証でもよい）。
// CUI の設定を変えたら、固定の値の索引を付け替える。
//
// KEYS[1] 加入者、KEYS[2] reauth:imsi:{IMSI}
// ARGV: 1 取得先（変えなければ空）、2 ルール（変えなければ空）、3 時刻、4 取得先ごとの数の接頭辞、5 文脈の接頭辞、
// 6 CUI の方式（変えなければ空）、7 CUI の固定の値、8 固定の値の索引の接頭辞、9 IMSI
var updateScript = redis.NewScript(`
local f = redis.call('HMGET', KEYS[1], 'state', 'source_id', 'cui_mode', 'cui_value')
if not f[1] then return 0 end
if f[1] == 'terminated' then return -1 end
local drop = false
if ARGV[1] ~= '' and ARGV[1] ~= f[2] then
  redis.call('HSET', KEYS[1], 'source_id', ARGV[1])
  if f[2] then redis.call('DECR', ARGV[4] .. f[2]) end
  redis.call('INCR', ARGV[4] .. ARGV[1])
end
if ARGV[1] ~= '' or ARGV[2] ~= '' then drop = true end
if ARGV[2] ~= '' then redis.call('HSET', KEYS[1], 'rules', ARGV[2]) end
if ARGV[6] ~= '' then
  if f[3] == 'fixed' and f[4] then redis.call('SREM', ARGV[8] .. f[4], ARGV[9]) end
  if ARGV[6] == 'fixed' then
    redis.call('HSET', KEYS[1], 'cui_mode', 'fixed', 'cui_value', ARGV[7])
    redis.call('SADD', ARGV[8] .. ARGV[7], ARGV[9])
  else
    redis.call('HDEL', KEYS[1], 'cui_mode', 'cui_value')
  end
end
redis.call('HSET', KEYS[1], 'updated_at', ARGV[3])
if drop then
` + reauth.DropScript("KEYS[2]", "ARGV[5]") + `
end
return 1
`)

// Update は取得先・ルール・CUI の設定を変える。いなければ ErrNotFound、terminated なら ErrTerminated を返す。
func (s *Store) Update(ctx context.Context, imsi string, p Patch) error {
	var source, rules, cuiMode, cuiValue string
	if p.SourceID != nil {
		source = *p.SourceID
	}
	if p.Rules != nil {
		b, err := json.Marshal(*p.Rules)
		if err != nil {
			return fmt.Errorf("update subscriber: %w", err)
		}
		rules = string(b)
	}
	if p.CUI != nil {
		switch {
		case p.CUI.Mode == CUIFixed && p.CUI.Value != "":
			cuiMode, cuiValue = string(CUIFixed), p.CUI.Value
		case p.CUI.Mode == CUIRotate && p.CUI.Value == "":
			cuiMode = string(CUIRotate)
		default:
			return fmt.Errorf("update subscriber: invalid CUI setting")
		}
	}
	n, err := updateScript.Run(ctx, s.rdb, []string{Key(imsi), reauth.IMSIKey(imsi)},
		source, rules, s.timestamp(), KeyPrefixSourceCount, reauth.KeyPrefix, cuiMode, cuiValue, KeyPrefixCUIFixed, imsi).Int()
	if err != nil {
		return fmt.Errorf("update subscriber: %w", err)
	}
	switch n {
	case 0:
		return ErrNotFound
	case -1:
		return ErrTerminated
	}
	return nil
}

// stateScript は状態を変える。terminated からの変更は、この口ではなく reinstate だけで行う。
// 戻り値: {0} いない、{-1, 今の状態} 許されない、{2, 今の状態} 同じ状態、{1, 前の状態} 変えた。
// 変えたら、高速再認証の文脈を消す（停止・解約の後に、手元の鍵だけで再認証させない）。
var stateScript = redis.NewScript(`
local cur = redis.call('HGET', KEYS[1], 'state')
if not cur then return {0} end
if cur == ARGV[1] then return {2, cur} end
if cur == 'terminated' then return {-1, cur} end
redis.call('HSET', KEYS[1], 'state', ARGV[1], 'state_changed_at', ARGV[2], 'updated_at', ARGV[2])
` + reauth.DropScript("KEYS[2]", "ARGV[3]") + `
return {1, cur}
`)

// SetState は状態を変え、前の状態を返す。同じ状態なら何もせず unchanged を返す。
// いなければ ErrNotFound、terminated からの変更なら ErrTransitionNotAllowed を返す。
func (s *Store) SetState(ctx context.Context, imsi string, to State) (from State, unchanged bool, err error) {
	res, err := stateScript.Run(ctx, s.rdb, []string{Key(imsi), reauth.IMSIKey(imsi)}, string(to), s.timestamp(), reauth.KeyPrefix).Slice()
	if err != nil {
		return "", false, fmt.Errorf("set subscriber state: %w", err)
	}
	return stateResult(res)
}

// reinstateScript は terminated を inactive に戻す。戻り値は stateScript と同じ（{2} は使わない）。
var reinstateScript = redis.NewScript(`
local cur = redis.call('HGET', KEYS[1], 'state')
if not cur then return {0} end
if cur ~= 'terminated' then return {-1, cur} end
redis.call('HSET', KEYS[1], 'state', 'inactive', 'state_changed_at', ARGV[1], 'updated_at', ARGV[1])
` + reauth.DropScript("KEYS[2]", "ARGV[2]") + `
return {1, cur}
`)

// Reinstate は terminated の加入者を inactive に戻し、前の状態を返す。
// いなければ ErrNotFound、terminated でなければ ErrTransitionNotAllowed を返す。
func (s *Store) Reinstate(ctx context.Context, imsi string) (State, error) {
	res, err := reinstateScript.Run(ctx, s.rdb, []string{Key(imsi), reauth.IMSIKey(imsi)}, s.timestamp(), reauth.KeyPrefix).Slice()
	if err != nil {
		return "", fmt.Errorf("reinstate subscriber: %w", err)
	}
	from, _, err := stateResult(res)
	return from, err
}

func stateResult(res []any) (State, bool, error) {
	code, _ := res[0].(int64)
	var cur State
	if len(res) > 1 {
		s, _ := res[1].(string)
		cur = State(s)
	}
	switch code {
	case 0:
		return "", false, ErrNotFound
	case -1:
		return cur, false, ErrTransitionNotAllowed
	case 2:
		return cur, true, nil
	}
	return cur, false, nil
}

// deleteScript は加入者を削除する。いなければ 0、active なら -1、削除したら 1 を返す。固定の CUI の値の索引からも外す。
var deleteScript = redis.NewScript(`
local f = redis.call('HMGET', KEYS[1], 'state', 'source_id', 'cui_mode', 'cui_value')
if not f[1] then return 0 end
if f[1] == 'active' then return -1 end
redis.call('DEL', KEYS[1])
redis.call('ZREM', KEYS[2], ARGV[1])
if f[2] then redis.call('DECR', ARGV[2] .. f[2]) end
if f[3] == 'fixed' and f[4] then redis.call('SREM', ARGV[4] .. f[4], ARGV[1]) end
` + reauth.DropScript("KEYS[3]", "ARGV[3]") + `
return 1
`)

// Delete は加入者を物理削除する。いなければ ErrNotFound、active なら ErrActive を返す。
// セッションは消さない（期限で消える。MVP の設計概要 §11.2）。高速再認証の文脈は消す。
func (s *Store) Delete(ctx context.Context, imsi string) error {
	n, err := deleteScript.Run(ctx, s.rdb, []string{Key(imsi), KeyIndex, reauth.IMSIKey(imsi)}, imsi, KeyPrefixSourceCount, reauth.KeyPrefix, KeyPrefixCUIFixed).Int()
	if err != nil {
		return fmt.Errorf("delete subscriber: %w", err)
	}
	switch n {
	case 0:
		return ErrNotFound
	case -1:
		return ErrActive
	}
	return nil
}

// fixedCUIReadAll は、固定の CUI の値の索引を全部読んで並べる上限（これより多ければ、一部だけを読む）。
const fixedCUIReadAll = 1000

// FixedCUI は、固定の CUI の値を持つ加入者の IMSI を limit 件まで返す。total はその値を持つ加入者の数。
// 索引は加入者の変更・削除の Lua が保つ（加入者が消えるときに、同じ Lua で索引からも外す）。
// 返す前に、加入者の今の設定がその値かを確かめる（索引を知らない前の版に戻している間に加入者を消した、などで
// 索引に残った IMSI は返さず、total からも引く。索引は書き換えない）。
// 同じ値の加入者は少ない想定（1 人の端末の数）で、1,000 件までなら辞書順の先頭を返す。それより多ければ、順は決まらない。
func (s *Store) FixedCUI(ctx context.Context, value string, limit int) (imsis []string, total int64, err error) {
	return s.fixedCUI(ctx, value, 0, limit)
}

// FixedCUIForTenant は FixedCUI と同じだが、ルールにそのテナントを持つ加入者だけを数える
// （Accounting で、刻印のテナントの加入者に限って IMSI を決めるのに使う。同じ値をほかのテナントの加入者が持っていても混ざらない）。
func (s *Store) FixedCUIForTenant(ctx context.Context, value string, tenantID int64, limit int) (imsis []string, total int64, err error) {
	return s.fixedCUI(ctx, value, tenantID, limit)
}

// fixedCUI は索引を読み、加入者の今の設定で確かめる。tenantID が 0 でなければ、ルールにそのテナントを持つ加入者に絞る。
func (s *Store) fixedCUI(ctx context.Context, value string, tenantID int64, limit int) (imsis []string, total int64, err error) {
	key := CUIFixedKey(value)
	if total, err = s.rdb.SCard(ctx, key).Result(); err != nil {
		return nil, 0, fmt.Errorf("look up fixed CUI: %w", err)
	}
	var members []string
	switch {
	case total == 0:
		return nil, 0, nil
	case total <= fixedCUIReadAll:
		members, err = s.rdb.SMembers(ctx, key).Result()
	default:
		members, _, err = s.rdb.SScan(ctx, key, 0, "", int64(limit)).Result()
	}
	if err != nil {
		return nil, 0, fmt.Errorf("look up fixed CUI: %w", err)
	}
	slices.Sort(members)
	cmds := make([]*redis.SliceCmd, len(members))
	if _, err := s.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for i, imsi := range members {
			cmds[i] = p.HMGet(ctx, Key(imsi), "cui_mode", "cui_value", "rules")
		}
		return nil
	}); err != nil {
		return nil, 0, fmt.Errorf("look up fixed CUI: %w", err)
	}
	for i, imsi := range members {
		f := cmds[i].Val()
		ok := len(f) == 3 && f[0] == string(CUIFixed) && f[1] == value
		if ok && tenantID != 0 {
			var rules []Rule
			raw, _ := f[2].(string)
			ok = json.Unmarshal([]byte(raw), &rules) == nil && slices.ContainsFunc(rules, func(r Rule) bool { return r.TenantID == tenantID })
		}
		if ok {
			imsis = append(imsis, imsi)
		} else {
			total--
		}
	}
	if len(imsis) > limit {
		imsis = imsis[:limit]
	}
	return imsis, total, nil
}

// Page は一覧の 1 ページ。
type Page struct {
	Items []Subscriber
	// Total は prefix に当たる加入者の数
	Total int64
	// NextCursor は次のページの cursor（最後のページなら空）
	NextCursor string
}

// List は IMSI の辞書順に一覧を返す。prefix は IMSI の前方一致、cursor は前のページの NextCursor。
func (s *Store) List(ctx context.Context, prefix, cursor string, limit int) (Page, error) {
	lo, hi := "-", "+"
	if prefix != "" {
		// IMSI は数字だけなので、prefix に続く文字はすべて 0xff より小さい。
		lo, hi = "["+prefix, "["+prefix+"\xff"
	}
	start := lo
	if cursor != "" {
		start = "(" + cursor
	}
	var total *redis.IntCmd
	var imsisCmd *redis.StringSliceCmd
	if _, err := s.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		total = p.ZLexCount(ctx, KeyIndex, lo, hi)
		// 次のページがあるかを知るために 1 件多く読む。
		imsisCmd = p.ZRangeByLex(ctx, KeyIndex, &redis.ZRangeBy{Min: start, Max: hi, Count: int64(limit) + 1})
		return nil
	}); err != nil {
		return Page{}, fmt.Errorf("list subscribers: %w", err)
	}
	page := Page{Total: total.Val()}
	imsis := imsisCmd.Val()
	if len(imsis) > limit {
		imsis = imsis[:limit]
		page.NextCursor = imsis[limit-1]
	}
	// 一覧の取得後に削除された加入者は、ここで結果から抜ける。
	items, err := s.GetMany(ctx, imsis)
	if err != nil {
		return Page{}, err
	}
	page.Items = items
	return page, nil
}

// Count は加入者の数を返す。
func (s *Store) Count(ctx context.Context) (int64, error) {
	n, err := s.rdb.ZCard(ctx, KeyIndex).Result()
	if err != nil {
		return 0, fmt.Errorf("count subscribers: %w", err)
	}
	return n, nil
}

// SourceCounts は取得先ごとの加入者の数を返す（ない取得先は 0）。
func (s *Store) SourceCounts(ctx context.Context, sourceIDs []string) (map[string]int64, error) {
	out := make(map[string]int64, len(sourceIDs))
	if len(sourceIDs) == 0 {
		return out, nil
	}
	keys := make([]string, len(sourceIDs))
	for i, id := range sourceIDs {
		keys[i] = SourceCountKey(id)
	}
	vals, err := s.rdb.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, fmt.Errorf("count subscribers by source: %w", err)
	}
	for i, v := range vals {
		var n int64
		if str, ok := v.(string); ok {
			if n, err = strconv.ParseInt(str, 10, 64); err != nil {
				return nil, fmt.Errorf("count subscribers by source %s: %w", sourceIDs[i], err)
			}
		}
		out[sourceIDs[i]] = n
	}
	return out, nil
}
