package engine

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/oyaguma3/aka-radius/internal/auth/eap"
	"github.com/oyaguma3/aka-radius/internal/auth/session"
	"github.com/oyaguma3/aka-radius/internal/pseudonym"
	"github.com/oyaguma3/aka-radius/internal/reauth"
	eapaka "github.com/oyaguma3/go-eapaka"
)

// 高速再認証（RFC 4187 §5、EAP-AKA' は RFC 9048 §3.3。MVP の設計概要 §8.6）。
//
//	端末: 再認証 ID
//	→ サーバー: 文脈を取り出す（1 回で使い切り）。加入者の状態・刻印・ルールを確かめる
//	→ サーバー: AKA-Reauthentication（AT_IV、AT_ENCR_DATA{AT_COUNTER、AT_NONCE_S、AT_NEXT_REAUTH_ID}、AT_MAC）
//	→ 端末:     AKA-Reauthentication（AT_IV、AT_ENCR_DATA{AT_COUNTER}、AT_MAC。MAC は NONCE_S を足して計算する）
//	→ サーバー: 新しい MSK を導出し、新しいセッションを作り、次の再認証 ID で文脈を置いて Accept
//
// ベクターは取らない。文脈がない・条件が変わったときは、AT_FULLAUTH_ID_REQ で仮名か永続 ID を求めてフル認証にする。

// newReauthID は次の再認証 ID（@ より前）を作る。文脈の鍵を包む鍵（鍵のファイル）と保存先がなければ作らない。
func (e *EngineImpl) newReauthID(identity *eap.ParsedIdentity, keys *pseudonym.Keyring) (string, error) {
	if e.reauth == nil {
		return "", errors.New("no reauth store")
	}
	if keys == nil {
		return "", pseudonym.ErrNoKeys
	}
	prefix := byte(reauth.PrefixAKA)
	if identity.IsAKAPrime() {
		prefix = reauth.PrefixAKAPrime
	}
	return reauth.NewID(prefix, e.random)
}

// addReauthFields は、会話の状態に、端末に渡した次の再認証 ID と、文脈に置く鍵を足す。渡していなければ空にする。
func addReauthFields(updates map[string]any, keys keySet, nextReauthID string) {
	updates["next_reauth_id"] = nextReauthID
	if nextReauthID == "" {
		updates["k_encr"], updates["reauth_key"] = "", ""
		return
	}
	updates["k_encr"] = hex.EncodeToString(keys.kEncr)
	updates["reauth_key"] = hex.EncodeToString(keys.reauthKey)
}

// storeReauthContext は、成功した認証で端末に渡した再認証 ID の文脈を置く。置けなくても続ける（次はフル認証になる）。
func (e *EngineImpl) storeReauthContext(ctx context.Context, traceID string, eapCtx *session.EAPContext, now time.Time, isReauth bool) {
	if eapCtx.NextReauthID == "" || e.reauth == nil {
		return
	}
	reauthKey, err1 := hex.DecodeString(eapCtx.ReauthKey)
	kEncr, err2 := hex.DecodeString(eapCtx.KEncr)
	kAut, err3 := hex.DecodeString(eapCtx.Kaut)
	c := reauth.Context{
		ID: eapCtx.NextReauthID, IMSI: eapCtx.IMSI, EAPType: eapCtx.EAPType,
		ReauthKey: reauthKey, KEncr: kEncr, KAut: kAut,
		Counter: 1, TenantID: eapCtx.TenantID, RuleIndex: eapCtx.RuleIndex, FullAuthAt: now,
	}
	if isReauth {
		c.Counter = uint16(eapCtx.Counter + 1)
		c.Count = eapCtx.ReauthCount + 1
		c.FullAuthAt = time.Unix(eapCtx.FullAuthAt, 0)
	}
	ttl := c.FullAuthAt.Add(e.cfg.ReauthMaxAge).Sub(now)
	if ttl < time.Second {
		// 期限まで残りがない。文脈を置かない（端末が持つ再認証 ID は、次に使うとフル認証になる）
		return
	}
	err := errors.Join(err1, err2, err3)
	if err == nil {
		err = e.reauth.Put(ctx, c, ttl, now)
	}
	if err != nil {
		slog.Warn("高速再認証の文脈を置けない（次はフル認証になる）",
			"event_id", "REAUTH_STORE_ERR",
			"trace_id", traceID,
			"imsi", e.maskIMSI(eapCtx.IMSI),
			"error", err,
		)
		return
	}
	slog.Info("次の再認証IDを渡した",
		"event_id", "REAUTH_ISSUED",
		"trace_id", traceID,
		"imsi", e.maskIMSI(eapCtx.IMSI),
		"next_reauth_id", e.maskUserName(c.ID),
		"counter", c.Counter,
		"reauth_count", c.Count,
	)
}

