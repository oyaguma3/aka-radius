package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/oyaguma3/aka-radius/internal/cui"
	"github.com/oyaguma3/aka-radius/internal/radiussrv"
	"github.com/oyaguma3/aka-radius/internal/subscriber"
)

// ---- Chargeable-User-Identity から加入者を引く（MVP の設計概要 §8.7） ----

// maxCUILookup は、固定の値から引くときに返す加入者の数の上限。
const maxCUILookup = 100

type cuiLookupItemJSON struct {
	IMSI string `json:"imsi"`
	// 以下は回転の値のとき。PeriodStart・PeriodEnd は、その値を返していた期間（始まり以上、終わりより前）
	PeriodStart *time.Time `json:"periodStart,omitzero"`
	PeriodEnd   *time.Time `json:"periodEnd,omitzero"`
	// TenantID は、その値を作った範囲のテナント（加入者のルールのテナントと、要求の operatorName の組で確かめられたとき）
	TenantID int64 `json:"tenantId,omitzero"`
	// ScopeMatched は、範囲（テナントと Operator-Name の組）を確かめられたか。
	// false は、Operator-Name が違う（付いていたのに指定していない、など）か、加入者のルールのテナントが変わったか、加入者がもういない
	ScopeMatched *bool `json:"scopeMatched,omitzero"`
	// SubscriberFound は、その IMSI の加入者が今いるか（削除した加入者の値も戻せる）
	SubscriberFound *bool `json:"subscriberFound,omitzero"`
}

type cuiLookupJSON struct {
	// Kind は値の種類（rotate・fixed）。形で見分ける（回転の値は ~ で始まる 23 文字）
	Kind string `json:"kind"`
	// KeysLoaded は、回転の値を戻す鍵を管理API が読んでいるか（回転の値のときだけ返す。false なら戻せない）
	KeysLoaded *bool               `json:"keysLoaded,omitzero"`
	Items      []cuiLookupItemJSON `json:"items"`
	// Total は当たった加入者の数（固定の値で 100 を超えるときは、items より多い）
	Total int64 `json:"total"`
}

// lookupCUI は、Chargeable-User-Identity の値から加入者を引く。
//
// 回転の値は鍵で戻す（過去の期間の値も、鍵がある限り戻せる）。固定の値は索引から引く（今その値を持つ加入者）。
// テナントでは絞らない（どのテナントの加入者かは、台帳を持つ aka-ossbss が確かめる）。
// 当たらなければ items は空（200）。値の形が違えば 400。読み出しなので監査ログには残さない（呼び出した側が残す）。
func (h *Handler) lookupCUI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	value, operatorName := q.Get("cui"), q.Get("operatorName")
	if operatorName != "" && radiussrv.CleanOperatorName([]byte(operatorName)) == "" {
		badParams(causeInvalidQueryParam, invalidParam{"operatorName", "must be 1 to 253 printable ASCII characters without spaces"}).write(w)
		return
	}
	switch {
	case cui.IsRotatingForm(value):
		h.lookupRotatingCUI(w, r, value, operatorName)
	case cui.ValidFixed(value):
		imsis, total, err := h.Subs.FixedCUI(r.Context(), value, maxCUILookup)
		if err != nil {
			h.internalError(w, r, err)
			return
		}
		out := cuiLookupJSON{Kind: string(subscriber.CUIFixed), Items: make([]cuiLookupItemJSON, len(imsis)), Total: total}
		for i, imsi := range imsis {
			out.Items[i] = cuiLookupItemJSON{IMSI: imsi}
		}
		writeJSON(w, http.StatusOK, out)
	default:
		badParams(causeInvalidQueryParam, invalidParam{"cui", "is required as a rotating value (23 characters starting with ~) or a fixed value (1 to 64 characters of A-Z, a-z, 0-9 and . _ - @)"}).write(w)
	}
}

func (h *Handler) lookupRotatingCUI(w http.ResponseWriter, r *http.Request, value, operatorName string) {
	keys := h.CUIKeys.Current()
	loaded := keys != nil
	out := cuiLookupJSON{Kind: string(subscriber.CUIRotate), KeysLoaded: &loaded, Items: []cuiLookupItemJSON{}}
	if !loaded {
		writeJSON(w, http.StatusOK, out)
		return
	}
	now := time.Now()
	if h.Now != nil {
		now = h.Now()
	}
	d, err := keys.Decode(value, now)
	if err != nil {
		// 戻せない値（でたらめな値、捨てた鍵の値）は「当たらない」と同じに返す
		writeJSON(w, http.StatusOK, out)
		return
	}
	start, end := d.Period.Start, d.Period.End()
	item := cuiLookupItemJSON{IMSI: d.IMSI, PeriodStart: &start, PeriodEnd: &end}
	matched, found := false, false
	sub, err := h.Subs.Get(r.Context(), d.IMSI)
	switch {
	case err == nil:
		found = true
		for _, tenant := range sub.Tenants() {
			if d.InScope(cui.Scope{TenantID: tenant, OperatorName: operatorName}) {
				matched, item.TenantID = true, tenant
				break
			}
		}
	case errors.Is(err, subscriber.ErrNotFound):
	default:
		h.internalError(w, r, err)
		return
	}
	item.ScopeMatched, item.SubscriberFound = &matched, &found
	out.Items, out.Total = []cuiLookupItemJSON{item}, 1
	writeJSON(w, http.StatusOK, out)
}
