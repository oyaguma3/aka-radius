package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"time"

	"github.com/oyaguma3/aka-radius/internal/auth/config"
	"github.com/oyaguma3/aka-radius/internal/auth/eap"
	"github.com/oyaguma3/aka-radius/internal/auth/eap/aka"
	"github.com/oyaguma3/aka-radius/internal/auth/eap/akaprime"
	"github.com/oyaguma3/aka-radius/internal/auth/session"
	"github.com/oyaguma3/aka-radius/internal/auth/source"
	"github.com/oyaguma3/aka-radius/internal/cui"
	"github.com/oyaguma3/aka-radius/internal/logging"
	"github.com/oyaguma3/aka-radius/internal/pseudonym"
	"github.com/oyaguma3/aka-radius/internal/radiussrv"
	"github.com/oyaguma3/aka-radius/internal/reauth"
	"github.com/oyaguma3/aka-radius/internal/sessions"
	"github.com/oyaguma3/aka-radius/internal/subscriber"
	eapaka "github.com/oyaguma3/go-eapaka"
)

// SubscriberReader は加入者（状態・取得先・ルール）を読む。
type SubscriberReader interface {
	// Get は加入者を返す。いなければ subscriber.ErrNotFound、形が違えば subscriber.ErrInvalid を返す。
	Get(ctx context.Context, imsi string) (subscriber.Subscriber, error)
}

// StampTrust は、送信元の RADIUS クライアントの刻印を使ってよいか（trust_stamp の印）を引く（MVP の設計概要 §8.3）。
type StampTrust interface {
	TrustsStamp(ctx context.Context, ip string) (bool, error)
}

// SessionCreator はセッションを作り、IMSI とテナントの索引に足す（sessions.Store）。
type SessionCreator interface {
	Create(ctx context.Context, s sessions.Session, now time.Time) error
}

// UsageRecorder は利用の集計に認証の成功を足す（usage.Store。課金レコード §5.2）。
// フル認証の成功は AddAuthOK、高速再認証の成功は AddReauthOK（課金レコードの「認証の成功」には数えない）。
type UsageRecorder interface {
	AddAuthOK(ctx context.Context, now time.Time, tenantID int64, imsi string) error
	AddReauthOK(ctx context.Context, now time.Time, tenantID int64, imsi string) error
}

// ReauthStore は高速再認証の文脈を置き、取り出す（reauth.Store）。
type ReauthStore interface {
	Put(ctx context.Context, c reauth.Context, ttl time.Duration, now time.Time) error
	Take(ctx context.Context, id string) (reauth.Context, error)
}

// EngineImpl はeap.EAPProcessorの実装
type EngineImpl struct {
	vectorClient source.Fetcher
	ctxStore     session.ContextStore
	sessStore    SessionCreator
	usage        UsageRecorder
	subs         SubscriberReader
	trust        StampTrust
	cfg          *config.Config
	// pseudonyms は仮名の鍵（SetPseudonymKeys で渡す。なければ仮名を読まず、発行もしない）
	pseudonyms *pseudonym.Holder
	// reauth は高速再認証の文脈の保存先（SetReauthStore で渡す。なければ再認証 ID を渡さず、受けてもフル認証にする）
	reauth ReauthStore
	// cuiKeys は CUI の鍵（SetCUIKeys で渡す。なければ回転の CUI を返さない。固定の CUI は鍵なしで返す）
	cuiKeys *cui.Holder
	// now は現在時刻を返す（試験用）。
	now func() time.Time
	// random は AT_IV の乱数の出どころ（試験用）
	random io.Reader
}

// SetPseudonymKeys は仮名の鍵の入れ物を渡す（SIGHUP の読み直しで中身が差し替わる）。
func (e *EngineImpl) SetPseudonymKeys(h *pseudonym.Holder) { e.pseudonyms = h }

// SetReauthStore は高速再認証の文脈の保存先を渡す。
func (e *EngineImpl) SetReauthStore(s ReauthStore) { e.reauth = s }

// SetCUIKeys は CUI の鍵の入れ物を渡す（SIGHUP の読み直しで中身が差し替わる）。
func (e *EngineImpl) SetCUIKeys(h *cui.Holder) { e.cuiKeys = h }

// NewEngine は新しいEAPエンジンを生成する
func NewEngine(
	vc source.Fetcher,
	cs session.ContextStore,
	ss SessionCreator,
	us UsageRecorder,
	subs SubscriberReader,
	trust StampTrust,
	cfg *config.Config,
) *EngineImpl {
	return &EngineImpl{
		vectorClient: vc,
		ctxStore:     cs,
		sessStore:    ss,
		usage:        us,
		subs:         subs,
		trust:        trust,
		cfg:          cfg,
		now:          time.Now,
		random:       rand.Reader,
	}
}

// Process はEAP認証処理のエントリポイント
func (e *EngineImpl) Process(ctx context.Context, req *eap.Request) *eap.Result {
	if len(req.State) == 0 {
		// State無し → 初回Identity処理
		return e.handleIdentity(ctx, req)
	}

	// State有り → TraceID復元、EAPContext取得
	traceID := string(req.State)
	eapCtx, err := e.ctxStore.Get(ctx, traceID)
	if err != nil {
		slog.Warn("EAPコンテキスト取得失敗",
			"event_id", "EAP_CTX_NOT_FOUND",
			"trace_id", traceID,
			"error", err,
		)
		return e.buildReject(eap.GetEAPIdentifier(req.EAPMessage))
	}

	return e.handleSubsequent(ctx, req, traceID, eapCtx)
}

// handleIdentity は初回Identity受信を処理する。
// Identity は RADIUS の User-Name ではなく、EAP-Response/Identity の Type-Data（または AKA-Identity の AT_IDENTITY）から取る
// （MVP の設計概要 §8.1。決定事項 8）。
func (e *EngineImpl) handleIdentity(ctx context.Context, req *eap.Request) *eap.Result {
	var identifier uint8
	var rawIdentity string

	// EAPパケットのType判定（RFC 3748 Identity vs AKA/AKA'）
	if eap.GetEAPType(req.EAPMessage) == eap.EAPTypeIdentity {
		// RFC 3748 EAP-Response/Identity (Type=1)。go-eapakaではパースできないので、バイト列から読む
		identifier = eap.GetEAPIdentifier(req.EAPMessage)
		id, err := eap.IdentityFromResponse(req.EAPMessage)
		if err != nil {
			slog.Warn("Identity解析失敗",
				"event_id", "EAP_IDENTITY_INVALID",
				"trace_id", req.TraceID,
				"error", err,
			)
			return e.buildReject(identifier)
		}
		rawIdentity = id
		slog.Info("EAP-Response/Identity受信",
			"event_id", "EAP_IDENTITY_RECEIVED",
			"trace_id", req.TraceID,
		)
	} else {
		// EAP-AKA/AKA' (Type=23/50) パケットパース
		pkt, err := eap.ParseEAPPacket(req.EAPMessage)
		if err != nil {
			slog.Warn("EAPパケットパース失敗",
				"event_id", "EAP_PARSE_ERR",
				"trace_id", req.TraceID,
				"error", err,
			)
			return e.buildReject(eap.GetEAPIdentifier(req.EAPMessage))
		}

		// Subtype=Identity確認
		if pkt.Subtype != eapaka.SubtypeIdentity {
			slog.Warn("初回リクエストがIdentityではない",
				"event_id", "EAP_NOT_IDENTITY",
				"trace_id", req.TraceID,
				"subtype", pkt.Subtype,
			)
			return &eap.Result{Action: eap.ActionDrop}
		}
		identifier = pkt.Identifier
		id, ok := eap.IdentityFromAKA(pkt)
		if !ok {
			slog.Warn("AKA-IdentityにAT_IDENTITYがない",
				"event_id", "EAP_IDENTITY_INVALID",
				"trace_id", req.TraceID,
			)
			return e.buildReject(identifier)
		}
		rawIdentity = id
	}
	e.logIdentityMismatch(req, rawIdentity)

	// Identity解析
	identity, err := eap.ParseIdentity(rawIdentity)
	if err != nil {
		e.logIdentityError(req.TraceID, rawIdentity, err)
		return e.buildReject(identifier)
	}

	// フル認証誘導（仮名/再認証ID）
	return e.routeIdentity(ctx, req, identifier, identity, nil)
}

