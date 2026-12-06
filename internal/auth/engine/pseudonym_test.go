package engine

import (
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/oyaguma3/aka-radius/internal/auth/config"
	"github.com/oyaguma3/aka-radius/internal/auth/eap"
	"github.com/oyaguma3/aka-radius/internal/auth/eap/aka"
	"github.com/oyaguma3/aka-radius/internal/auth/eap/akaprime"
	"github.com/oyaguma3/aka-radius/internal/pseudonym"
	"github.com/oyaguma3/aka-radius/internal/subscriber"
	eapaka "github.com/oyaguma3/go-eapaka"
)

const (
	testPseudonymKey  = "0=000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	otherPseudonymKey = "0=ff0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
)

var testPseudonymNow = time.Date(2026, 12, 6, 15, 30, 0, 0, time.UTC)

func keyring(t *testing.T, file string) *pseudonym.Keyring {
	t.Helper()
	k, err := pseudonym.Parse(strings.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// pseudonymEnv は、仮名の鍵を持ち、issue の設定で動くエンジンを作る。
func pseudonymEnv(t *testing.T, issue config.IdentityIssue) *testEnv {
	t.Helper()
	env := newEnv(t)
	h := &pseudonym.Holder{}
	h.Store(keyring(t, testPseudonymKey))
	env.eng.SetPseudonymKeys(h)
	env.eng.cfg.IdentityIssue = issue
	env.eng.cfg.PseudonymMaxAge = 48 * time.Hour
	env.eng.now = func() time.Time { return testPseudonymNow }
	return env
}

// nextPseudonym は Challenge の AT_ENCR_DATA を K_encr で復号し、AT_NEXT_PSEUDONYM を返す（なければ空）。AT_MAC も確かめる。
func nextPseudonym(t *testing.T, challenge, kEncr, kAut []byte) (next string, iv []byte) {
	t.Helper()
	pkt, err := eapaka.Parse(challenge)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := pkt.VerifyMac(kAut); err != nil || !ok {
		t.Fatalf("AT_MAC of the challenge is invalid: %v", err)
	}
	if _, ok := pkt.Attributes[len(pkt.Attributes)-1].(*eapaka.AtMac); !ok {
		t.Fatal("AT_MAC is not the last attribute")
	}
	atIV, okIV := eap.GetAttribute[*eapaka.AtIv](pkt)
	atEncr, okEncr := eap.GetAttribute[*eapaka.AtEncrData](pkt)
	if okIV != okEncr {
		t.Fatalf("AT_IV present = %v, AT_ENCR_DATA present = %v", okIV, okEncr)
	}
	if !okEncr {
		return "", nil
	}
	attrs, err := eapaka.DecryptAttributes(kEncr, atIV.IV, atEncr.EncryptedData)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range attrs {
		if p, ok := a.(*eapaka.AtNextPseudonym); ok {
			next = p.Pseudonym
		}
		if _, ok := a.(*eapaka.AtNextReauthId); ok {
			t.Error("AT_NEXT_REAUTH_ID is present")
		}
	}
	return next, atIV.IV
}

func TestEngine_PseudonymIssue(t *testing.T) {
	tests := []struct {
		name   string
		prefix string
		typ    uint8
		want   byte
	}{
		{"EAP-AKA", "0", eapaka.TypeAKA, pseudonym.PrefixAKA},
		{"EAP-AKA'", "6", eapaka.TypeAKAPrime, pseudonym.PrefixAKAPrime},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)
			env := pseudonymEnv(t, config.IssuePseudonym)
			identity := tt.prefix + testIMSI + testRealm
			var kEncr, kAut []byte
			if tt.typ == eapaka.TypeAKAPrime {
				k := akaprime.DeriveKeys(identity, testCK, testIK)
				kEncr, kAut = k.K_encr, k.K_aut
			} else {
				k := aka.DeriveKeys(identity, testCK, testIK)
				kEncr, kAut = k.K_encr, k.K_aut
			}
			seen := map[string]bool{}
			for i := range 3 {
				res := env.eng.Process(t.Context(), env.request(identity, identityMsg(1, identity), ""))
				if res.Action != eap.ActionChallenge {
					t.Fatalf("result = %+v", res)
				}
				next, iv := nextPseudonym(t, res.EAPMessage, kEncr, kAut)
				if len(next) != pseudonym.Length || next[0] != tt.want || strings.Contains(next, "@") {
					t.Fatalf("next pseudonym = %q", next)
				}
				if seen[next] || seen[hex.EncodeToString(iv)] {
					t.Fatalf("round %d: the pseudonym or the IV was reused", i)
				}
				seen[next], seen[hex.EncodeToString(iv)] = true, true
				opened, err := keyring(t, testPseudonymKey).Open(next, testPseudonymNow, 0)
				if err != nil || opened.IMSI != testIMSI {
					t.Fatalf("opened = %+v, %v", opened, err)
				}
				// 仮名を載せた Challenge でも、端末の応答は今までどおり通る
				res = env.eng.Process(t.Context(), env.request(identity, challengeResp(t, 2, tt.typ, kAut, testXRES), testTraceID))
				if res.Action != eap.ActionAccept {
					t.Fatalf("result = %+v, want Accept", res)
				}
			}
			wantLog(t, logs, "PSEUDONYM_ISSUED")
		})
	}
}

