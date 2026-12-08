package engine

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/oyaguma3/aka-radius/internal/auth/config"
	"github.com/oyaguma3/aka-radius/internal/auth/eap"
	"github.com/oyaguma3/aka-radius/internal/pseudonym"
	"github.com/oyaguma3/aka-radius/internal/reauth"
	"github.com/oyaguma3/aka-radius/internal/subscriber"
	eapaka "github.com/oyaguma3/go-eapaka"
)

// fakeReauthStore はメモリーの高速再認証の文脈（IMSI ごとに 1 つ、取り出すと消える）。
type fakeReauthStore struct {
	m      map[string]reauth.Context
	ttl    map[string]time.Duration
	putErr error
}

func (f *fakeReauthStore) Put(_ context.Context, c reauth.Context, ttl time.Duration, _ time.Time) error {
	if f.putErr != nil {
		return f.putErr
	}
	if ttl < time.Second {
		return nil
	}
	for id, old := range f.m {
		if old.IMSI == c.IMSI {
			delete(f.m, id)
		}
	}
	f.m[c.ID], f.ttl[c.ID] = c, ttl
	return nil
}

func (f *fakeReauthStore) Take(_ context.Context, id string) (reauth.Context, error) {
	c, ok := f.m[id]
	if !ok {
		return reauth.Context{}, reauth.ErrNotFound
	}
	delete(f.m, id)
	return c, nil
}

func (f *fakeReauthStore) only(t *testing.T) reauth.Context {
	t.Helper()
	if len(f.m) != 1 {
		t.Fatalf("contexts = %d, want 1", len(f.m))
	}
	for _, c := range f.m {
		return c
	}
	return reauth.Context{}
}

// peer は端末の役（フル認証と高速再認証の鍵を持つ）。
type peer struct {
	typ      uint8
	identity string // 鍵の導出に使う ID
	kEncr    []byte
	kAut     []byte
	key      []byte // MK か K_re
}

func reauthEnv(t *testing.T) (*testEnv, *fakeReauthStore) {
	t.Helper()
	env := pseudonymEnv(t, config.IssueBoth)
	rs := &fakeReauthStore{m: map[string]reauth.Context{}, ttl: map[string]time.Duration{}}
	env.eng.SetReauthStore(rs)
	env.eng.cfg.ReauthMaxCount = 32
	env.eng.cfg.ReauthMaxAge = 24 * time.Hour
	return env, rs
}

// decryptInner は AT_IV と AT_ENCR_DATA を復号する（AT_MAC は kAut で確かめる）。
func decryptInner(t *testing.T, msg, kEncr, kAut []byte) (*eapaka.Packet, []eapaka.Attribute) {
	t.Helper()
	pkt, err := eapaka.Parse(msg)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := pkt.VerifyMac(kAut); err != nil || !ok {
		t.Fatalf("AT_MAC is invalid: %v", err)
	}
	atIV, ok1 := eap.GetAttribute[*eapaka.AtIv](pkt)
	atEncr, ok2 := eap.GetAttribute[*eapaka.AtEncrData](pkt)
	if !ok1 || !ok2 {
		t.Fatalf("AT_IV or AT_ENCR_DATA is missing: %+v", pkt.Attributes)
	}
	inner, err := eapaka.DecryptAttributes(kEncr, atIV.IV, atEncr.EncryptedData)
	if err != nil {
		t.Fatal(err)
	}
	return pkt, inner
}

// fullAuth は永続 ID でフル認証を通し、端末の役と、受け取った再認証 ID（realm つき）を返す。
func fullAuth(t *testing.T, env *testEnv, typ uint8) (peer, string) {
	t.Helper()
	prefix := "0"
	if typ == eapaka.TypeAKAPrime {
		prefix = "6"
	}
	return fullAuthAs(t, env, typ, prefix+testIMSI+testRealm, 1)
}