// routeIdentity は、受けた ID の種類で次の処理を決める（MVP の設計概要 §8.5）。
// eapCtx は、AKA-Identity で ID を求めた後の応答なら会話の状態、最初の要求なら nil。
//
//	永続 ID            → 判定とフル認証
//	仮名（読める）      → IMSI に戻して、判定とフル認証（鍵の導出には端末が送った仮名をそのまま使う）
//	仮名（読めない）    → 永続 ID を求める（AT_PERMANENT_ID_REQ）。すでに求めていたら拒否
//	再認証 ID          → 文脈があれば高速再認証（reauth.go）。なければ仮名か永続 ID を求める（AT_FULLAUTH_ID_REQ）。
//	                     その応答も再認証 ID なら永続 ID を求め、それでも永続 ID でなければ拒否
func (e *EngineImpl) routeIdentity(ctx context.Context, req *eap.Request, identifier uint8, identity *eap.ParsedIdentity, eapCtx *session.EAPContext) *eap.Result {
	asked := eapCtx != nil
	reject := func(msg string) *eap.Result {
		slog.Warn(msg,
			"event_id", "EAP_IDENTITY_INVALID",
			"trace_id", req.TraceID,
			"identity", e.maskUserName(identity.Raw),
			"identity_type", identity.Kind(),
		)
		_ = e.ctxStore.Delete(ctx, req.TraceID)
		return e.buildReject(identifier)
	}
	switch {
	case identity.IsPermanent():
		return e.handlePermanentIdentity(ctx, req, identifier, identity, asked)
	case identity.IsPseudonym():
		if e.openPseudonym(req.TraceID, identity) {
			return e.handlePermanentIdentity(ctx, req, identifier, identity, asked)
		}
		if asked && eapCtx.PermanentIDRequested {
			return reject("永続IDを求めたが仮名が返った")
		}
		return e.requestIdentity(ctx, req, identifier, identity, eap.RequestPermanentID, asked)
	default:
		switch {
		case !asked:
			// 文脈があって条件を満たせば高速再認証。そうでなければ仮名か永続 ID を求めてフル認証にする
			return e.startReauth(ctx, req, identifier, identity)
		case !eapCtx.PermanentIDRequested:
			// 仮名か永続 ID を求めたのに再認証 ID が返った（端末の作りによる）。永続 ID を求める
			return e.requestIdentity(ctx, req, identifier, identity, eap.RequestPermanentID, true)
		default:
			return reject("永続IDを求めたが再認証IDが返った")
		}
	}
}

// openPseudonym は仮名を IMSI に戻し、identity.IMSI に入れる。読めなければ理由をログに残して false を返す。
func (e *EngineImpl) openPseudonym(traceID string, identity *eap.ParsedIdentity) bool {
	reason := "no_keys"
	if keys := e.pseudonyms.Current(); keys != nil {
		opened, err := keys.Open(identity.User(), e.now(), e.cfg.PseudonymMaxAge)
		if err == nil {
			identity.IMSI = opened.IMSI
			slog.Info("仮名をIMSIに戻した",
				"event_id", "PSEUDONYM_ACCEPTED",
				"trace_id", traceID,
				"imsi", e.maskIMSI(opened.IMSI),
				"identity", e.maskUserName(identity.Raw),
				"key_indicator", opened.Indicator,
				"issued_at", opened.IssuedAt.UTC().Format(time.RFC3339),
			)
			return true
		}
		switch {
		case errors.Is(err, pseudonym.ErrExpired):
			// 鍵では戻せている。認証には使わず、誰の仮名だったかをログに残す
			identity.StaleIMSI = opened.IMSI
			slog.Info("仮名の期限が過ぎている（永続IDを求める）",
				"event_id", "PSEUDONYM_UNREADABLE",
				"trace_id", traceID,
				"reason", "expired",
				"identity", e.maskUserName(identity.Raw),
				"imsi", e.maskIMSI(opened.IMSI),
				"key_indicator", opened.Indicator,
				"issued_at", opened.IssuedAt.UTC().Format(time.RFC3339),
			)
			return false
		case errors.Is(err, pseudonym.ErrUnknownKey):
			reason = "unknown_key"
		case errors.Is(err, pseudonym.ErrInvalid):
			reason = "invalid"
		default:
			reason = "format"
		}
	}
	slog.Info("仮名を読めない（永続IDを求める）",
		"event_id", "PSEUDONYM_UNREADABLE",
		"trace_id", traceID,
		"reason", reason,
		"identity", e.maskUserName(identity.Raw),
	)
	return false
}

// logClientError は、端末の AKA-Client-Error をログに出す。
// requested は、その前に端末へ何を求めていたか（permanent_id は AT_PERMANENT_ID_REQ、fullauth_id は AT_FULLAUTH_ID_REQ、
// challenge はフル認証の Challenge、reauthentication は高速再認証）。permanent_id のときは、永続 ID を返さない設定の端末が、
// 読めない仮名のまま求めを断ったことを表す（MVP の設計概要 §8.5。端末は自分では戻らない）。
func (e *EngineImpl) logClientError(req *eap.Request, traceID string, eapCtx *session.EAPContext, pkt *eapaka.Packet) {
	requested := "challenge"
	switch {
	case eap.EAPState(eapCtx.Stage) == eap.StateWaitingIdentity && eapCtx.PermanentIDRequested:
		requested = "permanent_id"
	case eap.EAPState(eapCtx.Stage) == eap.StateWaitingIdentity:
		requested = "fullauth_id"
	case eap.EAPState(eapCtx.Stage) == eap.StateReauthSent:
		requested = "reauthentication"
	}
	imsi := eapCtx.IMSI
	if imsi == "" {
		imsi = eapCtx.AskedIMSI
	}
	attrs := []any{
		"event_id", "EAP_CLIENT_ERROR",
		"trace_id", traceID,
		"imsi", e.maskIMSI(imsi),
		"requested", requested,
		"nas_identifier", req.NASIdentifier,
	}
	if code, ok := eap.GetAttribute[*eapaka.AtClientErrorCode](pkt); ok {
		attrs = append(attrs, "error_code", code.Code)
	}
	if eapCtx.AskedIdentity != "" {
		attrs = append(attrs, "identity", e.maskUserName(eapCtx.AskedIdentity))
	}
	slog.Warn("Client-Error受信", attrs...)
}