// 仮名を渡さない設定（none・reauth）では AT_ENCR_DATA を載せない。鍵がないのに渡す設定なら、渡さずに続ける。
func TestEngine_PseudonymNotIssued(t *testing.T) {
	identity := "0" + testIMSI + testRealm
	k := aka.DeriveKeys(identity, testCK, testIK)
	for _, issue := range []config.IdentityIssue{config.IssueNone, config.IssueReauth} {
		env := pseudonymEnv(t, issue)
		res := env.eng.Process(t.Context(), env.request(identity, identityMsg(1, identity), ""))
		if next, _ := nextPseudonym(t, res.EAPMessage, k.K_encr, k.K_aut); next != "" {
			t.Errorf("issue %q: next pseudonym = %q", issue, next)
		}
	}
	logs := captureLogs(t)
	env := newEnv(t)
	env.eng.cfg.IdentityIssue = config.IssueBoth
	res := env.eng.Process(t.Context(), env.request(identity, identityMsg(1, identity), ""))
	if next, _ := nextPseudonym(t, res.EAPMessage, k.K_encr, k.K_aut); res.Action != eap.ActionChallenge || next != "" {
		t.Errorf("without keys: result = %+v, next pseudonym = %q", res, next)
	}
	wantLog(t, logs, "PSEUDONYM_ISSUE_ERR")
}