func fullAuthAs(t *testing.T, env *testEnv, typ uint8, identity string, id uint8) (peer, string) {
	t.Helper()
	p := peer{typ: typ, identity: identity}
	if typ == eapaka.TypeAKAPrime {
		k := eapaka.DeriveKeysAKAPrime(identity, testCK, testIK)
		p.kEncr, p.kAut, p.key = k.K_encr, k.K_aut, k.K_re
	} else {
		k := eapaka.DeriveKeysAKA(identity, testCK, testIK)
		p.kEncr, p.kAut, p.key = k.K_encr, k.K_aut, k.MK
	}
	res := env.eng.Process(t.Context(), env.request(identity, identityMsg(id, identity), ""))
	if res.Action != eap.ActionChallenge {
		t.Fatalf("result = %+v, want Challenge", res)
	}
	_, inner := decryptInner(t, res.EAPMessage, p.kEncr, p.kAut)
	var next string
	for _, a := range inner {
		if r, ok := a.(*eapaka.AtNextReauthId); ok {
			next = r.Identity
		}
	}
	res = env.eng.Process(t.Context(), env.request(identity, challengeResp(t, id+1, typ, p.kAut, testXRES), testTraceID))
	if res.Action != eap.ActionAccept {
		t.Fatalf("result = %+v, want Accept", res)
	}
	return p, next
}

// reauthRequest は再認証 ID で始め、サーバーの AKA-Reauthentication の要求の中身を返す。
func reauthRequest(t *testing.T, env *testEnv, p peer, reauthID string) (res *eap.Result, counter uint16, nonceS []byte, next string) {
	t.Helper()
	res = env.eng.Process(t.Context(), env.request(reauthID, identityMsg(5, reauthID), ""))
	pkt, err := eapaka.Parse(res.EAPMessage)
	if res.Action != eap.ActionChallenge || err != nil || pkt.Subtype != eapaka.SubtypeReauthentication {
		t.Fatalf("result = %+v, want AKA-Reauthentication request", res)
	}
	if pkt.Identifier != 6 || pkt.Type != p.typ {
		t.Fatalf("Identifier = %d, Type = %d", pkt.Identifier, pkt.Type)
	}
	_, inner := decryptInner(t, res.EAPMessage, p.kEncr, p.kAut)
	for _, a := range inner {
		switch v := a.(type) {
		case *eapaka.AtCounter:
			counter = v.Counter
		case *eapaka.AtNonceS:
			nonceS = v.NonceS
		case *eapaka.AtNextReauthId:
			next = v.Identity
		case *eapaka.AtNextPseudonym:
			t.Error("AT_NEXT_PSEUDONYM in a re-authentication request")
		}
	}
	if len(nonceS) != 16 {
		t.Fatalf("AT_NONCE_S = %x", nonceS)
	}
	return res, counter, nonceS, next
}

// reauthResp は端末の EAP-Response/AKA-Reauthentication を作る。
func reauthResp(t *testing.T, p peer, id uint8, counter uint16, nonceS []byte, tooSmall bool) []byte {
	t.Helper()
	inner := []eapaka.Attribute{&eapaka.AtCounter{Counter: counter}}
	if tooSmall {
		inner = append(inner, &eapaka.AtCounterTooSmall{})
	}
	iv := bytes.Repeat([]byte{id}, 16)
	enc, err := eapaka.EncryptAttributes(p.kEncr, iv, inner)
	if err != nil {
		t.Fatal(err)
	}
	pkt := &eapaka.Packet{Code: eapaka.CodeResponse, Identifier: id, Type: p.typ, Subtype: eapaka.SubtypeReauthentication,
		Attributes: []eapaka.Attribute{&eapaka.AtIv{IV: iv}, &eapaka.AtEncrData{EncryptedData: enc}, &eapaka.AtMac{MAC: make([]byte, 16)}}}
	if err := pkt.CalculateAndSetMacWithExtra(p.kAut, nonceS); err != nil {
		t.Fatal(err)
	}
	data, _ := pkt.Marshal()
	return data
}

func reauthMSK(t *testing.T, p peer, identity string, counter uint16, nonceS []byte) []byte {
	t.Helper()
	var k eapaka.ReauthKeys
	var err error
	if p.typ == eapaka.TypeAKAPrime {
		k, err = eapaka.DeriveReauthKeysAKAPrime(identity, counter, nonceS, p.key)
	} else {
		k, err = eapaka.DeriveReauthKeysAKA(identity, counter, nonceS, p.key)
	}
	if err != nil {
		t.Fatal(err)
	}
	return k.MSK
}