// logIdentityMismatch は、EAP の Identity と RADIUS の User-Name が違うときにログに出す（判定には EAP の側を使う）。
func (e *EngineImpl) logIdentityMismatch(req *eap.Request, identity string) {
	if req.UserName == "" || req.UserName == identity {
		return
	}
	slog.Info("EAPのIdentityとUser-Nameが違う（EAPのIdentityを使う）",
		"event_id", "EAP_IDENTITY_MISMATCH",
		"trace_id", req.TraceID,
		"identity", e.maskUserName(identity),
		"user_name", e.maskUserName(req.UserName),
	)
}

// logIdentityError は Identity の解析の失敗をログに出す。
func (e *EngineImpl) logIdentityError(traceID, identity string, err error) {
	if errors.Is(err, eap.ErrEncryptedIdentity) {
		// 公開鍵で暗号化された永続 ID（IMSI Privacy Protection）。対応していないので拒否する。中身はログに出さない
		slog.Warn("暗号化された永続IDには対応していない",
			"event_id", "EAP_IDENTITY_ENCRYPTED",
			"trace_id", traceID,
			"length", len(identity),
		)
		return
	}
	if errors.Is(err, eap.ErrUnsupportedIdentity) {
		slog.Warn("非対応のIdentity種別",
			"event_id", "EAP_UNSUPPORTED_TYPE",
			"trace_id", traceID,
			"identity", e.maskUserName(identity),
		)
		return
	}
	slog.Warn("Identity解析失敗",
		"event_id", "EAP_IDENTITY_INVALID",
		"trace_id", traceID,
		"identity", e.maskUserName(identity),
		"error", err,
	)
}

// requestIdentity は、AKA-Identity で端末に ID を求める（want が求める種類）。
// ctxExists は、すでに 1 度 ID を求めていて、会話の状態があるかどうか。
func (e *EngineImpl) requestIdentity(ctx context.Context, req *eap.Request, identifier uint8, identity *eap.ParsedIdentity, want eap.IdentityRequest, ctxExists bool) *eap.Result {
	flag, eventID := "permanent_id_requested", "EAP_PERMANENT_ID_REQUESTED"
	if want == eap.RequestFullAuthID {
		flag, eventID = "fullauth_id_requested", "EAP_FULLAUTH_ID_REQUESTED"
	}
	var err error
	if ctxExists {
		err = e.ctxStore.Update(ctx, req.TraceID, map[string]any{
			"stage":          string(eap.StateWaitingIdentity),
			"eap_type":       identity.EAPType,
			flag:             true,
			"asked_identity": identity.Raw,
			"asked_imsi":     identity.StaleIMSI,
		})
	} else {
		err = e.ctxStore.Create(ctx, req.TraceID, &session.EAPContext{
			Stage:                string(eap.StateWaitingIdentity),
			EAPType:              identity.EAPType,
			PermanentIDRequested: want == eap.RequestPermanentID,
			FullAuthIDRequested:  want == eap.RequestFullAuthID,
			AskedIdentity:        identity.Raw,
			AskedIMSI:            identity.StaleIMSI,
			CUIRequested:         req.CUIRequested,
			OperatorName:         req.OperatorName,
		})
	}
	if err != nil {
		slog.Error("EAPコンテキスト保存失敗",
			"event_id", "EAP_CTX_CREATE_ERR",
			"trace_id", req.TraceID,
			"error", err,
		)
		return e.buildReject(identifier)
	}

	identityReq, err := eap.BuildAKAIdentityRequest(identifier+1, identity.EAPType, want)
	if err != nil {
		slog.Error("Identity Request構築失敗",
			"event_id", "EAP_BUILD_ERR",
			"trace_id", req.TraceID,
			"error", err,
		)
		_ = e.ctxStore.Delete(ctx, req.TraceID)
		return e.buildReject(identifier)
	}
	slog.Info("端末にIDを求める",
		"event_id", eventID,
		"trace_id", req.TraceID,
		"identity_type", identity.Kind(),
		"eap_type", identity.EAPType,
	)
	return &eap.Result{
		Action:     eap.ActionChallenge,
		EAPMessage: identityReq,
		State:      []byte(req.TraceID),
	}
}

// handlePermanentIdentity は永続IDを受けたときの処理を行う。
// ベクターを取る前に、加入者の有無・状態・刻印・ルールを確かめる（MVP の設計概要 §8.1。決定事項 4）。
// ctxExists は、EAPコンテキストが既にある（AKA-Identity で永続IDを求めた後）かどうか。
func (e *EngineImpl) handlePermanentIdentity(ctx context.Context, req *eap.Request, identifier uint8, identity *eap.ParsedIdentity, ctxExists bool) *eap.Result {
	maskedIMSI := e.maskIMSI(identity.IMSI)

	authz, ok := e.authorize(ctx, req, req.TraceID, identity.IMSI)
	if !ok {
		if ctxExists {
			_ = e.ctxStore.Delete(ctx, req.TraceID)
		}
		return e.buildReject(identifier)
	}

	// 状態遷移: IDENTITY_RECEIVED → WAITING_VECTOR
	if _, err := eap.ValidateTransition(eap.StateIdentityReceived, eap.EventVectorRequest); err != nil {
		slog.Error("状態遷移失敗",
			"event_id", "EAP_STATE_ERR",
			"trace_id", req.TraceID,
			"error", err,
		)
		return e.buildReject(identifier)
	}

	fields := map[string]any{
		"imsi":            identity.IMSI,
		"stage":           string(eap.StateIdentityReceived),
		"eap_type":        identity.EAPType,
		"identity":        identity.Raw,
		"source_id":       authz.sourceID,
		"tenant_id":       authz.tenantID,
		"rule_index":      authz.ruleIndex,
		"vlan_id":         authz.rule.VlanID,
		"session_timeout": authz.rule.SessionTimeout,
	}
	var err error
	if ctxExists {
		err = e.ctxStore.Update(ctx, req.TraceID, fields)
	} else {
		err = e.ctxStore.Create(ctx, req.TraceID, &session.EAPContext{
			IMSI:           identity.IMSI,
			Stage:          string(eap.StateIdentityReceived),
			EAPType:        identity.EAPType,
			Identity:       identity.Raw,
			SourceID:       authz.sourceID,
			TenantID:       authz.tenantID,
			RuleIndex:      authz.ruleIndex,
			VlanID:         authz.rule.VlanID,
			SessionTimeout: authz.rule.SessionTimeout,
			CUIRequested:   req.CUIRequested,
			OperatorName:   req.OperatorName,
		})
	}
	if err != nil {
		slog.Error("EAPコンテキスト保存失敗",
			"event_id", "EAP_CTX_CREATE_ERR",
			"trace_id", req.TraceID,
			"imsi", maskedIMSI,
			"error", err,
		)
		return e.buildReject(identifier)
	}

	// Vector取得 + Challenge構築
	return e.requestVectorAndBuildChallenge(ctx, identifier, identity, authz.sourceID, req.TraceID)
}