// 仮名で始めると、IMSI に戻してフル認証をする。鍵の導出には端末が送った仮名（realm つき）を使う。
func TestEngine_PseudonymFullAuth(t *testing.T) {
	logs := captureLogs(t)
	env := pseudonymEnv(t, config.IssueNone) // 発行しない設定でも、鍵があれば発行済みの仮名は読む
	user, err := keyring(t, testPseudonymKey).Issue(pseudonym.PrefixAKA, testIMSI, testPseudonymNow.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	identity := user + testRealm
	res := env.eng.Process(t.Context(), env.request(identity, identityMsg(1, identity), ""))
	if res.Action != eap.ActionChallenge || res.IMSI != testIMSI {
		t.Fatalf("result = %+v, want Challenge for %s", res, testIMSI)
	}
	if pkt, _ := eapaka.Parse(res.EAPMessage); pkt == nil || pkt.Subtype != eapaka.SubtypeChallenge {
		t.Fatalf("the request is not AKA-Challenge: %+v", pkt)
	}
	if len(env.fetcher.reqs) != 1 || env.fetcher.reqs[0].IMSI != testIMSI {
		t.Fatalf("fetch = %+v", env.fetcher.reqs)
	}
	c, _ := env.ctx.Get(t.Context(), testTraceID)
	if c.IMSI != testIMSI || c.Identity != identity || c.TenantID != testTenant {
		t.Fatalf("context = %+v", c)
	}
	kAut := aka.DeriveKeys(identity, testCK, testIK).K_aut
	res = env.eng.Process(t.Context(), env.request(identity, challengeResp(t, 2, eapaka.TypeAKA, kAut, testXRES), testTraceID))
	if res.Action != eap.ActionAccept {
		t.Fatalf("result = %+v, want Accept", res)
	}
	if s, ok := env.sess.sessions[res.SessionID]; !ok || s.IMSI != testIMSI {
		t.Fatalf("session = %+v", s)
	}
	wantLog(t, logs, "PSEUDONYM_ACCEPTED")
}

// 仮名でも、加入者の状態と認可はベクターを取る前に確かめる。
func TestEngine_PseudonymInactiveSubscriber(t *testing.T) {
	logs := captureLogs(t)
	env := pseudonymEnv(t, config.IssueBoth)
	env.setState(subscriber.StateInactive)
	user, _ := keyring(t, testPseudonymKey).Issue(pseudonym.PrefixAKA, testIMSI, testPseudonymNow)
	wantReject(t, env.eng.Process(t.Context(), env.request("", identityMsg(1, user+testRealm), "")))
	if len(env.fetcher.reqs) != 0 {
		t.Error("source was called")
	}
	wantLog(t, logs, "AUTH_SUBSCRIBER_INACTIVE")
}

func identityReqKind(t *testing.T, res *eap.Result) string {
	t.Helper()
	pkt, err := eapaka.Parse(res.EAPMessage)
	if res.Action != eap.ActionChallenge || err != nil || pkt.Subtype != eapaka.SubtypeIdentity || len(pkt.Attributes) != 1 {
		t.Fatalf("result = %+v, want AKA-Identity request", res)
	}
	switch pkt.Attributes[0].(type) {
	case *eapaka.AtPermanentIdReq:
		return "permanent"
	case *eapaka.AtFullauthIdReq:
		return "fullauth"
	}
	t.Fatalf("unexpected attribute %T", pkt.Attributes[0])
	return ""
}

// 読めない仮名（期限切れ、鍵が違う、形が違う）なら永続 ID を求め、永続 ID でフル認証になる。
func TestEngine_PseudonymUnreadable(t *testing.T) {
	expired, _ := keyring(t, testPseudonymKey).Issue(pseudonym.PrefixAKA, testIMSI, testPseudonymNow.Add(-72*time.Hour))
	otherKey, _ := keyring(t, otherPseudonymKey).Issue(pseudonym.PrefixAKA, testIMSI, testPseudonymNow)
	permanent := "0" + testIMSI + testRealm
	for _, tt := range []struct{ name, user, reason string }{
		{"期限切れ", expired, "expired"},
		{"鍵が違う", otherKey, "invalid"},
		{"ほかのサーバーの仮名", "2" + strings.Repeat("ab", 10), "format"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)
			env := pseudonymEnv(t, config.IssueBoth)
			res := env.eng.Process(t.Context(), env.request("", identityMsg(1, tt.user+testRealm), ""))
			if got := identityReqKind(t, res); got != "permanent" {
				t.Fatalf("request = %s, want permanent", got)
			}
			if len(env.fetcher.reqs) != 0 {
				t.Fatal("source was called")
			}
			wantLog(t, logs, "PSEUDONYM_UNREADABLE")
			wantLog(t, logs, "EAP_PERMANENT_ID_REQUESTED")
			if want := `"reason":"` + tt.reason + `"`; !strings.Contains(logs.String(), want) {
				t.Errorf("log does not contain %s: %s", want, logs.String())
			}
			res = env.eng.Process(t.Context(), env.request("",
				akaMsg(2, eapaka.TypeAKA, eapaka.SubtypeIdentity, &eapaka.AtIdentity{Identity: permanent}), testTraceID))
			if res.Action != eap.ActionChallenge || res.IMSI != testIMSI {
				t.Fatalf("result = %+v, want Challenge", res)
			}
		})
	}
}