// フル認証で再認証 ID を渡し、成功したら文脈を置く。
func TestEngine_ReauthIssue(t *testing.T) {
	logs := captureLogs(t)
	env, rs := reauthEnv(t)
	p, next := fullAuth(t, env, eapaka.TypeAKA)
	user, realm, _ := strings.Cut(next, "@")
	if len(user) != reauth.IDLength || user[0] != reauth.PrefixAKA || "@"+realm != testRealm {
		t.Fatalf("next reauth id = %q", next)
	}
	c := rs.only(t)
	if c.ID != user || c.IMSI != testIMSI || c.EAPType != eapaka.TypeAKA || c.Counter != 1 || c.Count != 0 ||
		c.TenantID != testTenant || c.RuleIndex != 1 || !c.FullAuthAt.Equal(testPseudonymNow) ||
		!bytes.Equal(c.ReauthKey, p.key) || !bytes.Equal(c.KEncr, p.kEncr) || !bytes.Equal(c.KAut, p.kAut) {
		t.Fatalf("context = %+v", c)
	}
	if rs.ttl[user] != 24*time.Hour {
		t.Fatalf("ttl = %v", rs.ttl[user])
	}
	wantLog(t, logs, "REAUTH_ISSUED")
	wantLog(t, logs, "PSEUDONYM_ISSUED")

	// 認証が失敗した会話の再認証 ID では、文脈を置かない
	env2, rs2 := reauthEnv(t)
	identity := "0" + testIMSI + testRealm
	env2.eng.Process(t.Context(), env2.request(identity, identityMsg(1, identity), ""))
	wantReject(t, env2.eng.Process(t.Context(), env2.request(identity, challengeResp(t, 2, eapaka.TypeAKA, make([]byte, 16), testXRES), testTraceID)))
	if len(rs2.m) != 0 {
		t.Fatalf("contexts = %d after a failed authentication", len(rs2.m))
	}

	// 文脈を置けなくても Accept は返す
	env3, rs3 := reauthEnv(t)
	rs3.putErr = errors.New("valkey down")
	fullAuth(t, env3, eapaka.TypeAKA)
	wantLog(t, logs, "REAUTH_STORE_ERR")
}

// 再認証 ID で始めると、ベクターを取らずに高速再認証をする。MSK は新しく導出し、次の再認証 ID で文脈を置き直す。
func TestEngine_Reauth(t *testing.T) {
	for _, typ := range []uint8{eapaka.TypeAKA, eapaka.TypeAKAPrime} {
		name := map[uint8]string{eapaka.TypeAKA: "EAP-AKA", eapaka.TypeAKAPrime: "EAP-AKA'"}[typ]
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			env, rs := reauthEnv(t)
			p, id1 := fullAuth(t, env, typ)
			first := rs.only(t)

			// 1 回目
			env.eng.now = func() time.Time { return testPseudonymNow.Add(time.Hour) }
			_, counter, nonce1, id2 := reauthRequest(t, env, p, id1)
			if counter != 1 || id2 == "" || id2 == id1 {
				t.Fatalf("counter = %d, next = %q", counter, id2)
			}
			res := env.eng.Process(t.Context(), env.request(id1, reauthResp(t, p, 6, 1, nonce1, false), testTraceID))
			if res.Action != eap.ActionAccept || eapCode(res) != 3 || eap.GetEAPIdentifier(res.EAPMessage) != 6 {
				t.Fatalf("result = %+v, want Accept with EAP-Success (Identifier 6)", res)
			}
			if !bytes.Equal(res.MSK, reauthMSK(t, p, id1, 1, nonce1)) {
				t.Fatal("MSK is not the re-authentication MSK")
			}
			if res.VlanID != "100" || res.SessionTimeout != 3600 || res.IMSI != testIMSI {
				t.Fatalf("result = %+v", res)
			}
			if s, ok := env.sess.sessions[res.SessionID]; !ok || s.IMSI != testIMSI || s.TenantID != testTenant {
				t.Fatalf("session = %+v", s)
			}
			if len(env.fetcher.reqs) != 1 {
				t.Fatalf("source was called %d times, want 1 (the full authentication only)", len(env.fetcher.reqs))
			}
			key := "42:" + testIMSI
			if env.usage.authOK[key] != 1 || env.usage.reauthOK[key] != 1 {
				t.Fatalf("usage auth_ok = %d, reauth_ok = %d", env.usage.authOK[key], env.usage.reauthOK[key])
			}
			second := rs.only(t)
			user2, _, _ := strings.Cut(id2, "@")
			if second.ID != user2 || second.Counter != 2 || second.Count != 1 || !second.FullAuthAt.Equal(first.FullAuthAt) ||
				!bytes.Equal(second.ReauthKey, p.key) {
				t.Fatalf("context = %+v", second)
			}
			if rs.ttl[user2] != 23*time.Hour {
				t.Fatalf("ttl = %v, want the rest of the lifetime", rs.ttl[user2])
			}

			// 2 回目（カウンターが進み、NONCE_S は変わる）
			_, counter, nonce2, id3 := reauthRequest(t, env, p, id2)
			if counter != 2 || bytes.Equal(nonce1, nonce2) || id3 == id2 {
				t.Fatalf("counter = %d", counter)
			}
			res = env.eng.Process(t.Context(), env.request(id2, reauthResp(t, p, 6, 2, nonce2, false), testTraceID))
			if res.Action != eap.ActionAccept || !bytes.Equal(res.MSK, reauthMSK(t, p, id2, 2, nonce2)) {
				t.Fatalf("result = %+v", res)
			}

			// 使った再認証 ID をもう一度使うと、フル認証に落ちる
			res = env.eng.Process(t.Context(), env.request(id1, identityMsg(9, id1), ""))
			if got := identityReqKind(t, res); got != "fullauth" {
				t.Fatalf("request = %s, want fullauth", got)
			}
			wantLog(t, logs, "REAUTH_STARTED")
			wantLog(t, logs, "REAUTH_SUCCESS")
			wantLog(t, logs, "REAUTH_FALLBACK")
		})
	}
}