// authorization は、ベクターを取る前の判定の結果。
type authorization struct {
	sourceID  string
	tenantID  int64
	ruleIndex int
	rule      subscriber.Rule
}

// authorize は、加入者の有無・状態・刻印・認可ポリシーのルールを、この順に確かめる（MVP の設計概要 §8.1 の 3）。
// どれかに当たれば、理由をログに残して false を返す（呼び出し側はベクターを取らずに拒否する）。
func (e *EngineImpl) authorize(ctx context.Context, req *eap.Request, traceID, imsi string) (authorization, bool) {
	maskedIMSI := e.maskIMSI(imsi)
	sub, ok := e.loadActiveSubscriber(ctx, traceID, imsi, req.NASIdentifier)
	if !ok {
		return authorization{}, false
	}

	tenantID, ok := e.readStamp(ctx, req, traceID, maskedIMSI)
	if !ok {
		return authorization{}, false
	}

	ssid := subscriber.SSIDOf(req.CalledStation)
	idx, ok := subscriber.Match(sub.Rules, tenantID, req.NASIdentifier, ssid)
	if !ok {
		slog.Warn("ポリシー拒否（一致するルールがない）",
			"event_id", "AUTH_POLICY_DENIED",
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"tenant_id", tenantID,
			"nas_identifier", req.NASIdentifier,
			"ssid", ssid,
		)
		return authorization{}, false
	}
	return authorization{sourceID: sub.SourceID, tenantID: tenantID, ruleIndex: idx, rule: sub.Rules[idx]}, true
}

// loadActiveSubscriber は加入者を読み、active であることを確かめる。そうでなければ理由をログに残して false を返す。
func (e *EngineImpl) loadActiveSubscriber(ctx context.Context, traceID, imsi, nasID string) (subscriber.Subscriber, bool) {
	maskedIMSI := e.maskIMSI(imsi)
	sub, err := e.subs.Get(ctx, imsi)
	switch {
	case errors.Is(err, subscriber.ErrNotFound):
		slog.Warn("加入者が登録されていない",
			"event_id", "AUTH_SUBSCRIBER_NOT_FOUND",
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"nas_identifier", nasID,
		)
		return subscriber.Subscriber{}, false
	case errors.Is(err, subscriber.ErrInvalid):
		// 本PoC の形の sub: が残っているなど（移し替えはしない。段階 2-3 の G2）
		slog.Error("加入者のデータの形が違う",
			"event_id", "AUTH_SUBSCRIBER_INVALID",
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"error", err,
		)
		return subscriber.Subscriber{}, false
	case err != nil:
		slog.Error("加入者を読めない",
			"event_id", "AUTH_SUBSCRIBER_LOOKUP_ERR",
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"error", err,
		)
		return subscriber.Subscriber{}, false
	}
	switch sub.State {
	case subscriber.StateActive:
		return sub, true
	case subscriber.StateInactive:
		slog.Warn("加入者が inactive",
			"event_id", "AUTH_SUBSCRIBER_INACTIVE",
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"nas_identifier", nasID,
		)
	default:
		slog.Warn("加入者が terminated",
			"event_id", "AUTH_SUBSCRIBER_TERMINATED",
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"nas_identifier", nasID,
		)
	}
	return subscriber.Subscriber{}, false
}

// readStamp はテナントの刻印を読む（MVP の設計概要 §8.3）。
// 送信元の RADIUS クライアントに「刻印を信頼する」の印がなければ、刻印はないものとして扱う。
// ルールはどれもテナントを持つので、刻印がなければ拒否する。2 つ以上ある、10 進の 1 以上の数でない場合も拒否する。
func (e *EngineImpl) readStamp(ctx context.Context, req *eap.Request, traceID, maskedIMSI string) (int64, bool) {
	stamps := req.Stamps
	if len(stamps) > 0 {
		trusted, err := e.trust.TrustsStamp(ctx, req.SrcIP)
		if err != nil {
			slog.Error("RADIUSクライアントの刻印の信頼の印を読めない",
				"event_id", "AUTH_STAMP_LOOKUP_ERR",
				"trace_id", traceID,
				"src_ip", req.SrcIP,
				"error", err,
			)
			return 0, false
		}
		if !trusted {
			slog.Debug("刻印を信頼しない送信元なので刻印を使わない",
				"event_id", "AUTH_STAMP_UNTRUSTED",
				"trace_id", traceID,
				"src_ip", req.SrcIP,
			)
			stamps = nil
		}
	}
	switch len(stamps) {
	case 0:
		slog.Warn("刻印がない",
			"event_id", "AUTH_STAMP_MISSING",
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"src_ip", req.SrcIP,
			"nas_identifier", req.NASIdentifier,
		)
		return 0, false
	case 1:
	default:
		slog.Warn("刻印が2つ以上ある",
			"event_id", "AUTH_STAMP_MULTIPLE",
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"src_ip", req.SrcIP,
			"count", len(stamps),
		)
		return 0, false
	}
	tenantID, ok := radiussrv.ParseTenantStamp(stamps[0])
	if !ok {
		slog.Warn("刻印の値が10進の数でない",
			"event_id", "AUTH_STAMP_INVALID",
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"src_ip", req.SrcIP,
			"stamp", strconv.Quote(string(stamps[0])),
		)
		return 0, false
	}
	return tenantID, true
}

