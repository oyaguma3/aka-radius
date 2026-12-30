package auth

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/oyaguma3/aka-radius/internal/auth/config"
	"github.com/oyaguma3/aka-radius/internal/cui"
	"github.com/oyaguma3/aka-radius/internal/pseudonym"
	"github.com/oyaguma3/aka-radius/internal/subscriber"
	eapaka "github.com/oyaguma3/go-eapaka"
	"layeh.com/radius"
	"layeh.com/radius/rfc2865"
	"layeh.com/radius/rfc4372"
	"layeh.com/radius/rfc5580"
)

const itCUIKey = "1=101112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f"

func cuiHolder(t *testing.T) *cui.Holder {
	t.Helper()
	ring, err := cui.Parse(strings.NewReader(itCUIKey))
	if err != nil {
		t.Fatal(err)
	}
	h := &cui.Holder{}
	h.Store(ring)
	return h
}

// requestCUI は、NAS が CUI を求めるときの属性（値が NUL 1 オクテットの Chargeable-User-Identity）を足す。
func requestCUI(p *radius.Packet) { _ = rfc4372.ChargeableUserIdentity_Set(p, []byte{0}) }

// fullAuthAccept は永続 ID でフル認証を通し、Access-Accept を返す（n は取得先のベクターの番号）。
// first・last は、最初と最後の Access-Request に足す属性（nil なら足さない）。
func fullAuthAccept(t *testing.T, env *itEnv, n int, first, last func(*radius.Packet)) *radius.Packet {
	t.Helper()
	identity := "0" + itIMSI + itRealm
	env.extra = first
	pkt, state := challenge(t, env.exchange(t, identity, identityMessage(uint8(n+1), identity), nil))
	v := env.fake.Vectors()[n]
	kAut, msk := peerKeys(t, identity, false, v)
	env.extra = last
	resp := env.exchange(t, identity, challengeResponse(t, pkt.Identifier, false, kAut, v.XRES), state)
	env.extra = nil
	checkAccept(t, env.lastReq, resp, msk)
	return resp
}