// startReauth は、再認証 ID で始まった認証を、高速再認証かフル認証に振り分ける。
func (e *EngineImpl) startReauth(ctx context.Context, req *eap.Request, identifier uint8, identity *eap.ParsedIdentity) *eap.Result {
	traceID := req.TraceID
	fallback := func(reason string, imsi string) *eap.Result {
		slog.Info("高速再認証をせず、フル認証にする",
			"event_id", "REAUTH_FALLBACK",
			"trace_id", traceID,
			"reason", reason,
			"imsi", e.maskIMSI(imsi),
			"identity", e.maskUserName(identity.Raw),
		)
		return e.requestIdentity(ctx, req, identifier, identity, eap.RequestFullAuthID, false)
	}
	if e.reauth == nil || !e.cfg.IdentityIssue.Reauth() {
		return fallback("disabled", "")
	}
	rc, err := e.reauth.Take(ctx, identity.User())
	switch {
	case errors.Is(err, reauth.ErrNotFound):
		return fallback("no_context", "")
	case errors.Is(err, reauth.ErrUnreadable):
		return fallback("unreadable", "")
	case err != nil:
		slog.Error("高速再認証の文脈を読めない",
			"event_id", "REAUTH_STORE_ERR",
			"trace_id", traceID,
			"error", err,
		)
		return fallback("store_error", "")
	}
	now := e.now()
	switch {
	case rc.EAPType != identity.EAPType:
		return fallback("method", rc.IMSI)
	case rc.Count >= e.cfg.ReauthMaxCount:
		return fallback("max_count", rc.IMSI)
	case now.Sub(rc.FullAuthAt) > e.cfg.ReauthMaxAge:
		return fallback("expired", rc.IMSI)
	}

	// フル認証と同じ確かめ（加入者の有無・状態・刻印・ルール）。通らなければ拒否する
	authz, ok := e.authorize(ctx, req, traceID, rc.IMSI)
	if !ok {
		return e.buildReject(identifier)
	}
	// フル認証のときと違うテナント（別のテナントのエッジ）・違うルールなら、フル認証で判定し直す
	switch {
	case authz.tenantID != rc.TenantID:
		return fallback("tenant_changed", rc.IMSI)
	case authz.ruleIndex != rc.RuleIndex:
		return fallback("rule_changed", rc.IMSI)
	}

	// 要求の組み立て。AT_NONCE_S と AT_IV は毎回新しい乱数（RFC 4187 §10.12・§10.18）
	random := make([]byte, 32)
	if _, err := io.ReadFull(e.random, random); err != nil {
		return fallback("random", rc.IMSI)
	}
	nonceS, iv := random[:16], random[16:]
	inner := []eapaka.Attribute{&eapaka.AtCounter{Counter: rc.Counter}, &eapaka.AtNonceS{NonceS: nonceS}}
	var nextID string
	if rc.Count+1 < e.cfg.ReauthMaxCount {
		// 上限に達する回には次の再認証 ID を渡さない（その次はフル認証）
		if nextID, err = e.newReauthID(identity, e.pseudonyms.Current()); err == nil {
			inner = append(inner, &eapaka.AtNextReauthId{Identity: identity.WithRealm(nextID)})
		} else {
			// 次の再認証 ID を渡さずに続ける（この再認証は通す。その次はフル認証になる）
			slog.Warn("次のIDを作れない（渡さずに続ける）",
				"event_id", "REAUTH_ISSUE_ERR",
				"trace_id", traceID,
				"imsi", e.maskIMSI(rc.IMSI),
				"error", err,
			)
		}
	}
	encrypted, err := eapaka.EncryptAttributes(rc.KEncr, iv, inner)
	if err != nil {
		return fallback("build", rc.IMSI)
	}
	pkt := &eapaka.Packet{
		Code:       eapaka.CodeRequest,
		Identifier: identifier + 1,
		Type:       identity.EAPType,
		Subtype:    eapaka.SubtypeReauthentication,
		Attributes: []eapaka.Attribute{
			&eapaka.AtIv{IV: iv},
			&eapaka.AtEncrData{EncryptedData: encrypted},
			&eapaka.AtMac{MAC: make([]byte, 16)},
		},
	}
	if err := pkt.CalculateAndSetMac(rc.KAut); err != nil {
		return fallback("build", rc.IMSI)
	}
	msg, err := pkt.Marshal()
	if err != nil {
		return fallback("build", rc.IMSI)
	}

	if err := e.ctxStore.Create(ctx, traceID, &session.EAPContext{
		IMSI:           rc.IMSI,
		Stage:          string(eap.StateReauthSent),
		EAPType:        identity.EAPType,
		Identity:       identity.Raw,
		SourceID:       authz.sourceID,
		TenantID:       authz.tenantID,
		RuleIndex:      authz.ruleIndex,
		VlanID:         authz.rule.VlanID,
		SessionTimeout: authz.rule.SessionTimeout,
		Kaut:           hex.EncodeToString(rc.KAut),
		KEncr:          hex.EncodeToString(rc.KEncr),
		ReauthKey:      hex.EncodeToString(rc.ReauthKey),
		NextReauthID:   nextID,
		Counter:        int(rc.Counter),
		NonceS:         hex.EncodeToString(nonceS),
		ReauthCount:    rc.Count,
		FullAuthAt:     rc.FullAuthAt.Unix(),
		CUIRequested:   req.CUIRequested,
		OperatorName:   req.OperatorName,
	}); err != nil {
		slog.Error("EAPコンテキスト保存失敗",
			"event_id", "EAP_CTX_CREATE_ERR",
			"trace_id", traceID,
			"imsi", e.maskIMSI(rc.IMSI),
			"error", err,
		)
		return e.buildReject(identifier)
	}
	slog.Info("高速再認証の要求を送信",
		"event_id", "REAUTH_STARTED",
		"trace_id", traceID,
		"imsi", e.maskIMSI(rc.IMSI),
		"eap_type", identity.EAPType,
		"identity", e.maskUserName(identity.Raw),
		"counter", rc.Counter,
		"reauth_count", rc.Count,
	)
	return &eap.Result{
		Action:     eap.ActionChallenge,
		EAPMessage: msg,
		State:      []byte(traceID),
		IMSI:       rc.IMSI,
	}
}