// requestVectorAndBuildChallenge はVector取得→鍵導出→Challenge構築を行う
func (e *EngineImpl) requestVectorAndBuildChallenge(
	ctx context.Context,
	identifier uint8,
	identity *eap.ParsedIdentity,
	sourceID string,
	traceID string,
) *eap.Result {
	maskedIMSI := e.maskIMSI(identity.IMSI)

	// 加入者の取得先から 1 つのベクターを取る（MVP の設計概要 §7.2）
	vecResp, err := e.vectorClient.Fetch(ctx, &source.Request{
		IMSI:     identity.IMSI,
		SourceID: sourceID,
		Method:   methodOf(identity.EAPType),
		ANID:     e.cfg.NetworkName,
		TraceID:  traceID,
	})
	if err != nil {
		e.logVectorError(err, traceID, maskedIMSI)
		_ = e.ctxStore.Delete(ctx, traceID)
		return e.buildReject(identifier)
	}

	// 鍵導出（EAP-AKA' では取得先が導出した CK'・IK' から MK 以降を導出する。契約 §6.4）
	keys := deriveKeys(identity, vecResp)
	nextIDs, nextReauthID := e.nextIdentities(traceID, identity, keys.kEncr)

	// EAPContext更新
	updates := map[string]any{
		"stage":     string(eap.StateChallengeSent),
		"rand":      hex.EncodeToString(vecResp.RAND),
		"autn":      hex.EncodeToString(vecResp.AUTN),
		"xres":      hex.EncodeToString(vecResp.XRES),
		"k_aut":     hex.EncodeToString(keys.kAut),
		"msk":       hex.EncodeToString(keys.msk),
		"source_id": vecResp.SourceID,
	}
	addReauthFields(updates, keys, nextReauthID)
	if err := e.ctxStore.Update(ctx, traceID, updates); err != nil {
		slog.Error("EAPコンテキスト更新失敗",
			"event_id", "EAP_CTX_UPDATE_ERR",
			"trace_id", traceID,
			"error", err,
		)
		return e.buildReject(identifier)
	}

	// Challenge構築
	challengeMsg, err := e.buildChallenge(identifier+1, identity, vecResp, keys.kAut, nextIDs)
	if err != nil {
		slog.Error("Challenge構築失敗",
			"event_id", "EAP_BUILD_ERR",
			"trace_id", traceID,
			"error", err,
		)
		return e.buildReject(identifier)
	}

	slog.Info("Challenge送信",
		"event_id", "EAP_CHALLENGE_SENT",
		"trace_id", traceID,
		"imsi", maskedIMSI,
		"eap_type", identity.EAPType,
		"source_id", vecResp.SourceID,
	)

	return &eap.Result{
		Action:     eap.ActionChallenge,
		EAPMessage: challengeMsg,
		State:      []byte(traceID),
		IMSI:       identity.IMSI,
	}
}

// keySet はフル認証で導出した鍵。reauthKey は高速再認証の MSK の導出に使う鍵（EAP-AKA は MK、EAP-AKA' は K_re）。
type keySet struct {
	kEncr, kAut, msk, reauthKey []byte
}

// deriveKeys はフル認証の鍵を導出する。Identity は鍵の導出に使う端末の Identity（RFC 4187 §7）。
func deriveKeys(identity *eap.ParsedIdentity, v *source.Vector) keySet {
	if identity.IsAKAPrime() {
		keys := eapaka.DeriveKeysAKAPrime(identity.Raw, v.CK, v.IK)
		return keySet{kEncr: keys.K_encr, kAut: keys.K_aut, msk: keys.MSK, reauthKey: keys.K_re}
	}
	keys := eapaka.DeriveKeysAKA(identity.Raw, v.CK, v.IK)
	return keySet{kEncr: keys.K_encr, kAut: keys.K_aut, msk: keys.MSK, reauthKey: keys.MK}
}

// buildChallenge は AKA-Challenge を作る。extra は AT_MAC の前に足す属性（次の ID）。
func (e *EngineImpl) buildChallenge(identifier uint8, identity *eap.ParsedIdentity, v *source.Vector, kAut []byte, extra []eapaka.Attribute) ([]byte, error) {
	if identity.IsAKAPrime() {
		return akaprime.BuildChallenge(identifier, v.RAND, v.AUTN, e.cfg.NetworkName, kAut, extra...)
	}
	return aka.BuildChallenge(identifier, v.RAND, v.AUTN, kAut, extra...)
}

// nextIdentities は、フル認証の Challenge で端末に渡す次の ID（設定 RADIUS_IDENTITY_ISSUE に従う）を作り、
// AT_IV と AT_ENCR_DATA（K_encr で暗号化した AT_NEXT_PSEUDONYM と AT_NEXT_REAUTH_ID）を返す。
// nextReauthID は渡した再認証 ID の @ より前（渡さなければ空）。認証が成功したら、この ID で文脈を置く。
// 渡さないときと作れなかったときは nil（認証は続ける）。
// 仮名には realm を付けない（端末が付ける）。再認証 ID には端末の ID の realm を付ける（端末はそのまま使う。RFC 4187 §4.1.1.7）。
// AT_IV は毎回新しい乱数にする（RFC 4187 §10.12）。
func (e *EngineImpl) nextIdentities(traceID string, identity *eap.ParsedIdentity, kEncr []byte) (attrs []eapaka.Attribute, nextReauthID string) {
	warn := func(eventID string, err error) {
		slog.Warn("次のIDを作れない（渡さずに続ける）",
			"event_id", eventID,
			"trace_id", traceID,
			"imsi", e.maskIMSI(identity.IMSI),
			"error", err,
		)
	}
	keys := e.pseudonyms.Current()
	var inner []eapaka.Attribute
	var nextPseudonym string
	if e.cfg.IdentityIssue.Pseudonym() {
		prefix := byte(pseudonym.PrefixAKA)
		if identity.IsAKAPrime() {
			prefix = pseudonym.PrefixAKAPrime
		}
		if keys == nil {
			warn("PSEUDONYM_ISSUE_ERR", pseudonym.ErrNoKeys)
		} else if next, err := keys.Issue(prefix, identity.IMSI, e.now()); err != nil {
			warn("PSEUDONYM_ISSUE_ERR", err)
		} else {
			nextPseudonym = next
			inner = append(inner, &eapaka.AtNextPseudonym{Pseudonym: next})
		}
	}
	if e.cfg.IdentityIssue.Reauth() {
		id, err := e.newReauthID(identity, keys)
		if err != nil {
			warn("REAUTH_ISSUE_ERR", err)
		} else {
			nextReauthID = id
			inner = append(inner, &eapaka.AtNextReauthId{Identity: identity.WithRealm(id)})
		}
	}
	if len(inner) == 0 {
		return nil, ""
	}
	iv := make([]byte, 16)
	if _, err := io.ReadFull(e.random, iv); err != nil {
		warn("PSEUDONYM_ISSUE_ERR", err)
		return nil, ""
	}
	encrypted, err := eapaka.EncryptAttributes(kEncr, iv, inner)
	if err != nil {
		warn("PSEUDONYM_ISSUE_ERR", err)
		return nil, ""
	}
	if nextPseudonym != "" {
		slog.Info("次の仮名を渡す",
			"event_id", "PSEUDONYM_ISSUED",
			"trace_id", traceID,
			"imsi", e.maskIMSI(identity.IMSI),
			"next_pseudonym", e.maskUserName(nextPseudonym),
			"key_indicator", keys.Issuing(),
		)
	}
	return []eapaka.Attribute{&eapaka.AtIv{IV: iv}, &eapaka.AtEncrData{EncryptedData: encrypted}}, nextReauthID
}