// acceptCUI は Access-Accept の Chargeable-User-Identity を返す（なければ空）。
func acceptCUI(t *testing.T, resp *radius.Packet) string {
	t.Helper()
	vals, err := rfc4372.ChargeableUserIdentity_GetStrings(resp)
	if err != nil {
		t.Fatal(err)
	}
	if len(vals) > 1 {
		t.Fatalf("Access-Accept に CUI が %d 個ある", len(vals))
	}
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

// sessionField は、Access-Accept の Class のセッションの項目を返す。
func sessionField(env *itEnv, resp *radius.Packet, field string) string {
	return env.mr.HGet("sess:"+string(rfc2865.Class_Get(resp)), field)
}

// 本物の UDP と Valkey（miniredis）で、求められたときだけ CUI を返すこと、回転の値の範囲、固定の値、セッションの項目を通す。
func TestIntegration_CUI(t *testing.T) {
	keys := cuiHolder(t)
	env := startAuthCUI(t, func(cfg *config.Config) {
		cfg.CUI = config.CUIRequested
		cfg.CUIPeriod = 24 * time.Hour
	}, nil, keys)
	now := time.Now()

	// 1. 求められていなければ返さない（セッションにも残さない）
	resp := fullAuthAccept(t, env, 0, nil, nil)
	if got := acceptCUI(t, resp); got != "" {
		t.Fatalf("求められていないのに CUI を返した: %q", got)
	}
	if got := sessionField(env, resp, "cui"); got != "" {
		t.Errorf("セッションの cui = %q", got)
	}

	// 2. 求められたら回転の値を返す。鍵で戻すと IMSI と、テナント（Operator-Name なし）の範囲になる
	resp = fullAuthAccept(t, env, 1, requestCUI, requestCUI)
	rotating := acceptCUI(t, resp)
	d, err := keys.Current().Decode(rotating, now)
	if err != nil {
		t.Fatalf("CUI %q を戻せない: %v", rotating, err)
	}
	if d.IMSI != itIMSI || !d.InScope(cui.Scope{TenantID: itTenant}) || d.Period.Length != 24*time.Hour {
		t.Errorf("戻した値が違う: %+v", d)
	}
	if d.Period.Start.After(now) || !d.Period.End().After(now) {
		t.Errorf("期間 %v〜%v が今を含まない", d.Period.Start, d.Period.End())
	}
	if got := sessionField(env, resp, "cui"); got != rotating {
		t.Errorf("セッションの cui = %q, want %q", got, rotating)
	}
	if got := sessionField(env, resp, "operator_name"); got != "" {
		t.Errorf("セッションの operator_name = %q", got)
	}

	// 3. 同じ期間のもう一度の認証は同じ値。最初の Access-Request にだけ CUI が付いていても返す
	resp = fullAuthAccept(t, env, 2, requestCUI, nil)
	if got := acceptCUI(t, resp); got != rotating {
		t.Errorf("同じ期間で値が違う（または最初の要求の印を使わない）: %q, want %q", got, rotating)
	}

	// 4. Operator-Name が付くと別の値（範囲はテナントと Operator-Name の組）。セッションに Operator-Name が残る
	withOperator := func(p *radius.Packet) {
		requestCUI(p)
		_ = rfc5580.OperatorName_SetString(p, "1example.net")
	}
	resp = fullAuthAccept(t, env, 3, withOperator, withOperator)
	scoped := acceptCUI(t, resp)
	if scoped == "" || scoped == rotating {
		t.Fatalf("Operator-Name が付いても値が変わらない: %q", scoped)
	}
	d, err = keys.Current().Decode(scoped, now)
	if err != nil || d.IMSI != itIMSI || !d.InScope(cui.Scope{TenantID: itTenant, OperatorName: "1example.net"}) || d.InScope(cui.Scope{TenantID: itTenant}) {
		t.Errorf("Operator-Name つきの値の範囲が違う: %+v %v", d, err)
	}
	if got := sessionField(env, resp, "operator_name"); got != "1example.net" {
		t.Errorf("セッションの operator_name = %q", got)
	}

	// 5. 加入者を固定にすると、決めた値をそのまま返す（Operator-Name が付いていても同じ値）
	fixed := subscriber.CUI{Mode: subscriber.CUIFixed, Value: "alice@example.com"}
	if err := env.subs.Update(t.Context(), itIMSI, subscriber.Patch{CUI: &fixed}); err != nil {
		t.Fatal(err)
	}
	for i, extra := range []func(*radius.Packet){requestCUI, withOperator} {
		resp = fullAuthAccept(t, env, 4+i, extra, extra)
		if got := acceptCUI(t, resp); got != "alice@example.com" {
			t.Errorf("固定の値 = %q", got)
		}
		if got := sessionField(env, resp, "cui"); got != "alice@example.com" {
			t.Errorf("セッションの cui = %q", got)
		}
	}

	// 6. 回転に戻すと、前と同じ回転の値に戻る
	if err := env.subs.Update(t.Context(), itIMSI, subscriber.Patch{CUI: &subscriber.CUI{Mode: subscriber.CUIRotate}}); err != nil {
		t.Fatal(err)
	}
	if got := acceptCUI(t, fullAuthAccept(t, env, 6, requestCUI, requestCUI)); got != rotating {
		t.Errorf("回転に戻した後の値 = %q, want %q", got, rotating)
	}
}

// 返す条件（off・always）と、鍵がないときの動き。
func TestIntegration_CUIPolicies(t *testing.T) {
	fixed := subscriber.CUI{Mode: subscriber.CUIFixed, Value: "device-01"}
	tests := []struct {
		name      string
		policy    config.CUIPolicy
		keys      bool
		fixed     bool
		requested bool
		want      string // rotate は「回転の値が返る」
	}{
		{"off は求められても返さない", config.CUIOff, true, false, true, ""},
		{"off は固定でも返さない", config.CUIOff, true, true, true, ""},
		{"設定なし（コードで作った設定）は返さない", "", true, false, true, ""},
		{"always は求められていなくても返す", config.CUIAlways, true, false, false, "rotate"},
		{"always で固定", config.CUIAlways, true, true, false, "device-01"},
		{"鍵がなければ回転の値は返さない（Accept は返す）", config.CUIAlways, false, false, true, ""},
		{"鍵がなくても固定の値は返す", config.CUIRequested, false, true, true, "device-01"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var keys *cui.Holder
			if tt.keys {
				keys = cuiHolder(t)
			} else {
				keys = &cui.Holder{}
			}
			env := startAuthCUI(t, func(cfg *config.Config) { cfg.CUI = tt.policy }, nil, keys)
			if tt.fixed {
				if err := env.subs.Update(t.Context(), itIMSI, subscriber.Patch{CUI: &fixed}); err != nil {
					t.Fatal(err)
				}
			}
			var extra func(*radius.Packet)
			if tt.requested {
				extra = requestCUI
			}
			got := acceptCUI(t, fullAuthAccept(t, env, 0, extra, extra))
			switch tt.want {
			case "rotate":
				if !cui.IsRotatingForm(got) {
					t.Errorf("CUI = %q, want 回転の値", got)
				}
			default:
				if got != tt.want {
					t.Errorf("CUI = %q, want %q", got, tt.want)
				}
			}
		})
	}
}