// 期限を決めていなければ（既定）、鍵で戻せる仮名は発行からの時間によらず受ける。
func TestEngine_PseudonymNoExpiry(t *testing.T) {
	old, _ := keyring(t, testPseudonymKey).Issue(pseudonym.PrefixAKA, testIMSI, testPseudonymNow.Add(-5*365*24*time.Hour))
	logs := captureLogs(t)
	env := pseudonymEnv(t, config.IssueBoth)
	env.eng.cfg.PseudonymMaxAge = 0
	res := env.eng.Process(t.Context(), env.request("", identityMsg(1, old+testRealm), ""))
	if res.Action != eap.ActionChallenge || res.IMSI != testIMSI {
		t.Fatalf("result = %+v, want Challenge", res)
	}
	wantLog(t, logs, "PSEUDONYM_ACCEPTED")
}

// 読めない仮名で永続 ID を求めたのに、端末が AKA-Client-Error で断る（永続 ID を返さない設定の端末）。
// 拒否し、何を求めていたか・誤りのコード・端末が出していた仮名をログに残す。期限切れの仮名なら IMSI も残す。
func TestEngine_PermanentIDRefused(t *testing.T) {
	expired, _ := keyring(t, testPseudonymKey).Issue(pseudonym.PrefixAKA, testIMSI, testPseudonymNow.Add(-72*time.Hour))
	foreign := "2" + strings.Repeat("ab", 10)
	for _, tt := range []struct{ name, user, imsi string }{
		{"期限切れ", expired, testIMSI},
		{"ほかのサーバーの仮名", foreign, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := pseudonymEnv(t, config.IssueBoth)
			res := env.eng.Process(t.Context(), env.request("", identityMsg(1, tt.user+testRealm), ""))
			if got := identityReqKind(t, res); got != "permanent" {
				t.Fatalf("request = %s, want permanent", got)
			}
			logs := captureLogs(t)
			res = env.eng.Process(t.Context(), env.request("",
				akaMsg(2, eapaka.TypeAKA, eapaka.SubtypeClientError, &eapaka.AtClientErrorCode{Code: 0}), testTraceID))
			wantReject(t, res)
			if len(env.fetcher.reqs) != 0 {
				t.Fatal("source was called")
			}
			wantLog(t, logs, "EAP_CLIENT_ERROR")
			for _, want := range []string{
				`"requested":"permanent_id"`,
				`"error_code":0`,
				`"identity":"` + tt.user + testRealm + `"`,
				`"imsi":"` + tt.imsi + `"`,
			} {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("log does not contain %s: %s", want, logs.String())
				}
			}
		})
	}
}