// handleSubsequent はState有りの後続リクエストを処理する
func (e *EngineImpl) handleSubsequent(ctx context.Context, req *eap.Request, traceID string, eapCtx *session.EAPContext) *eap.Result {
	// EAPパケットパース
	pkt, err := eap.ParseEAPPacket(req.EAPMessage)
	if err != nil {
		slog.Warn("EAPパケットパース失敗",
			"event_id", "EAP_PARSE_ERR",
			"trace_id", traceID,
			"error", err,
		)
		return e.buildReject(eap.GetEAPIdentifier(req.EAPMessage))
	}

	// Subtype分岐
	switch pkt.Subtype {
	case eapaka.SubtypeChallenge:
		return e.handleChallengeResponse(ctx, req, traceID, eapCtx, pkt)

	case eapaka.SubtypeSynchronizationFailure:
		return e.handleResync(ctx, traceID, eapCtx, pkt)

	case eapaka.SubtypeReauthentication:
		return e.handleReauthResponse(ctx, req, traceID, eapCtx, pkt)

	case eapaka.SubtypeAuthenticationReject:
		slog.Warn("Authentication-Reject受信",
			"event_id", "EAP_AUTH_REJECT",
			"trace_id", traceID,
			"imsi", e.maskIMSI(eapCtx.IMSI),
		)
		_ = e.ctxStore.Delete(ctx, traceID)
		return e.buildReject(pkt.Identifier)

	case eapaka.SubtypeClientError:
		e.logClientError(req, traceID, eapCtx, pkt)
		_ = e.ctxStore.Delete(ctx, traceID)
		return e.buildReject(pkt.Identifier)

	case eapaka.SubtypeIdentity:
		// WAITING_IDENTITY状態の場合のみ受け入れ
		if eap.EAPState(eapCtx.Stage) == eap.StateWaitingIdentity {
			return e.handleIdentityResponse(ctx, req, traceID, eapCtx, pkt)
		}
		slog.Warn("不正なタイミングでIdentity受信",
			"event_id", "EAP_UNEXPECTED_IDENTITY",
			"trace_id", traceID,
			"stage", eapCtx.Stage,
		)
		return e.buildReject(pkt.Identifier)

	default:
		slog.Warn("未知のSubtype",
			"event_id", "EAP_UNKNOWN_SUBTYPE",
			"trace_id", traceID,
			"subtype", pkt.Subtype,
		)
		return e.buildReject(pkt.Identifier)
	}
}

// handleIdentityResponse はWAITING_IDENTITY状態でIdentity応答（AT_IDENTITY）を処理する
func (e *EngineImpl) handleIdentityResponse(ctx context.Context, req *eap.Request, traceID string, eapCtx *session.EAPContext, pkt *eapaka.Packet) *eap.Result {
	rawIdentity, ok := eap.IdentityFromAKA(pkt)
	if !ok {
		slog.Warn("AKA-IdentityにAT_IDENTITYがない",
			"event_id", "EAP_IDENTITY_INVALID",
			"trace_id", traceID,
		)
		_ = e.ctxStore.Delete(ctx, traceID)
		return e.buildReject(pkt.Identifier)
	}
	e.logIdentityMismatch(req, rawIdentity)

	identity, err := eap.ParseIdentity(rawIdentity)
	if err != nil {
		e.logIdentityError(traceID, rawIdentity, err)
		_ = e.ctxStore.Delete(ctx, traceID)
		return e.buildReject(pkt.Identifier)
	}

	slog.Info("AKA-Identity受信",
		"event_id", "EAP_IDENTITY_RECEIVED",
		"trace_id", traceID,
		"identity", e.maskUserName(rawIdentity),
		"identity_type", identity.Kind(),
	)
	return e.routeIdentity(ctx, req, pkt.Identifier, identity, eapCtx)
}

// handleChallengeResponse はChallenge応答を検証して認証結果を返す
func (e *EngineImpl) handleChallengeResponse(ctx context.Context, req *eap.Request, traceID string, eapCtx *session.EAPContext, pkt *eapaka.Packet) *eap.Result {
	maskedIMSI := e.maskIMSI(eapCtx.IMSI)

	// 状態遷移検証
	if eap.EAPState(eapCtx.Stage) != eap.StateChallengeSent {
		slog.Warn("不正な状態でChallenge応答受信",
			"event_id", "EAP_STATE_ERR",
			"trace_id", traceID,
			"stage", eapCtx.Stage,
		)
		return e.buildReject(pkt.Identifier)
	}

	// Valkey保存値の復元
	kAut, err1 := hex.DecodeString(eapCtx.Kaut)
	xres, err2 := hex.DecodeString(eapCtx.XRES)
	mskBytes, err3 := hex.DecodeString(eapCtx.MSK)
	if err := errors.Join(err1, err2, err3); err != nil {
		slog.Error("EAPコンテキストの値の復元失敗",
			"event_id", "EAP_CTX_DECODE_ERR",
			"trace_id", traceID,
			"error", err,
		)
		return e.buildReject(pkt.Identifier)
	}

	// Challenge応答検証（AKA/AKA'分岐）
	var verifyErr error
	if eapCtx.EAPType == eapaka.TypeAKAPrime {
		verifyErr = akaprime.VerifyChallengeResponse(pkt, kAut, xres)
	} else {
		verifyErr = aka.VerifyChallengeResponse(pkt, kAut, xres)
	}

	if verifyErr != nil {
		var eventID string
		if errors.Is(verifyErr, eap.ErrMACInvalid) {
			eventID = "AUTH_MAC_INVALID"
		} else if errors.Is(verifyErr, eap.ErrRESMismatch) {
			eventID = "AUTH_RES_MISMATCH"
		} else {
			eventID = "AUTH_VERIFY_FAIL"
		}
		slog.Warn("Challenge応答検証失敗",
			"event_id", eventID,
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"error", verifyErr,
		)
		_ = e.ctxStore.Delete(ctx, traceID)
		return e.buildReject(pkt.Identifier)
	}

	return e.accept(ctx, req, traceID, eapCtx, pkt.Identifier, mskBytes, false)
}