// 文脈があっても、条件が変わっていればフル認証に落とす（AT_FULLAUTH_ID_REQ）。文脈は残らない。
func TestEngine_ReauthFallback(t *testing.T) {
	tests := []struct {
		name   string
		change func(*testEnv, *fakeReauthStore, *string)
		reason string
	}{
		{"発行の設定で止めた", func(e *testEnv, _ *fakeReauthStore, _ *string) { e.eng.cfg.IdentityIssue = config.IssuePseudonym }, "disabled"},
		{"回数の上限", func(e *testEnv, _ *fakeReauthStore, _ *string) { e.eng.cfg.ReauthMaxCount = 0 }, "max_count"},
		{"期限切れ", func(e *testEnv, _ *fakeReauthStore, _ *string) {
			e.eng.now = func() time.Time { return testPseudonymNow.Add(25 * time.Hour) }
		}, "expired"},
		{"別のテナントのエッジ", func(e *testEnv, _ *fakeReauthStore, _ *string) { e.stamps = [][]byte{[]byte("7")} }, "tenant_changed"},
		{"採るルールが変わった", func(e *testEnv, rs *fakeReauthStore, _ *string) {
			for id, c := range rs.m {
				c.RuleIndex = 0
				rs.m[id] = c
			}
		}, "rule_changed"},
		{"方式が違う", func(_ *testEnv, _ *fakeReauthStore, id *string) { *id = "8" + (*id)[1:] }, "no_context"},
		{"文脈の方式と違う", func(_ *testEnv, rs *fakeReauthStore, _ *string) {
			for id, c := range rs.m {
				c.EAPType = eapaka.TypeAKAPrime
				rs.m[id] = c
			}
		}, "method"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)
			env, rs := reauthEnv(t)
			_, id := fullAuth(t, env, eapaka.TypeAKA)
			tt.change(env, rs, &id)
			res := env.eng.Process(t.Context(), env.request(id, identityMsg(5, id), ""))
			if got := identityReqKind(t, res); got != "fullauth" {
				t.Fatalf("request = %s, want fullauth", got)
			}
			if want := `"reason":"` + tt.reason + `"`; !strings.Contains(logs.String(), want) {
				t.Errorf("log does not contain %s", want)
			}
			if len(env.fetcher.reqs) != 1 {
				t.Errorf("source was called %d times", len(env.fetcher.reqs))
			}
			if tt.reason != "disabled" && tt.reason != "no_context" && len(rs.m) != 0 {
				t.Errorf("the context was left")
			}
		})
	}
}