// handleReauthResponse は EAP-Response/AKA-Reauthentication を確かめる。
func (e *EngineImpl) handleReauthResponse(ctx context.Context, req *eap.Request, traceID string, eapCtx *session.EAPContext, pkt *eapaka.Packet) *eap.Result {
	maskedIMSI := e.maskIMSI(eapCtx.IMSI)
	fail := func(reason string) *eap.Result {
		slog.Warn("高速再認証の応答の検証失敗",
			"event_id", "REAUTH_FAILED",
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"reason", reason,
		)
		_ = e.ctxStore.Delete(ctx, traceID)
		return e.buildReject(pkt.Identifier)
	}
	if eap.EAPState(eapCtx.Stage) != eap.StateReauthSent {
		slog.Warn("不正な状態でReauthentication応答受信",
			"event_id", "EAP_STATE_ERR",
			"trace_id", traceID,
			"stage", eapCtx.Stage,
		)
		return e.buildReject(pkt.Identifier)
	}
	kAut, err1 := hex.DecodeString(eapCtx.Kaut)
	kEncr, err2 := hex.DecodeString(eapCtx.KEncr)
	reauthKey, err3 := hex.DecodeString(eapCtx.ReauthKey)
	nonceS, err4 := hex.DecodeString(eapCtx.NonceS)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return fail("context")
	}

	// AT_MAC は、パケットに NONCE_S を足して計算する（RFC 4187 §10.15）
	if ok, err := pkt.VerifyMacWithExtra(kAut, nonceS); err != nil || !ok {
		return fail("mac")
	}
	atIV, okIV := eap.GetAttribute[*eapaka.AtIv](pkt)
	atEncr, okEncr := eap.GetAttribute[*eapaka.AtEncrData](pkt)
	if !okIV || !okEncr {
		return fail("no_encr_data")
	}
	inner, err := eapaka.DecryptAttributes(kEncr, atIV.IV, atEncr.EncryptedData)
	if err != nil {
		return fail("decrypt")
	}
	counter, tooSmall := -1, false
	for _, a := range inner {
		switch v := a.(type) {
		case *eapaka.AtCounter:
			counter = int(v.Counter)
		case *eapaka.AtCounterTooSmall:
			tooSmall = true
		}
	}
	if counter != eapCtx.Counter {
		return fail("counter")
	}

	if tooSmall {
		// 端末が、カウンターが小さすぎる（前に使った値以下）と答えた。同じ会話でフル認証にする（RFC 4187 §5.5）。
		// 鍵の導出に使う Identity は、この会話で端末が送った ID（再認証 ID）のまま
		slog.Info("高速再認証をせず、フル認証にする",
			"event_id", "REAUTH_FALLBACK",
			"trace_id", traceID,
			"reason", "counter_too_small",
			"imsi", maskedIMSI,
		)
		identity, err := eap.ParseIdentity(eapCtx.Identity)
		if err != nil {
			return fail("context")
		}
		identity.IMSI = eapCtx.IMSI
		return e.requestVectorAndBuildChallenge(ctx, pkt.Identifier, identity, eapCtx.SourceID, traceID)
	}

	var keys eapaka.ReauthKeys
	if eapCtx.EAPType == eapaka.TypeAKAPrime {
		keys, err = eapaka.DeriveReauthKeysAKAPrime(eapCtx.Identity, uint16(counter), nonceS, reauthKey)
	} else {
		keys, err = eapaka.DeriveReauthKeysAKA(eapCtx.Identity, uint16(counter), nonceS, reauthKey)
	}
	if err != nil {
		return fail("derive")
	}
	return e.accept(ctx, req, traceID, eapCtx, pkt.Identifier, keys.MSK, true)
}