// accept は、端末の応答を確かめた後の処理（フル認証と高速再認証で同じ）。
// 状態をもう一度確かめ、セッションを作り、利用の集計に足し、高速再認証の文脈を置いて、EAP-Success を返す。
func (e *EngineImpl) accept(ctx context.Context, req *eap.Request, traceID string, eapCtx *session.EAPContext, identifier uint8, msk []byte, isReauth bool) *eap.Result {
	maskedIMSI := e.maskIMSI(eapCtx.IMSI)

	// Accept の前に状態だけもう一度確かめる（判定から数秒の間に止めた場合のため。MVP の設計概要 §8.1 の 6）
	sub, ok := e.loadActiveSubscriber(ctx, traceID, eapCtx.IMSI, req.NASIdentifier)
	if !ok {
		_ = e.ctxStore.Delete(ctx, traceID)
		return e.buildReject(identifier)
	}

	// Chargeable-User-Identity（返す条件に合うときだけ。MVP の設計概要 §8.7）。高速再認証でも同じ決め方で返す
	now := e.now()
	operatorName := req.OperatorName
	if operatorName == "" {
		operatorName = eapCtx.OperatorName
	}
	cuiValue, cuiKind := e.chargeableUserIdentity(req, traceID, eapCtx, sub, operatorName, now)

	// セッション作成（IMSI とテナントの索引にも足す。MVP の設計概要 §10.1）。高速再認証でも新しいセッションを作る
	sessionID := session.GenerateSessionID()
	if err := e.sessStore.Create(ctx, sessions.Session{
		ID:            sessionID,
		IMSI:          eapCtx.IMSI,
		TenantID:      eapCtx.TenantID,
		NasIP:         req.SrcIP,
		NasIdentifier: req.NASIdentifier,
		CUI:           cuiValue,
		OperatorName:  operatorName,
	}, now); err != nil {
		slog.Error("セッション作成失敗",
			"event_id", "SESSION_CREATE_ERR",
			"trace_id", traceID,
			"error", err,
		)
		return e.buildReject(identifier)
	}

	// 利用の集計に成功を 1 足す（フル認証と高速再認証は別の項目）。書けなくても Accept は返す（段階 2-4 の J7）
	addUsage := e.usage.AddAuthOK
	if isReauth {
		addUsage = e.usage.AddReauthOK
	}
	if err := addUsage(ctx, now, eapCtx.TenantID, eapCtx.IMSI); err != nil {
		slog.Error("利用の集計に認証の成功を足せない",
			"event_id", "USAGE_WRITE_ERR",
			"trace_id", traceID,
			"error", err,
		)
	}

	// 次の高速再認証の文脈を置く（再認証 ID を渡したときだけ）。置けなくても Accept は返す（次はフル認証になる）
	e.storeReauthContext(ctx, traceID, eapCtx, now, isReauth)

	// EAPContext削除
	_ = e.ctxStore.Delete(ctx, traceID)

	// EAP-Success構築
	eapSuccess, _ := eap.BuildEAPSuccess(identifier)

	var vlanID string
	if eapCtx.VlanID > 0 {
		vlanID = strconv.Itoa(eapCtx.VlanID)
	}

	msg, eventID := "認証成功", "AUTH_SUCCESS"
	if isReauth {
		msg, eventID = "高速再認証成功", "REAUTH_SUCCESS"
	}
	attrs := []any{
		"event_id", eventID,
		"trace_id", traceID,
		"imsi", maskedIMSI,
		"tenant_id", eapCtx.TenantID,
		"rule_index", eapCtx.RuleIndex,
		"nas_identifier", req.NASIdentifier,
		"session_id", sessionID,
		// cui_kind は返した CUI の種類（rotate・fixed。返さなければ none）
		"cui_kind", cuiKind,
	}
	if cuiValue != "" {
		attrs = append(attrs, "cui", cuiValue)
	}
	if operatorName != "" {
		attrs = append(attrs, "operator_name", operatorName)
	}
	slog.Info(msg, attrs...)

	return &eap.Result{
		Action:         eap.ActionAccept,
		EAPMessage:     eapSuccess,
		IMSI:           eapCtx.IMSI,
		SessionID:      sessionID,
		MSK:            msk,
		VlanID:         vlanID,
		SessionTimeout: eapCtx.SessionTimeout,
		CUI:            cuiValue,
	}
}

// CUI の種類（ログの cui_kind）。
const (
	cuiKindNone   = "none"
	cuiKindRotate = "rotate"
	cuiKindFixed  = "fixed"
)

// chargeableUserIdentity は、Access-Accept に付ける Chargeable-User-Identity の値と種類を返す（付けないときは空と none）。
//
// 返す条件は設定（RADIUS_CUI）で決まる: off は返さない、requested は Access-Request に CUI が付いていたときだけ、always はいつも。
// 値は加入者の設定で決まる: fixed は決めた値をそのまま、rotate は鍵から作る値（範囲はテナントと Operator-Name の組）。
// 固定の値は、その加入者のルールに合ったテナントの AP からの認証に返す（認証が通るのはこの場合だけ）。
// 鍵がなければ回転の値は返さない（固定の値は返す）。CUI を返せなくても Accept は返す。
func (e *EngineImpl) chargeableUserIdentity(req *eap.Request, traceID string, eapCtx *session.EAPContext, sub subscriber.Subscriber, operatorName string, now time.Time) (value, kind string) {
	switch e.cfg.CUI {
	case config.CUIAlways:
	case config.CUIRequested:
		if !req.CUIRequested && !eapCtx.CUIRequested {
			return "", cuiKindNone
		}
	default:
		return "", cuiKindNone
	}
	if sub.CUI.Mode == subscriber.CUIFixed {
		return sub.CUI.Value, cuiKindFixed
	}
	keys := e.cuiKeys.Current()
	if keys == nil {
		// 鍵がないことは起動のときに WARN で出している。認証ごとには DEBUG にとどめる
		slog.Debug("CUI の鍵がないので回転の CUI を返さない",
			"event_id", "CUI_SKIPPED",
			"trace_id", traceID,
			"reason", "no_key",
		)
		return "", cuiKindNone
	}
	period := e.cfg.CUIPeriod
	if period == 0 {
		period = config.DefaultCUIPeriod
	}
	v, _, err := keys.Rotating(eapCtx.IMSI, cui.Scope{TenantID: eapCtx.TenantID, OperatorName: operatorName}, now, period)
	if err != nil {
		slog.Error("回転の CUI を作れない",
			"event_id", "CUI_ISSUE_ERR",
			"trace_id", traceID,
			"error", err,
		)
		return "", cuiKindNone
	}
	return v, cuiKindRotate
}

