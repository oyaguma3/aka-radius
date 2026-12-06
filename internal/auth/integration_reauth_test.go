package auth

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/oyaguma3/aka-radius/internal/auth/config"
	"github.com/oyaguma3/aka-radius/internal/pseudonym"
	"github.com/oyaguma3/aka-radius/internal/reauth"
	"github.com/oyaguma3/aka-radius/internal/subscriber"
	"github.com/oyaguma3/aka-radius/internal/usage"
	eapaka "github.com/oyaguma3/go-eapaka"
	"layeh.com/radius"
	"layeh.com/radius/rfc2865"
	"layeh.com/radius/rfc2869"
)

// eapOf は応答の EAP-Message を読む。
func eapOf(t *testing.T, resp *radius.Packet) *eapaka.Packet {
	t.Helper()
	msg, err := rfc2869.EAPMessage_Lookup(resp)
	if err != nil {
		t.Fatal(err)
	}
	pkt, err := eapaka.Parse(msg)
	if err != nil {
		t.Fatalf("parse EAP: %v", err)
	}
	return pkt
}

// encrypted は AT_IV と AT_ENCR_DATA を K_encr で復号する。
func encrypted(t *testing.T, pkt *eapaka.Packet, kEncr []byte) []eapaka.Attribute {
	t.Helper()
	iv, ok1 := attr[*eapaka.AtIv](pkt)
	enc, ok2 := attr[*eapaka.AtEncrData](pkt)
	if !ok1 || !ok2 {
		t.Fatalf("AT_IV or AT_ENCR_DATA is missing: %+v", pkt.Attributes)
	}
	inner, err := eapaka.DecryptAttributes(kEncr, iv.IV, enc.EncryptedData)
	if err != nil {
		t.Fatal(err)
	}
	return inner
}