// 高速再認証の Access-Accept にも、フル認証と同じ決め方で CUI を返す。
func TestIntegration_CUIOnFastReauth(t *testing.T) {
	ring, err := pseudonym.Parse(strings.NewReader("1=000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"))
	if err != nil {
		t.Fatal(err)
	}
	pkeys := &pseudonym.Holder{}
	pkeys.Store(ring)
	env := startAuthCUI(t, func(cfg *config.Config) {
		cfg.IdentityIssue = config.IssueReauth
		cfg.ReauthMaxCount = 8
		cfg.ReauthMaxAge = time.Hour
		cfg.CUI = config.CUIRequested
	}, pkeys, cuiHolder(t))
	permanent := "0" + itIMSI + itRealm

	// フル認証（CUI を求める）
	env.extra = requestCUI
	pkt, state := challenge(t, env.exchange(t, permanent, identityMessage(1, permanent), nil))
	v := env.fake.Vectors()[0]
	k := eapaka.DeriveKeysAKA(permanent, v.CK, v.IK)
	var reauthID string
	for _, a := range encrypted(t, pkt, k.K_encr) {
		if x, ok := a.(*eapaka.AtNextReauthId); ok {
			reauthID = x.Identity
		}
	}
	if reauthID == "" {
		t.Fatal("再認証 ID を受け取っていない")
	}
	resp := env.exchange(t, permanent, challengeResponse(t, pkt.Identifier, false, k.K_aut, v.XRES), state)
	checkAccept(t, env.lastReq, resp, k.MSK)
	first := acceptCUI(t, resp)
	if !cui.IsRotatingForm(first) {
		t.Fatalf("フル認証の CUI = %q", first)
	}

	// 高速再認証（CUI を求める）。同じ期間・同じ範囲なので同じ値
	resp = env.exchange(t, reauthID, identityMessage(2, reauthID), nil)
	req := eapOf(t, resp)
	if resp.Code != radius.CodeAccessChallenge || req.Subtype != eapaka.SubtypeReauthentication {
		t.Fatalf("response = %v subtype %d, want Reauthentication", resp.Code, req.Subtype)
	}
	var counter uint16
	var nonceS []byte
	for _, a := range encrypted(t, req, k.K_encr) {
		switch x := a.(type) {
		case *eapaka.AtCounter:
			counter = x.Counter
		case *eapaka.AtNonceS:
			nonceS = x.NonceS
		}
	}
	iv := bytes.Repeat([]byte{7}, 16)
	enc, err := eapaka.EncryptAttributes(k.K_encr, iv, []eapaka.Attribute{&eapaka.AtCounter{Counter: counter}})
	if err != nil {
		t.Fatal(err)
	}
	answer := &eapaka.Packet{Code: eapaka.CodeResponse, Identifier: req.Identifier, Type: eapaka.TypeAKA, Subtype: eapaka.SubtypeReauthentication,
		Attributes: []eapaka.Attribute{&eapaka.AtIv{IV: iv}, &eapaka.AtEncrData{EncryptedData: enc}, &eapaka.AtMac{MAC: make([]byte, 16)}}}
	if err := answer.CalculateAndSetMacWithExtra(k.K_aut, nonceS); err != nil {
		t.Fatal(err)
	}
	answerBytes, _ := answer.Marshal()
	reauthState, _ := rfc2865.State_Lookup(resp)
	resp = env.exchange(t, reauthID, answerBytes, reauthState)
	rk, err := eapaka.DeriveReauthKeysAKA(reauthID, counter, nonceS, k.MK)
	if err != nil {
		t.Fatal(err)
	}
	checkAccept(t, env.lastReq, resp, rk.MSK)
	if got := acceptCUI(t, resp); got != first {
		t.Errorf("高速再認証の CUI = %q, want %q", got, first)
	}
	if got := sessionField(env, resp, "cui"); got != first {
		t.Errorf("高速再認証のセッションの cui = %q", got)
	}

	// CUI の設定だけを変えても高速再認証の文脈は残り、次の高速再認証から新しい設定の値を返すことは、
	// 加入者の保存の試験（文脈を消さない）とこの試験（受理のときに加入者を読み直す）で確かめている
}