// 回数の上限に達する回には次の再認証 ID を渡さず、文脈も置かない。
func TestEngine_ReauthMaxCount(t *testing.T) {
	env, rs := reauthEnv(t)
	env.eng.cfg.ReauthMaxCount = 2
	p, id1 := fullAuth(t, env, eapaka.TypeAKA)
	_, _, nonce, id2 := reauthRequest(t, env, p, id1)
	if id2 == "" {
		t.Fatal("no next reauth id at the first re-authentication")
	}
	if res := env.eng.Process(t.Context(), env.request(id1, reauthResp(t, p, 6, 1, nonce, false), testTraceID)); res.Action != eap.ActionAccept {
		t.Fatalf("result = %+v", res)
	}
	_, _, nonce, id3 := reauthRequest(t, env, p, id2)
	if id3 != "" {
		t.Fatalf("next reauth id = %q at the last re-authentication", id3)
	}
	if res := env.eng.Process(t.Context(), env.request(id2, reauthResp(t, p, 6, 2, nonce, false), testTraceID)); res.Action != eap.ActionAccept {
		t.Fatalf("result = %+v", res)
	}
	if len(rs.m) != 0 {
		t.Fatalf("contexts = %d, want 0", len(rs.m))
	}
}

// 高速再認証でも、加入者の状態と認可を毎回確かめる。
func TestEngine_ReauthChecksSubscriber(t *testing.T) {
	t.Run("始まる前に止めた", func(t *testing.T) {
		logs := captureLogs(t)
		env, _ := reauthEnv(t)
		_, id := fullAuth(t, env, eapaka.TypeAKA)
		env.setState(subscriber.StateInactive)
		wantReject(t, env.eng.Process(t.Context(), env.request(id, identityMsg(5, id), "")))
		wantLog(t, logs, "AUTH_SUBSCRIBER_INACTIVE")
	})
	t.Run("ルールに合わない AP", func(t *testing.T) {
		logs := captureLogs(t)
		env, _ := reauthEnv(t)
		_, id := fullAuth(t, env, eapaka.TypeAKA)
		req := env.request(id, identityMsg(5, id), "")
		req.NASIdentifier = "another-ap"
		wantReject(t, env.eng.Process(t.Context(), req))
		wantLog(t, logs, "AUTH_POLICY_DENIED")
	})
	t.Run("要求と応答の間に止めた", func(t *testing.T) {
		logs := captureLogs(t)
		env, rs := reauthEnv(t)
		p, id := fullAuth(t, env, eapaka.TypeAKA)
		_, _, nonce, _ := reauthRequest(t, env, p, id)
		env.setState(subscriber.StateTerminated)
		wantReject(t, env.eng.Process(t.Context(), env.request(id, reauthResp(t, p, 6, 1, nonce, false), testTraceID)))
		wantLog(t, logs, "AUTH_SUBSCRIBER_TERMINATED")
		if len(rs.m) != 0 || env.usage.reauthOK["42:"+testIMSI] != 0 {
			t.Error("a context or a usage count was left")
		}
	})
}

