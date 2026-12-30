package api

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/oyaguma3/aka-radius/internal/cui"
	"github.com/oyaguma3/aka-radius/internal/reauth"
	"github.com/oyaguma3/aka-radius/internal/sessions"
)

var cuiNow = time.Date(2027, 1, 2, 4, 30, 0, 0, time.UTC) // 日本時間 1 月 2 日 13:30

// withCUIKeys は、管理API に CUI の鍵と回転の期間（24 時間）と、決まった現在時刻を渡す。
func (a *testAPI) withCUIKeys(t *testing.T) *cui.Keyring {
	t.Helper()
	ring, err := cui.Parse(strings.NewReader("1=101112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f"))
	if err != nil {
		t.Fatal(err)
	}
	keys := &cui.Holder{}
	keys.Store(ring)
	a.h.CUIKeys, a.h.CUIPeriod, a.h.Now = keys, 24*time.Hour, func() time.Time { return cuiNow }
	return ring
}

func cuiOfBody(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	c, ok := body["cui"].(map[string]any)
	if !ok {
		t.Fatalf("cui がない: %v", body)
	}
	return c
}

func TestSubscriberCUI(t *testing.T) {
	a := newTestAPI(t)
	path := "/admin/v2/subscribers/" + testIMSI
	a.wantStatus(t, "POST", "/admin/v2/subscribers", createBody, 201, "")

	// 登録の監査ログにも、CUI の設定（rotate）が残る
	_, created, _ := a.do(t, "GET", "/admin/v2/audit-logs?limit=1", "")
	if e := created["items"].([]any)[0].(map[string]any); e["action"] != "subscriber.create" || e["detail"].(map[string]any)["cui"].(map[string]any)["mode"] != "rotate" {
		t.Errorf("登録の監査ログ = %v", e)
	}

	// 設定のない加入者は rotate。鍵がなければ今の値は出さない
	c := cuiOfBody(t, a.wantStatus(t, "GET", path, "", 200, ""))
	if c["mode"] != "rotate" || c["current"] != nil || c["value"] != nil {
		t.Fatalf("既定の cui = %v", c)
	}

	// 鍵があれば、Operator-Name のない要求に返す今の値と、変わる時刻を出す
	ring := a.withCUIKeys(t)
	want, period, _ := ring.Rotating(testIMSI, cui.Scope{TenantID: 42}, cuiNow, 24*time.Hour)
	c = cuiOfBody(t, a.wantStatus(t, "GET", path, "", 200, ""))
	if c["current"] != want || c["currentUntil"] != period.End().Format(time.RFC3339) {
		t.Fatalf("今の値 = %v, want %q まで %v", c, want, period.End())
	}
	if c["currentUntil"] != "2027-01-02T15:00:00Z" { // 日本時間 1 月 3 日 0 時
		t.Errorf("currentUntil = %v", c["currentUntil"])
	}

	// 高速再認証の文脈を置いておく（CUI の設定だけの変更では消さない）
	_ = a.mr.Set(reauth.IMSIKey(testIMSI), "4abc")
	a.mr.HSet(reauth.Key("4abc"), "imsi", testIMSI)

	// 固定にする
	c = cuiOfBody(t, a.wantStatus(t, "PATCH", path, `{"cui":{"mode":"fixed","value":"alice@example.com"}}`, 200, ""))
	if c["mode"] != "fixed" || c["value"] != "alice@example.com" || c["current"] != nil {
		t.Fatalf("固定の cui = %v", c)
	}
	if !a.mr.Exists(reauth.IMSIKey(testIMSI)) || !a.mr.Exists(reauth.Key("4abc")) {
		t.Error("CUI の設定の変更で高速再認証の文脈が消えた")
	}
	if imsis, total, _ := a.h.Subs.FixedCUI(t.Context(), "alice@example.com", 10); total != 1 || imsis[0] != testIMSI {
		t.Errorf("固定の値の索引 = %v %d", imsis, total)
	}
	// 監査ログに前の値と新しい値が残る
	_, logs, _ := a.do(t, "GET", "/admin/v2/audit-logs?limit=1", "")
	entry := logs["items"].([]any)[0].(map[string]any)
	detail, _ := entry["detail"].(map[string]any)
	change, _ := detail["cui"].(map[string]any)
	from, _ := change["from"].(map[string]any)
	to, _ := change["to"].(map[string]any)
	if entry["action"] != "subscriber.update" || from["mode"] != "rotate" || to["mode"] != "fixed" || to["value"] != "alice@example.com" {
		t.Errorf("監査ログ = %v", entry)
	}

	// 値を付け替えると、監査ログに前の値が残る
	a.wantStatus(t, "PATCH", path, `{"cui":{"mode":"fixed","value":"bob"}}`, 200, "")
	_, logs, _ = a.do(t, "GET", "/admin/v2/audit-logs?limit=1", "")
	detail = logs["items"].([]any)[0].(map[string]any)["detail"].(map[string]any)
	if from := detail["cui"].(map[string]any)["from"].(map[string]any); from["value"] != "alice@example.com" {
		t.Errorf("付け替えの監査ログの前の値 = %v", from)
	}

	// 一覧と一括取得にも出る
	list := a.wantStatus(t, "GET", "/admin/v2/subscribers", "", 200, "")
	if c := cuiOfBody(t, list["items"].([]any)[0].(map[string]any)); c["value"] != "bob" {
		t.Errorf("一覧の cui = %v", c)
	}
	batch := a.wantStatus(t, "POST", "/admin/v2/subscribers/batch-get", `{"imsis":["`+testIMSI+`"]}`, 200, "")
	if c := cuiOfBody(t, batch["items"].([]any)[0].(map[string]any)); c["value"] != "bob" {
		t.Errorf("一括取得の cui = %v", c)
	}

	// 回転に戻すと、また今の値が出る
	c = cuiOfBody(t, a.wantStatus(t, "PATCH", path, `{"cui":{"mode":"rotate"}}`, 200, ""))
	if c["mode"] != "rotate" || c["current"] != want || c["value"] != nil {
		t.Fatalf("回転に戻した cui = %v", c)
	}

	// 形の違う設定は断る（加入者は変わらない）
	for _, body := range []string{
		`{"cui":{}}`, `{"cui":{"mode":"other"}}`, `{"cui":{"mode":"fixed"}}`, `{"cui":{"mode":"fixed","value":""}}`,
		`{"cui":{"mode":"fixed","value":"a b"}}`, `{"cui":{"mode":"fixed","value":"~abc"}}`,
		`{"cui":{"mode":"fixed","value":"` + strings.Repeat("x", 65) + `"}}`,
		`{"cui":{"mode":"rotate","value":"x"}}`, `{"cui":null}`, `{"cui":"fixed"}`, `{"cui":{"mode":"fixed","value":"x","extra":1}}`,
	} {
		a.wantStatus(t, "PATCH", path, body, 400, causeOptionalIEIncorrect)
	}
	if c := cuiOfBody(t, a.wantStatus(t, "GET", path, "", 200, "")); c["mode"] != "rotate" {
		t.Errorf("断った後の cui = %v", c)
	}

	// ルールのテナントが 1 つに決まらなければ、今の値は出さない
	a.wantStatus(t, "PATCH", path, `{"rules":[{"tenantId":42,"nasId":"*","ssids":["*"]},{"tenantId":7,"nasId":"*","ssids":["*"]}]}`, 200, "")
	if c := cuiOfBody(t, a.wantStatus(t, "GET", path, "", 200, "")); c["current"] != nil {
		t.Errorf("テナントが 2 つのときの今の値 = %v", c)
	}

	// terminated の加入者は変えられない
	a.wantStatus(t, "PUT", path+"/state", `{"state":"terminated"}`, 200, "")
	a.wantStatus(t, "PATCH", path, `{"cui":{"mode":"fixed","value":"x"}}`, 409, causeSubscriberTerminated)
}