// 本物の UDP・Valkey（miniredis）・偽の取得先で、フル認証 → 高速再認証 → 仮名でのフル認証 → 加入者の停止、を通す。
func TestIntegration_PseudonymAndFastReauth(t *testing.T) {
	ring, err := pseudonym.Parse(strings.NewReader("1=000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"))
	if err != nil {
		t.Fatal(err)
	}
	keys := &pseudonym.Holder{}
	keys.Store(ring)
	env := startAuthWith(t, func(cfg *config.Config) {
		cfg.IdentityIssue = config.IssueBoth
		cfg.PseudonymMaxAge = 24 * time.Hour
		cfg.ReauthMaxCount = 8
		cfg.ReauthMaxAge = time.Hour
	}, keys)
	permanent := "0" + itIMSI + itRealm

	// 1. 永続 ID でフル認証。Challenge で次の仮名と再認証 ID を受け取る
	pkt, state := challenge(t, env.exchange(t, permanent, identityMessage(1, permanent), nil))
	v := env.fake.Vectors()[0]
	k := eapaka.DeriveKeysAKA(permanent, v.CK, v.IK)
	if ok, err := pkt.VerifyMac(k.K_aut); err != nil || !ok {
		t.Fatalf("AT_MAC of the challenge does not verify: %v", err)
	}
	var nextPseudonym, reauthID string
	for _, a := range encrypted(t, pkt, k.K_encr) {
		switch x := a.(type) {
		case *eapaka.AtNextPseudonym:
			nextPseudonym = x.Pseudonym
		case *eapaka.AtNextReauthId:
			reauthID = x.Identity
		}
	}
	if len(nextPseudonym) != pseudonym.Length || !strings.HasSuffix(reauthID, itRealm) {
		t.Fatalf("next pseudonym = %q, next reauth id = %q", nextPseudonym, reauthID)
	}
	resp := env.exchange(t, permanent, challengeResponse(t, pkt.Identifier, false, k.K_aut, v.XRES), state)
	checkAccept(t, env.lastReq, resp, k.MSK)
	firstClass := rfc2865.Class_Get(resp)
	if members, _ := env.mr.ZMembers(reauth.IndexKey); len(members) != 1 || !env.mr.Exists(reauth.IMSIKey(itIMSI)) {
		t.Fatal("the re-authentication context was not stored")
	}
	if raw := env.mr.HGet(reauth.Key(strings.TrimSuffix(reauthID, itRealm)), "keys"); raw == "" {
		t.Fatal("the context has no keys field")
	}

	// 2. 再認証 ID で高速再認証。取得先は呼ばれず、MSK は新しく導出され、新しいセッション（Class）になる
	resp = env.exchange(t, reauthID, identityMessage(2, reauthID), nil)
	if resp.Code != radius.CodeAccessChallenge {
		t.Fatalf("response = %v, want Access-Challenge", resp.Code)
	}
	req := eapOf(t, resp)
	if req.Subtype != eapaka.SubtypeReauthentication {
		t.Fatalf("subtype = %d, want Reauthentication", req.Subtype)
	}
	if ok, err := req.VerifyMac(k.K_aut); err != nil || !ok {
		t.Fatalf("AT_MAC of the re-authentication request does not verify: %v", err)
	}
	var counter uint16
	var nonceS []byte
	var nextReauthID string
	for _, a := range encrypted(t, req, k.K_encr) {
		switch x := a.(type) {
		case *eapaka.AtCounter:
			counter = x.Counter
		case *eapaka.AtNonceS:
			nonceS = x.NonceS
		case *eapaka.AtNextReauthId:
			nextReauthID = x.Identity
		}
	}
	if counter != 1 || len(nonceS) != 16 || nextReauthID == "" || nextReauthID == reauthID {
		t.Fatalf("counter = %d, nonce = %x, next = %q", counter, nonceS, nextReauthID)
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
	if class := rfc2865.Class_Get(resp); len(class) == 0 || bytes.Equal(class, firstClass) {
		t.Errorf("Class = %q, want a new session", class)
	}
	if rfc2865.SessionTimeout_Get(resp) != 3600 {
		t.Errorf("Session-Timeout = %d", rfc2865.SessionTimeout_Get(resp))
	}
	if got := eapOf(t, resp); got.Identifier != req.Identifier {
		t.Errorf("EAP-Success Identifier = %d, want %d", got.Identifier, req.Identifier)
	}
	if n := len(env.fake.Requests()); n != 1 {
		t.Fatalf("source got %d requests, want 1 (no vector for the fast re-authentication)", n)
	}
	usageKey := usage.Key(usage.Day(time.Now()), itTenant, itIMSI)
	if env.mr.HGet(usageKey, usage.FieldAuthOK) != "1" || env.mr.HGet(usageKey, usage.FieldReauthOK) != "1" {
		t.Errorf("usage auth_ok = %q, reauth_ok = %q", env.mr.HGet(usageKey, usage.FieldAuthOK), env.mr.HGet(usageKey, usage.FieldReauthOK))
	}

	// 3. 仮名で始めると、AKA-Identity なしでフル認証（2 つ目のベクター）。鍵の導出は仮名の ID
	nai := nextPseudonym + itRealm
	pkt, state = challenge(t, env.exchange(t, nai, identityMessage(3, nai), nil))
	v2 := env.fake.Vectors()[1]
	k2 := eapaka.DeriveKeysAKA(nai, v2.CK, v2.IK)
	resp = env.exchange(t, nai, challengeResponse(t, pkt.Identifier, false, k2.K_aut, v2.XRES), state)
	checkAccept(t, env.lastReq, resp, k2.MSK)

	// 4. 加入者を止めると文脈が消える。再認証 ID は高速再認証にならず、仮名か永続 ID を求められる
	if _, _, err := env.subs.SetState(t.Context(), itIMSI, subscriber.StateInactive); err != nil {
		t.Fatal(err)
	}
	if env.mr.Exists(reauth.IndexKey) || env.mr.Exists(reauth.IMSIKey(itIMSI)) {
		t.Fatal("the context was left after the state change")
	}
	resp = env.exchange(t, nextReauthID, identityMessage(4, nextReauthID), nil)
	if got := eapOf(t, resp); resp.Code != radius.CodeAccessChallenge || got.Subtype != eapaka.SubtypeIdentity {
		t.Fatalf("response = %v subtype %d, want AKA-Identity request", resp.Code, got.Subtype)
	} else if _, ok := attr[*eapaka.AtFullauthIdReq](got); !ok {
		t.Fatal("AT_FULLAUTH_ID_REQ is missing")
	}
}

// 本物の UDP と Valkey（miniredis）で、読めない仮名 → 永続 ID の要求 → 端末が AKA-Client-Error で断る → 拒否、を通す。
// 断られたときのログに出すために、端末が出していた仮名を会話の状態に持っていることも確かめる。
func TestIntegration_PermanentIDRefused(t *testing.T) {
	ring, err := pseudonym.Parse(strings.NewReader("1=000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"))
	if err != nil {
		t.Fatal(err)
	}
	keys := &pseudonym.Holder{}
	keys.Store(ring)
	env := startAuthWith(t, func(cfg *config.Config) { cfg.IdentityIssue = config.IssueBoth }, keys)

	// ほかのサーバーが渡した仮名（形が違うので読めない）
	foreign := "2" + strings.Repeat("ab", 10) + itRealm
	resp := env.exchange(t, foreign, identityMessage(1, foreign), nil)
	if resp.Code != radius.CodeAccessChallenge {
		t.Fatalf("response = %v, want Access-Challenge", resp.Code)
	}
	req := eapOf(t, resp)
	if req.Subtype != eapaka.SubtypeIdentity {
		t.Fatalf("subtype = %d, want Identity", req.Subtype)
	}
	if _, ok := req.Attributes[0].(*eapaka.AtPermanentIdReq); !ok || len(req.Attributes) != 1 {
		t.Fatalf("attributes = %v, want AT_PERMANENT_ID_REQ only", req.Attributes)
	}
	state, err := rfc2865.State_Lookup(resp)
	if err != nil {
		t.Fatal(err)
	}
	if got := env.mr.HGet("eap:"+string(state), "asked_identity"); got != foreign {
		t.Fatalf("asked_identity = %q, want %q", got, foreign)
	}

	refusal := &eapaka.Packet{Code: eapaka.CodeResponse, Identifier: req.Identifier, Type: eapaka.TypeAKA,
		Subtype: eapaka.SubtypeClientError, Attributes: []eapaka.Attribute{&eapaka.AtClientErrorCode{Code: 0}}}
	msg, err := refusal.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	resp = env.exchange(t, foreign, msg, state)
	if resp.Code != radius.CodeAccessReject {
		t.Fatalf("response = %v, want Access-Reject", resp.Code)
	}
	if env.mr.Exists("eap:" + string(state)) {
		t.Fatal("the EAP context was not deleted")
	}
	if n := len(env.fake.Vectors()); n != 0 {
		t.Fatalf("the source was called %d times", n)
	}
}