func TestEngine_ReauthBadResponses(t *testing.T) {
	tests := []struct {
		name   string
		msg    func(t *testing.T, p peer, nonce []byte) []byte
		reason string
	}{
		{"MAC が違う（NONCE_S を足していない）", func(t *testing.T, p peer, _ []byte) []byte { return reauthResp(t, p, 6, 1, nil, false) }, "mac"},
		{"鍵が違う", func(t *testing.T, p peer, nonce []byte) []byte {
			p.kAut = bytes.Repeat([]byte{9}, len(p.kAut))
			return reauthResp(t, p, 6, 1, nonce, false)
		}, "mac"},
		{"カウンターが違う", func(t *testing.T, p peer, nonce []byte) []byte { return reauthResp(t, p, 6, 2, nonce, false) }, "counter"},
		{"AT_ENCR_DATA がない", func(t *testing.T, p peer, nonce []byte) []byte {
			pkt := &eapaka.Packet{Code: eapaka.CodeResponse, Identifier: 6, Type: p.typ, Subtype: eapaka.SubtypeReauthentication,
				Attributes: []eapaka.Attribute{&eapaka.AtMac{MAC: make([]byte, 16)}}}
			if err := pkt.CalculateAndSetMacWithExtra(p.kAut, nonce); err != nil {
				t.Fatal(err)
			}
			data, _ := pkt.Marshal()
			return data
		}, "no_encr_data"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)
			env, rs := reauthEnv(t)
			p, id := fullAuth(t, env, eapaka.TypeAKA)
			_, _, nonce, _ := reauthRequest(t, env, p, id)
			res := env.eng.Process(t.Context(), env.request(id, tt.msg(t, p, nonce), testTraceID))
			wantReject(t, res)
			if got := eap.GetEAPIdentifier(res.EAPMessage); got != 6 {
				t.Errorf("EAP-Failure Identifier = %d", got)
			}
			wantLog(t, logs, "REAUTH_FAILED")
			if want := `"reason":"` + tt.reason + `"`; !strings.Contains(logs.String(), want) {
				t.Errorf("log does not contain %s", want)
			}
			if len(rs.m) != 0 {
				t.Error("a context was left after a failed re-authentication")
			}
			if _, err := env.ctx.Get(t.Context(), testTraceID); err == nil {
				t.Error("the EAP context was not deleted")
			}
		})
	}
	t.Run("フル認証の途中に Reauthentication の応答", func(t *testing.T) {
		env, _ := reauthEnv(t)
		identity := "0" + testIMSI + testRealm
		_, kAut := env.startChallenge(t, identity)
		p := peer{typ: eapaka.TypeAKA, kAut: kAut, kEncr: make([]byte, 16)}
		wantReject(t, env.eng.Process(t.Context(), env.request(identity, reauthResp(t, p, 2, 1, make([]byte, 16), false), testTraceID)))
	})
	t.Run("高速再認証の途中に Challenge の応答", func(t *testing.T) {
		env, _ := reauthEnv(t)
		p, id := fullAuth(t, env, eapaka.TypeAKA)
		reauthRequest(t, env, p, id)
		wantReject(t, env.eng.Process(t.Context(), env.request(id, challengeResp(t, 6, eapaka.TypeAKA, p.kAut, testXRES), testTraceID)))
	})
}

// 端末が AT_COUNTER_TOO_SMALL で答えたら、同じ会話でフル認証にする。鍵の導出には、この会話の ID（再認証 ID）を使う。
func TestEngine_ReauthCounterTooSmall(t *testing.T) {
	logs := captureLogs(t)
	env, rs := reauthEnv(t)
	p, id := fullAuth(t, env, eapaka.TypeAKA)
	_, _, nonce, _ := reauthRequest(t, env, p, id)
	res := env.eng.Process(t.Context(), env.request(id, reauthResp(t, p, 6, 1, nonce, true), testTraceID))
	pkt, err := eapaka.Parse(res.EAPMessage)
	if res.Action != eap.ActionChallenge || err != nil || pkt.Subtype != eapaka.SubtypeChallenge || pkt.Identifier != 7 {
		t.Fatalf("result = %+v, want AKA-Challenge (Identifier 7)", res)
	}
	if len(env.fetcher.reqs) != 2 || env.fetcher.reqs[1].IMSI != testIMSI {
		t.Fatalf("fetch = %+v", env.fetcher.reqs)
	}
	k := eapaka.DeriveKeysAKA(id, testCK, testIK)
	_, inner := decryptInner(t, res.EAPMessage, k.K_encr, k.K_aut)
	if len(inner) == 0 {
		t.Fatal("no next identities in the challenge")
	}
	res = env.eng.Process(t.Context(), env.request(id, challengeResp(t, 7, eapaka.TypeAKA, k.K_aut, testXRES), testTraceID))
	if res.Action != eap.ActionAccept || !bytes.Equal(res.MSK, k.MSK) {
		t.Fatalf("result = %+v, want Accept with the full authentication MSK", res)
	}
	// フル認証としてやり直したので、文脈はカウンター 1 から
	if c := rs.only(t); c.Counter != 1 || c.Count != 0 || !bytes.Equal(c.ReauthKey, k.MK) {
		t.Fatalf("context = %+v", c)
	}
	if env.usage.authOK["42:"+testIMSI] != 2 || env.usage.reauthOK["42:"+testIMSI] != 0 {
		t.Fatalf("usage = %+v / %+v", env.usage.authOK, env.usage.reauthOK)
	}
	if !strings.Contains(logs.String(), `"reason":"counter_too_small"`) {
		t.Error("log does not contain the reason counter_too_small")
	}
}