// handleResync は再同期失敗応答を処理する
func (e *EngineImpl) handleResync(ctx context.Context, traceID string, eapCtx *session.EAPContext, pkt *eapaka.Packet) *eap.Result {
	maskedIMSI := e.maskIMSI(eapCtx.IMSI)

	// 状態遷移検証
	if eap.EAPState(eapCtx.Stage) != eap.StateChallengeSent {
		slog.Warn("不正な状態で再同期応答受信",
			"event_id", "EAP_STATE_ERR",
			"trace_id", traceID,
			"stage", eapCtx.Stage,
		)
		return e.buildReject(pkt.Identifier)
	}

	// 再同期回数チェック
	if eapCtx.ResyncCount >= config.MaxResyncCount {
		slog.Warn("再同期上限超過",
			"event_id", "AUTH_RESYNC_LIMIT",
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"resync_count", eapCtx.ResyncCount,
		)
		_ = e.ctxStore.Delete(ctx, traceID)
		return e.buildReject(pkt.Identifier)
	}

	// AT_AUTS抽出
	atAuts, found := eap.GetAttribute[*eapaka.AtAuts](pkt)
	if !found {
		slog.Warn("AT_AUTSが見つからない",
			"event_id", "EAP_PARSE_ERR",
			"trace_id", traceID,
			"imsi", maskedIMSI,
		)
		return e.buildReject(pkt.Identifier)
	}

	// 直前の Challenge の RAND と AUTS で、同じ取得先から取り直す（契約 §8）
	prevRAND, err := hex.DecodeString(eapCtx.RAND)
	if err != nil || len(prevRAND) != 16 {
		slog.Error("EAPコンテキストのRANDが不正",
			"event_id", "EAP_CTX_INVALID",
			"trace_id", traceID,
			"imsi", maskedIMSI,
		)
		return e.buildReject(pkt.Identifier)
	}
	vecResp, err := e.vectorClient.Fetch(ctx, &source.Request{
		IMSI:     eapCtx.IMSI,
		SourceID: eapCtx.SourceID,
		Method:   methodOf(eapCtx.EAPType),
		ANID:     e.cfg.NetworkName,
		Resync:   &source.Resync{RAND: prevRAND, AUTS: atAuts.Auts},
		TraceID:  traceID,
	})
	if err != nil {
		e.logVectorError(err, traceID, maskedIMSI)
		_ = e.ctxStore.Delete(ctx, traceID)
		return e.buildReject(pkt.Identifier)
	}

	// Identity情報復元（鍵導出には、判定のときに保存した端末の Identity を使う。永続 ID・仮名・再認証 ID のどれでもよい。
	// 次の再認証 ID に付ける realm もここから取る）
	identity, err := eap.ParseIdentity(eapCtx.Identity)
	if err != nil {
		slog.Error("EAPコンテキストのIdentityが不正",
			"event_id", "EAP_CTX_INVALID",
			"trace_id", traceID,
			"imsi", maskedIMSI,
		)
		_ = e.ctxStore.Delete(ctx, traceID)
		return e.buildReject(pkt.Identifier)
	}
	identity.IMSI = eapCtx.IMSI

	// 新しい鍵導出
	keys := deriveKeys(identity, vecResp)
	nextIDs, nextReauthID := e.nextIdentities(traceID, identity, keys.kEncr)

	// EAPContext更新（新RAND/AUTN/XRES/Kaut/MSK + resync_count++）
	updates := map[string]any{
		"stage":        string(eap.StateChallengeSent),
		"rand":         hex.EncodeToString(vecResp.RAND),
		"autn":         hex.EncodeToString(vecResp.AUTN),
		"xres":         hex.EncodeToString(vecResp.XRES),
		"k_aut":        hex.EncodeToString(keys.kAut),
		"msk":          hex.EncodeToString(keys.msk),
		"source_id":    vecResp.SourceID,
		"resync_count": eapCtx.ResyncCount + 1,
	}
	addReauthFields(updates, keys, nextReauthID)
	if err := e.ctxStore.Update(ctx, traceID, updates); err != nil {
		slog.Error("EAPコンテキスト更新失敗（再同期）",
			"event_id", "EAP_CTX_UPDATE_ERR",
			"trace_id", traceID,
			"error", err,
		)
		return e.buildReject(pkt.Identifier)
	}

	// 新Challenge構築
	challengeMsg, err := e.buildChallenge(pkt.Identifier+1, identity, vecResp, keys.kAut, nextIDs)
	if err != nil {
		slog.Error("Challenge構築失敗（再同期）",
			"event_id", "EAP_BUILD_ERR",
			"trace_id", traceID,
			"error", err,
		)
		return e.buildReject(pkt.Identifier)
	}

	slog.Info("再同期Challenge送信",
		"event_id", "EAP_RESYNC_CHALLENGE",
		"trace_id", traceID,
		"imsi", maskedIMSI,
		"resync_count", eapCtx.ResyncCount+1,
		"source_id", vecResp.SourceID,
	)

	return &eap.Result{
		Action:     eap.ActionChallenge,
		EAPMessage: challengeMsg,
		State:      []byte(traceID),
		IMSI:       eapCtx.IMSI,
	}
}

// methodOf は EAP の Type から取得先に要求する認証の方式を返す。
func methodOf(eapType uint8) source.Method {
	if eapType == eapaka.TypeAKAPrime {
		return source.MethodAKAPrime
	}
	return source.MethodAKA
}

// logVectorError は認証ベクターの取得の誤りをログに記録する（契約 §9.3、MVP の設計概要 §13）。
// どの誤りでも、その認証は EAP-Failure の Access-Reject で拒否する。
func (e *EngineImpl) logVectorError(err error, traceID, maskedIMSI string) {
	se, ok := errors.AsType[*source.Error](err)
	if !ok {
		slog.Error("認証ベクターの取得の不明な誤り",
			"event_id", "VECTOR_UNKNOWN_ERR",
			"trace_id", traceID,
			"imsi", maskedIMSI,
			"error", err,
		)
		return
	}
	attrs := []any{
		"trace_id", traceID,
		"imsi", maskedIMSI,
		"source_id", se.SourceID,
	}
	if se.Status != 0 {
		attrs = append(attrs, "http_status", se.Status)
	}
	if se.Cause != "" {
		attrs = append(attrs, "cause", se.Cause)
	}
	if se.Reason != "" {
		attrs = append(attrs, "reason", se.Reason)
	}
	if se.LatencyMs != 0 {
		attrs = append(attrs, "latency_ms", se.LatencyMs)
	}
	if se.Err != nil {
		attrs = append(attrs, "error", se.Err.Error())
	}
	switch se.Kind {
	case source.KindRejected:
		// 403 は加入者による一般的な拒否。400・501 は設定の食い違い（許していない anId など）なので目立たせる
		if se.Status == 403 {
			slog.Warn("取得先が拒否した", append([]any{"event_id", "VECTOR_REJECTED"}, attrs...)...)
		} else {
			slog.Error("取得先が拒否した（設定の食い違い）", append([]any{"event_id", "VECTOR_REJECTED"}, attrs...)...)
		}
	case source.KindTemporary:
		slog.Error("取得先の一時的な誤り", append([]any{"event_id", "VECTOR_TEMPORARY_ERR"}, attrs...)...)
	case source.KindContractViolation:
		slog.Error("取得先の応答が契約に合わない", append([]any{"event_id", "VECTOR_CONTRACT_VIOLATION"}, attrs...)...)
	case source.KindCircuitOpen:
		slog.Error("取得先の遮断器が開いている", append([]any{"event_id", "VECTOR_CIRCUIT_OPEN"}, attrs...)...)
	case source.KindSourceUnknown:
		slog.Warn("加入者の取得先が決まらない", append([]any{"event_id", "VECTOR_SOURCE_UNKNOWN"}, attrs...)...)
	case source.KindLookupFailed:
		slog.Error("加入者の取得先を読めない", append([]any{"event_id", "VECTOR_SOURCE_LOOKUP_ERR"}, attrs...)...)
	default:
		slog.Error("認証ベクターの取得の不明な誤り", append([]any{"event_id", "VECTOR_UNKNOWN_ERR"}, attrs...)...)
	}
}

// buildReject はEAP-Failure付きReject結果を生成する
func (e *EngineImpl) buildReject(identifier uint8) *eap.Result {
	eapFailure, _ := eap.BuildEAPFailure(identifier)
	return &eap.Result{
		Action:     eap.ActionReject,
		EAPMessage: eapFailure,
	}
}

// maskIMSI はIMSIマスキングのラッパー
func (e *EngineImpl) maskIMSI(imsi string) string {
	return logging.MaskIMSI(imsi, e.cfg.LogMaskIMSI)
}

// maskUserName はIdentity（User-Name の形）内のIMSIをマスキングする
func (e *EngineImpl) maskUserName(userName string) string {
	return logging.MaskUserName(userName, e.cfg.LogMaskIMSI)
}