// 再認証 ID で始めると、仮名か永続 ID を求める（AT_FULLAUTH_ID_REQ）。仮名を読めなければ、続けて永続 ID を求める。
func TestEngine_ReauthIDFallsBackToFullAuth(t *testing.T) {
	reauthID := "4" + strings.Repeat("r", 22) + testRealm
	good, _ := keyring(t, testPseudonymKey).Issue(pseudonym.PrefixAKA, testIMSI, testPseudonymNow)
	bad, _ := keyring(t, otherPseudonymKey).Issue(pseudonym.PrefixAKA, testIMSI, testPseudonymNow)
	permanent := "0" + testIMSI + testRealm
	identityResp := func(id uint8, identity string) []byte {
		return akaMsg(id, eapaka.TypeAKA, eapaka.SubtypeIdentity, &eapaka.AtIdentity{Identity: identity})
	}
	start := func(t *testing.T) *testEnv {
		t.Helper()
		env := pseudonymEnv(t, config.IssueBoth)
		res := env.eng.Process(t.Context(), env.request("", identityMsg(1, reauthID), ""))
		if got := identityReqKind(t, res); got != "fullauth" {
			t.Fatalf("request = %s, want fullauth", got)
		}
		return env
	}
	t.Run("仮名が返る", func(t *testing.T) {
		env := start(t)
		res := env.eng.Process(t.Context(), env.request("", identityResp(2, good+testRealm), testTraceID))
		if res.Action != eap.ActionChallenge || res.IMSI != testIMSI {
			t.Fatalf("result = %+v, want Challenge", res)
		}
		kAut := aka.DeriveKeys(good+testRealm, testCK, testIK).K_aut
		res = env.eng.Process(t.Context(), env.request("", challengeResp(t, 3, eapaka.TypeAKA, kAut, testXRES), testTraceID))
		if res.Action != eap.ActionAccept {
			t.Fatalf("result = %+v, want Accept", res)
		}
	})
	t.Run("永続 ID が返る", func(t *testing.T) {
		env := start(t)
		res := env.eng.Process(t.Context(), env.request("", identityResp(2, permanent), testTraceID))
		if res.Action != eap.ActionChallenge || res.IMSI != testIMSI {
			t.Fatalf("result = %+v, want Challenge", res)
		}
	})
	t.Run("読めない仮名が返ると永続 ID を求める", func(t *testing.T) {
		env := start(t)
		res := env.eng.Process(t.Context(), env.request("", identityResp(2, bad+testRealm), testTraceID))
		if got := identityReqKind(t, res); got != "permanent" {
			t.Fatalf("request = %s, want permanent", got)
		}
		if got := eap.GetEAPIdentifier(res.EAPMessage); got != 3 {
			t.Fatalf("Identifier = %d, want 3", got)
		}
		// 永続 ID を求めた後にまた仮名が返れば拒否する
		res2 := env.eng.Process(t.Context(), env.request("", identityResp(3, bad+testRealm), testTraceID))
		wantReject(t, res2)
		if _, err := env.ctx.Get(t.Context(), testTraceID); err == nil {
			t.Error("the context was not deleted")
		}
	})
	t.Run("読めない仮名の後に永続 ID が返る", func(t *testing.T) {
		env := start(t)
		env.eng.Process(t.Context(), env.request("", identityResp(2, bad+testRealm), testTraceID))
		res := env.eng.Process(t.Context(), env.request("", identityResp(3, permanent), testTraceID))
		if res.Action != eap.ActionChallenge || res.IMSI != testIMSI {
			t.Fatalf("result = %+v, want Challenge", res)
		}
		kAut := aka.DeriveKeys(permanent, testCK, testIK).K_aut
		res = env.eng.Process(t.Context(), env.request("", challengeResp(t, 4, eapaka.TypeAKA, kAut, testXRES), testTraceID))
		if res.Action != eap.ActionAccept {
			t.Fatalf("result = %+v, want Accept", res)
		}
	})
	t.Run("また再認証 ID が返れば永続 ID を求め、それでも再認証 ID なら拒否する", func(t *testing.T) {
		env := start(t)
		res := env.eng.Process(t.Context(), env.request("", identityResp(2, reauthID), testTraceID))
		if got := identityReqKind(t, res); got != "permanent" {
			t.Fatalf("request = %s, want permanent", got)
		}
		wantReject(t, env.eng.Process(t.Context(), env.request("", identityResp(3, reauthID), testTraceID)))
	})
	t.Run("また再認証 ID が返った後に永続 ID が返る", func(t *testing.T) {
		env := start(t)
		env.eng.Process(t.Context(), env.request("", identityResp(2, reauthID), testTraceID))
		res := env.eng.Process(t.Context(), env.request("", identityResp(3, permanent), testTraceID))
		if res.Action != eap.ActionChallenge || res.IMSI != testIMSI {
			t.Fatalf("result = %+v, want Challenge", res)
		}
	})
}

// 公開鍵で暗号化された永続 ID（先頭が NUL）は、専用の event_id を出して拒否する。
func TestEngine_EncryptedIdentityRejected(t *testing.T) {
	logs := captureLogs(t)
	env := pseudonymEnv(t, config.IssueBoth)
	wantReject(t, env.eng.Process(t.Context(), env.request("", identityMsg(1, "\x00QUJDREVGRw=="+testRealm), "")))
	if len(env.fetcher.reqs) != 0 {
		t.Error("source was called")
	}
	wantLog(t, logs, "EAP_IDENTITY_ENCRYPTED")
}