// 仮名で始めたフル認証でも再認証 ID を渡し、その ID で高速再認証ができる。
func TestEngine_ReauthAfterPseudonym(t *testing.T) {
	env, _ := reauthEnv(t)
	user, _ := keyring(t, testPseudonymKey).Issue('2', testIMSI, testPseudonymNow)
	p, id := fullAuthAs(t, env, eapaka.TypeAKA, user+testRealm, 1)
	_, _, nonce, _ := reauthRequest(t, env, p, id)
	res := env.eng.Process(t.Context(), env.request(id, reauthResp(t, p, 6, 1, nonce, false), testTraceID))
	if res.Action != eap.ActionAccept || res.IMSI != testIMSI {
		t.Fatalf("result = %+v", res)
	}
}

// 再同期の後の Challenge でも、次の再認証 ID に端末の ID の realm が付き、その ID で文脈が置かれる。
func TestEngine_ReauthIssueAfterResync(t *testing.T) {
	env, rs := reauthEnv(t)
	identity := "0" + testIMSI + testRealm
	env.startChallenge(t, identity)
	res := env.eng.Process(t.Context(), env.request(identity,
		akaMsg(2, eapaka.TypeAKA, eapaka.SubtypeSynchronizationFailure, &eapaka.AtAuts{Auts: make([]byte, 14)}), testTraceID))
	if res.Action != eap.ActionChallenge {
		t.Fatalf("result = %+v, want a new Challenge", res)
	}
	k := eapaka.DeriveKeysAKA(identity, testCK, testIK)
	_, inner := decryptInner(t, res.EAPMessage, k.K_encr, k.K_aut)
	var next string
	for _, a := range inner {
		if r, ok := a.(*eapaka.AtNextReauthId); ok {
			next = r.Identity
		}
	}
	user, realm, ok := strings.Cut(next, "@")
	if !ok || "@"+realm != testRealm || len(user) != reauth.IDLength {
		t.Fatalf("next reauth id after the resync = %q, want <23 characters>%s", next, testRealm)
	}
	res = env.eng.Process(t.Context(), env.request(identity, challengeResp(t, 3, eapaka.TypeAKA, k.K_aut, testXRES), testTraceID))
	if res.Action != eap.ActionAccept {
		t.Fatalf("result = %+v, want Accept", res)
	}
	if c := rs.only(t); c.ID != user {
		t.Fatalf("context id = %q, want %q", c.ID, user)
	}
}

// 期限まで残りがなければ、文脈を置かず、渡したというログも出さない。
func TestEngine_ReauthNoContextAtTheEndOfLife(t *testing.T) {
	logs := captureLogs(t)
	env, rs := reauthEnv(t)
	p, id := fullAuth(t, env, eapaka.TypeAKA)
	_, _, nonce, next := reauthRequest(t, env, p, id)
	if next == "" {
		t.Fatal("no next reauth id")
	}
	// 要求と応答の間に期限が来た
	env.eng.now = func() time.Time { return testPseudonymNow.Add(24 * time.Hour) }
	logs.Reset()
	res := env.eng.Process(t.Context(), env.request(id, reauthResp(t, p, 6, 1, nonce, false), testTraceID))
	if res.Action != eap.ActionAccept {
		t.Fatalf("result = %+v, want Accept", res)
	}
	if len(rs.m) != 0 || strings.Contains(logs.String(), "REAUTH_ISSUED") {
		t.Fatalf("a context was stored or REAUTH_ISSUED was logged at the end of the lifetime")
	}
}