func lookupPath(value, operatorName string) string {
	q := url.Values{"cui": {value}}
	if operatorName != "" {
		q.Set("operatorName", operatorName)
	}
	return "/admin/v2/cui/lookup?" + q.Encode()
}

func TestCUILookup(t *testing.T) {
	a := newTestAPI(t)
	const second = "440100123456790"
	a.wantStatus(t, "POST", "/admin/v2/subscribers", createBody, 201, "")
	a.wantStatus(t, "POST", "/admin/v2/subscribers", strings.Replace(createBody, testIMSI, second, 1), 201, "")

	items := func(out map[string]any) []any { t.Helper(); return out["items"].([]any) }

	// 鍵を読んでいなければ、回転の値は戻せない（keysLoaded が false）
	ring, err := cui.Parse(strings.NewReader("1=101112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f"))
	if err != nil {
		t.Fatal(err)
	}
	plain, period, _ := ring.Rotating(testIMSI, cui.Scope{TenantID: 42}, cuiNow.Add(-72*time.Hour), 24*time.Hour)
	out := a.wantStatus(t, "GET", lookupPath(plain, ""), "", 200, "")
	if out["kind"] != "rotate" || out["keysLoaded"] != false || len(items(out)) != 0 {
		t.Fatalf("鍵なし = %v", out)
	}

	a.withCUIKeys(t)
	// 過去の期間の回転の値を戻す。範囲は、加入者のルールのテナントで確かめる
	out = a.wantStatus(t, "GET", lookupPath(plain, ""), "", 200, "")
	item := items(out)[0].(map[string]any)
	if out["keysLoaded"] != true || out["total"] != float64(1) || item["imsi"] != testIMSI || item["scopeMatched"] != true ||
		item["tenantId"] != float64(42) || item["subscriberFound"] != true ||
		item["periodStart"] != period.Start.Format(time.RFC3339) || item["periodEnd"] != period.End().Format(time.RFC3339) {
		t.Fatalf("回転の値 = %v", out)
	}
	// Operator-Name の付いた要求に返した値は、同じ Operator-Name を指定すると範囲が合う
	scoped, _, _ := ring.Rotating(testIMSI, cui.Scope{TenantID: 42, OperatorName: "1example.net"}, cuiNow, 24*time.Hour)
	for operatorName, want := range map[string]bool{"1example.net": true, "": false, "1example.org": false} {
		item = items(a.wantStatus(t, "GET", lookupPath(scoped, operatorName), "", 200, ""))[0].(map[string]any)
		if item["imsi"] != testIMSI || item["scopeMatched"] != want {
			t.Errorf("Operator-Name %q: %v", operatorName, item)
		}
		if _, has := item["tenantId"]; has != want {
			t.Errorf("Operator-Name %q: tenantId の有無 = %v", operatorName, has)
		}
	}
	// 削除した加入者の値も IMSI に戻せる（範囲は確かめられない）
	a.wantStatus(t, "PUT", "/admin/v2/subscribers/"+testIMSI+"/state", `{"state":"inactive"}`, 200, "")
	a.wantStatus(t, "DELETE", "/admin/v2/subscribers/"+testIMSI, "", 204, "")
	item = items(a.wantStatus(t, "GET", lookupPath(plain, ""), "", 200, ""))[0].(map[string]any)
	if item["imsi"] != testIMSI || item["subscriberFound"] != false || item["scopeMatched"] != false {
		t.Errorf("削除した加入者の値 = %v", item)
	}
	// 戻せない値（ほかの鍵の値、でたらめな値）は当たらない
	other, _ := cui.Parse(strings.NewReader("1=ff1112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f"))
	foreign, _, _ := other.Rotating(second, cui.Scope{TenantID: 42}, cuiNow, 24*time.Hour)
	for _, v := range []string{foreign, "~" + strings.Repeat("A", 22)} {
		if out := a.wantStatus(t, "GET", lookupPath(v, ""), "", 200, ""); out["kind"] != "rotate" || len(items(out)) != 0 || out["total"] != float64(0) {
			t.Errorf("%q = %v", v, out)
		}
	}

	// 固定の値は、今その値を持つ加入者を返す（同じ値を複数の加入者に付けられる）
	a.wantStatus(t, "POST", "/admin/v2/subscribers", createBody, 201, "")
	for _, imsi := range []string{testIMSI, second} {
		a.wantStatus(t, "PATCH", "/admin/v2/subscribers/"+imsi, `{"cui":{"mode":"fixed","value":"alice@example.com"}}`, 200, "")
	}
	out = a.wantStatus(t, "GET", lookupPath("alice@example.com", ""), "", 200, "")
	if out["kind"] != "fixed" || out["total"] != float64(2) || len(items(out)) != 2 || out["keysLoaded"] != nil ||
		items(out)[0].(map[string]any)["imsi"] != testIMSI || items(out)[1].(map[string]any)["imsi"] != second {
		t.Fatalf("固定の値 = %v", out)
	}
	if out := a.wantStatus(t, "GET", lookupPath("nobody", ""), "", 200, ""); out["total"] != float64(0) || len(items(out)) != 0 {
		t.Errorf("当たらない固定の値 = %v", out)
	}

	// 形の違う要求
	for _, path := range []string{"/admin/v2/cui/lookup", lookupPath("a b", ""), lookupPath(strings.Repeat("x", 65), ""),
		lookupPath("alice", "has space"), lookupPath("alice", strings.Repeat("x", 254))} {
		a.wantStatus(t, "GET", path, "", 400, causeInvalidQueryParam)
	}
}