// ほかの EAP サーバーが realm を付けずに渡した再認証 ID・仮名を持ったままの端末は、それを realm なしで出す（RFC 4187 §4.1.1.7）。
// 拒否せずに、フル認証の ID を求め直す。発行の設定によらない。
func TestEngine_TemporaryIDWithoutRealm(t *testing.T) {
	const foreignReauth, foreignPseudonym = "4e21e2e6e0c1adcf7310d", "2f0e1d2c3b4a596877665"
	permanent := "0" + testIMSI + testRealm
	identityResp := func(id uint8, identity string) []byte {
		return akaMsg(id, eapaka.TypeAKA, eapaka.SubtypeIdentity, &eapaka.AtIdentity{Identity: identity})
	}
	for _, issue := range []config.IdentityIssue{config.IssueNone, config.IssuePseudonym, config.IssueBoth} {
		t.Run("再認証 ID（"+string(issue)+"）", func(t *testing.T) {
			logs := captureLogs(t)
			env := pseudonymEnv(t, issue)
			env.eng.SetReauthStore(&fakeReauthStore{m: map[string]reauth.Context{}, ttl: map[string]time.Duration{}})
			res := env.eng.Process(t.Context(), env.request(foreignReauth, identityMsg(1, foreignReauth), ""))
			if got := identityReqKind(t, res); got != "fullauth" {
				t.Fatalf("request = %s, want fullauth", got)
			}
			wantLog(t, logs, "REAUTH_FALLBACK")
			// 端末は、持っていたほかのサーバーの仮名（realm は端末が付ける）を返す。読めないので永続 ID を求める
			res = env.eng.Process(t.Context(), env.request("", identityResp(2, foreignPseudonym+testRealm), testTraceID))
			if got := identityReqKind(t, res); got != "permanent" {
				t.Fatalf("request = %s, want permanent", got)
			}
			res = env.eng.Process(t.Context(), env.request("", identityResp(3, permanent), testTraceID))
			if res.Action != eap.ActionChallenge || res.IMSI != testIMSI {
				t.Fatalf("result = %+v, want Challenge", res)
			}
			if strings.Contains(logs.String(), "EAP_IDENTITY_INVALID") {
				t.Errorf("EAP_IDENTITY_INVALID was logged: %s", logs.String())
			}
		})
	}
	t.Run("仮名", func(t *testing.T) {
		logs := captureLogs(t)
		env := pseudonymEnv(t, config.IssueBoth)
		res := env.eng.Process(t.Context(), env.request(foreignPseudonym, identityMsg(1, foreignPseudonym), ""))
		if got := identityReqKind(t, res); got != "permanent" {
			t.Fatalf("request = %s, want permanent", got)
		}
		wantLog(t, logs, "PSEUDONYM_UNREADABLE")
		res = env.eng.Process(t.Context(), env.request("", identityResp(2, permanent), testTraceID))
		if res.Action != eap.ActionChallenge || res.IMSI != testIMSI {
			t.Fatalf("result = %+v, want Challenge", res)
		}
	})
	t.Run("永続 ID は realm がなければ今までどおり拒否する", func(t *testing.T) {
		env := pseudonymEnv(t, config.IssueBoth)
		wantReject(t, env.eng.Process(t.Context(), env.request("", identityMsg(1, "0"+testIMSI), "")))
		if len(env.fetcher.reqs) != 0 {
			t.Fatal("source was called")
		}
	})
}

// realm のない ID で始まった認証では、次の再認証 ID にも realm を付けない（「ID@」という形を渡さない）。
func TestEngine_NextReauthIDWithoutRealm(t *testing.T) {
	t.Run("フル認証（realm のない仮名）", func(t *testing.T) {
		env, rs := reauthEnv(t)
		own, err := keyring(t, testPseudonymKey).Issue(pseudonym.PrefixAKA, testIMSI, testPseudonymNow)
		if err != nil {
			t.Fatal(err)
		}
		_, next := fullAuthAs(t, env, eapaka.TypeAKA, own, 1)
		if len(next) != reauth.IDLength || strings.Contains(next, "@") || rs.only(t).ID != next {
			t.Fatalf("next reauth id = %q", next)
		}
	})
	t.Run("高速再認証（realm を落とした再認証 ID）", func(t *testing.T) {
		env, _ := reauthEnv(t)
		p, withRealm := fullAuth(t, env, eapaka.TypeAKA)
		user, _, _ := strings.Cut(withRealm, "@")
		_, _, _, next := reauthRequest(t, env, p, user)
		if len(next) != reauth.IDLength || strings.Contains(next, "@") {
			t.Fatalf("next reauth id = %q", next)
		}
	})
}