func TestSessionAndStatusCUI(t *testing.T) {
	a := newTestAPI(t)
	now := time.Now()
	st := sessions.NewStore(a.rdb)
	if err := st.Create(t.Context(), sessions.Session{ID: "s-cui", IMSI: testIMSI, TenantID: 42, NasIP: "10.0.0.1", NasIdentifier: "ap-1",
		CUI: "alice@example.com", OperatorName: "1example.net"}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.Create(t.Context(), sessions.Session{ID: "s-plain", IMSI: testIMSI, TenantID: 42, NasIP: "10.0.0.1", NasIdentifier: "ap-1"}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	out := a.wantStatus(t, "GET", "/admin/v2/sessions?tenantId=42", "", 200, "")
	byID := map[string]map[string]any{}
	for _, it := range out["items"].([]any) {
		m := it.(map[string]any)
		byID[m["id"].(string)] = m
	}
	if s := byID["s-cui"]; s["cui"] != "alice@example.com" || s["operatorName"] != "1example.net" {
		t.Errorf("CUI のあるセッション = %v", s)
	}
	if s := byID["s-plain"]; s["cui"] != nil || s["operatorName"] != nil {
		t.Errorf("CUI のないセッション = %v", s)
	}

	if st := a.wantStatus(t, "GET", "/admin/v2/status", "", 200, ""); st["cuiKeyCount"] != float64(0) || st["version"] != "2.2.0" {
		t.Errorf("status = %v", st)
	}
	a.withCUIKeys(t)
	if st := a.wantStatus(t, "GET", "/admin/v2/status", "", 200, ""); st["cuiKeyCount"] != float64(1) {
		t.Errorf("status の cuiKeyCount = %v", st["cuiKeyCount"])
	}
}
