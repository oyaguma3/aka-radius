package processor

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/oyaguma3/aka-radius/internal/acct/radius"
	"github.com/oyaguma3/aka-radius/internal/acct/store"
	"github.com/oyaguma3/aka-radius/internal/cui"
	"github.com/oyaguma3/aka-radius/internal/pseudonym"
	"github.com/oyaguma3/aka-radius/internal/usage"
)

type fakeRecorder struct {
	got []store.Record
	res store.Result
	err error
}

func (f *fakeRecorder) Account(_ context.Context, r store.Record) (store.Result, error) {
	f.got = append(f.got, r)
	return f.res, f.err
}

type fakeTrust struct {
	trusted bool
	err     error
}

func (f fakeTrust) TrustsStamp(context.Context, string) (bool, error) { return f.trusted, f.err }

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

var testNow = time.Date(2026, 10, 28, 12, 0, 0, 0, usage.JST)

func newProc(rec *fakeRecorder, trust fakeTrust) *Processor {
	p := New(rec, trust, false)
	p.now = func() time.Time { return testNow }
	return p
}

func attrs(status uint32) *radius.AccountingAttributes {
	return &radius.AccountingAttributes{
		AcctStatusType: status, AcctSessionID: "acct-1", ClassUUID: "s1", UserName: "0440100123456789@realm",
		NasIdentifier: "ap-1", NasIPAddress: "10.0.0.1", FramedIPAddress: "10.1.0.5", CallingStationID: "aa-bb",
		InputOctets: 10, InputGigawords: 1, OutputOctets: 20, SessionTime: 30, Stamps: [][]byte{[]byte("42")},
	}
}

func TestProcess_BuildsRecord(t *testing.T) {
	rec := &fakeRecorder{res: store.Result{IMSI: "440100123456789", TenantID: 42, TenantSource: "stamp", SessionFound: true}}
	logs := captureLogs(t)
	if err := newProc(rec, fakeTrust{trusted: true}).Process(context.Background(), attrs(radius.AcctStatusTypeInterim), "192.0.2.1", "t1"); err != nil {
		t.Fatal(err)
	}
	r := rec.got[0]
	want := store.Record{
		Kind: store.KindInterim, SeenKey: "acct:seen:192.0.2.1:ap-1:acct-1", SessionID: "s1",
		Seconds: 30, InOctets: 1<<32 + 10, OutOctets: 20, StampTenant: 42, UserNameIMSI: "440100123456789",
		Day: "20261028", Now: testNow, NasIP: "192.0.2.1", NasIdentifier: "ap-1", CallingStationID: "aa-bb",
		FramedIP: "10.1.0.5", AcctSessionID: "acct-1",
	}
	if r != want {
		t.Errorf("record = %+v\nwant     %+v", r, want)
	}
	if !strings.Contains(logs.String(), `"event_id":"ACCT_INTERIM"`) {
		t.Errorf("logs = %s", logs)
	}
}

func TestProcess_Stamps(t *testing.T) {
	tests := []struct {
		name   string
		stamps [][]byte
		trust  fakeTrust
		want   int64
		event  string
	}{
		{"信頼しない送信元", [][]byte{[]byte("42")}, fakeTrust{trusted: false}, 0, ""},
		{"印を読めない", [][]byte{[]byte("42")}, fakeTrust{err: errors.New("down")}, 0, "ACCT_STAMP_LOOKUP_ERR"},
		{"2 つ", [][]byte{[]byte("42"), []byte("7")}, fakeTrust{trusted: true}, 0, "ACCT_STAMP_MULTIPLE"},
		{"数でない", [][]byte{[]byte("x")}, fakeTrust{trusted: true}, 0, "ACCT_STAMP_INVALID"},
		{"刻印なし", nil, fakeTrust{trusted: true}, 0, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)
			rec := &fakeRecorder{res: store.Result{IMSI: "440100123456789", TenantSource: "none", SessionFound: true}}
			a := attrs(radius.AcctStatusTypeStart)
			a.Stamps = tt.stamps
			if err := newProc(rec, tt.trust).Process(context.Background(), a, "192.0.2.1", "t1"); err != nil {
				t.Fatal(err)
			}
			if rec.got[0].StampTenant != tt.want {
				t.Errorf("StampTenant = %d", rec.got[0].StampTenant)
			}
			if tt.event != "" && !strings.Contains(logs.String(), tt.event) {
				t.Errorf("logs = %s", logs)
			}
			if !strings.Contains(logs.String(), "ACCT_TENANT_UNKNOWN") {
				t.Errorf("no ACCT_TENANT_UNKNOWN: %s", logs)
			}
		})
	}
}

func TestProcess_ResultLogs(t *testing.T) {
	tests := []struct {
		name   string
		status uint32
		res    store.Result
		events []string
		absent []string
	}{
		{"Start の重複", radius.AcctStatusTypeStart, store.Result{Duplicate: true}, []string{"ACCT_DUPLICATE_START"}, []string{`"ACCT_START"`}},
		{"Interim の重複", radius.AcctStatusTypeInterim, store.Result{Duplicate: true}, []string{"ACCT_DUPLICATE_INTERIM"}, []string{`"ACCT_INTERIM"`}},
		{"Stop の重複", radius.AcctStatusTypeStop, store.Result{Duplicate: true}, []string{"ACCT_DUPLICATE_STOP"}, []string{`"ACCT_STOP"`}},
		{"順序の誤りと累計の減少", radius.AcctStatusTypeInterim,
			store.Result{IMSI: "440100123456789", TenantSource: "seen", Sequence: "no_start_received", CounterReset: true},
			[]string{"ACCT_SEQUENCE_ERR", "no_start_received", "USAGE_COUNTER_RESET", "ACCT_SESSION_NOT_FOUND", `"ACCT_INTERIM"`}, []string{"ACCT_TENANT_UNKNOWN"}},
		{"セッションを作り直した", radius.AcctStatusTypeInterim, store.Result{IMSI: "440100123456789", TenantID: 42, TenantSource: "stamp", SessionResumed: true},
			[]string{"ACCT_SESSION_RESUMED", `"level":"INFO"`, `"ACCT_INTERIM"`}, []string{"ACCT_SESSION_NOT_FOUND", `"level":"WARN"`}},
		{"IMSI が分からない", radius.AcctStatusTypeStop, store.Result{TenantSource: "none", SessionFound: true},
			[]string{"ACCT_IMSI_UNKNOWN", `"ACCT_STOP"`}, []string{"ACCT_TENANT_UNKNOWN"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)
			rec := &fakeRecorder{res: tt.res}
			if err := newProc(rec, fakeTrust{trusted: true}).Process(context.Background(), attrs(tt.status), "192.0.2.1", "t1"); err != nil {
				t.Fatal(err)
			}
			for _, e := range tt.events {
				if !strings.Contains(logs.String(), e) {
					t.Errorf("logs do not contain %s: %s", e, logs)
				}
			}
			for _, e := range tt.absent {
				if strings.Contains(logs.String(), e) {
					t.Errorf("logs contain %s: %s", e, logs)
				}
			}
		})
	}
}

func TestProcess_TimestampsAndErrors(t *testing.T) {
	// 7 日より前の Event-Timestamp は足し込まない（日を空にする）
	logs := captureLogs(t)
	rec := &fakeRecorder{res: store.Result{IMSI: "440100123456789", TenantSource: "stamp", SessionFound: true}}
	a := attrs(radius.AcctStatusTypeInterim)
	a.EventTimestamp = testNow.AddDate(0, 0, -10)
	if err := newProc(rec, fakeTrust{trusted: true}).Process(context.Background(), a, "192.0.2.1", "t1"); err != nil {
		t.Fatal(err)
	}
	if rec.got[0].Day != "" || !strings.Contains(logs.String(), "ACCT_USAGE_TOO_OLD") {
		t.Errorf("day = %q logs = %s", rec.got[0].Day, logs)
	}
	// 未来の Event-Timestamp は受け取った時刻を使う
	a.EventTimestamp = testNow.Add(48 * time.Hour)
	_ = newProc(rec, fakeTrust{trusted: true}).Process(context.Background(), a, "192.0.2.1", "t1")
	if rec.got[1].Day != "20261028" || !strings.Contains(logs.String(), "ACCT_EVENT_TIMESTAMP_FUTURE") {
		t.Errorf("day = %q", rec.got[1].Day)
	}
	// NAS-Identifier がなければ NAS-IP-Address で重複の判定のキーを作る
	a = attrs(radius.AcctStatusTypeStart)
	a.NasIdentifier = ""
	_ = newProc(rec, fakeTrust{trusted: true}).Process(context.Background(), a, "192.0.2.1", "t1")
	if rec.got[2].SeenKey != "acct:seen:192.0.2.1:10.0.0.1:acct-1" {
		t.Errorf("seen key = %s", rec.got[2].SeenKey)
	}
	// 記録できなければ誤りを返す
	rec.err = errors.New("valkey down")
	if err := newProc(rec, fakeTrust{trusted: true}).Process(context.Background(), attrs(radius.AcctStatusTypeStart), "192.0.2.1", "t1"); err == nil {
		t.Error("error not returned")
	}
	// On / Off はログだけ
	n := len(rec.got)
	for _, st := range []uint32{radius.AcctStatusTypeOn, radius.AcctStatusTypeOff, 99} {
		if err := newProc(rec, fakeTrust{}).Process(context.Background(), &radius.AccountingAttributes{AcctStatusType: st}, "192.0.2.1", "t1"); err != nil {
			t.Fatal(err)
		}
	}
	if len(rec.got) != n || !strings.Contains(logs.String(), "ACCT_ON") || !strings.Contains(logs.String(), "ACCT_OFF") {
		t.Errorf("on/off recorded or not logged: %d", len(rec.got))
	}
}

func TestIMSIFromIdentity(t *testing.T) {
	for in, want := range map[string]string{
		"0440100123456789@realm": "440100123456789", "6440100123456789@realm": "440100123456789", "440100123456789": "440100123456789",
		"anonymous@realm": "", "2pseudonym@realm": "", "": "", "1440100123456789@realm": "",
	} {
		if got := IMSIFromIdentity(in); got != want {
			t.Errorf("IMSIFromIdentity(%q) = %q", in, got)
		}
	}
}

// User-Name が仮名の Accounting は、鍵で IMSI に戻して User-Name の IMSI にする。読めないものは空のまま。
func TestProcess_PseudonymUserName(t *testing.T) {
	const imsi = "440109999200001"
	ring, err := pseudonym.Parse(strings.NewReader("1=000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"))
	if err != nil {
		t.Fatal(err)
	}
	other, _ := pseudonym.Parse(strings.NewReader("1=ff0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"))
	// 発行から長い時間がたった仮名でも戻す（Accounting では期限を見ない）
	old, _ := ring.Issue(pseudonym.PrefixAKA, imsi, testNow.Add(-90*24*time.Hour))
	prime, _ := ring.Issue(pseudonym.PrefixAKAPrime, imsi, testNow)
	foreign, _ := other.Issue(pseudonym.PrefixAKA, imsi, testNow)
	keys := &pseudonym.Holder{}
	keys.Store(ring)

	tests := []struct {
		name     string
		userName string
		keys     *pseudonym.Holder
		want     string
	}{
		{"仮名（EAP-AKA）", old + "@wlan.example", keys, imsi},
		{"仮名（EAP-AKA'）", prime + "@wlan.example", keys, imsi},
		{"realm のない仮名", old, keys, imsi},
		{"永続 ID", "0440100123456789@wlan.example", keys, "440100123456789"},
		{"ほかの鍵の仮名", foreign + "@wlan.example", keys, ""},
		{"再認証 ID", "4" + old[1:] + "@wlan.example", keys, ""},
		{"NAS-Identifier と同じ値（エッジが補った User-Name）", "tenant-ap-01", keys, ""},
		{"鍵がない", old + "@wlan.example", nil, ""},
		{"鍵を読み込んでいない", old + "@wlan.example", &pseudonym.Holder{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &fakeRecorder{res: store.Result{IMSI: tt.want, TenantID: 42, TenantSource: "stamp", SessionFound: true}}
			p := newProc(rec, fakeTrust{trusted: true})
			p.SetPseudonymKeys(tt.keys)
			a := attrs(radius.AcctStatusTypeInterim)
			a.UserName = tt.userName
			if err := p.Process(t.Context(), a, "192.0.2.1", "t1"); err != nil {
				t.Fatal(err)
			}
			if got := rec.got[0].UserNameIMSI; got != tt.want {
				t.Errorf("UserNameIMSI = %q, want %q", got, tt.want)
			}
		})
	}
}

// fakeFixedCUI は固定の CUI の値の索引の代わり。
type fakeFixedCUI struct {
	byValue map[string][]string
	err     error
}

func (f fakeFixedCUI) FixedCUIForTenant(_ context.Context, value string, tenantID int64, limit int) ([]string, int64, error) {
	if f.err != nil {
		return nil, 0, f.err
	}
	// 試験の加入者はテナント 42。テナント 0（刻印なし）で呼ばれたら絞らずに返す（呼ぶ側が、刻印のないときに呼ばないことを確かめる）
	if tenantID != 42 && tenantID != 0 {
		return nil, 0, nil
	}
	imsis := f.byValue[value]
	total := int64(len(imsis))
	if len(imsis) > limit {
		imsis = imsis[:limit]
	}
	return imsis, total, nil
}

// Chargeable-User-Identity から IMSI を決める。回転の値は範囲（刻印のテナントと Operator-Name）が合うときだけ、
// 固定の値は 1 人に決まるときだけ使う。決められなければ User-Name に落ちる。
func TestProcess_CUI(t *testing.T) {
	const imsi, other = "440109999200001", "440109999200002"
	ring, err := cui.Parse(strings.NewReader("1=101112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f"))
	if err != nil {
		t.Fatal(err)
	}
	foreignRing, _ := cui.Parse(strings.NewReader("1=ff1112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f"))
	keys := &cui.Holder{}
	keys.Store(ring)
	// 期間が過ぎた値でも戻す（長いセッションの Accounting）
	plain, _, _ := ring.Rotating(imsi, cui.Scope{TenantID: 42}, testNow.Add(-72*time.Hour), 24*time.Hour)
	scoped, _, _ := ring.Rotating(imsi, cui.Scope{TenantID: 42, OperatorName: "1example.net"}, testNow, 24*time.Hour)
	otherTenant, _, _ := ring.Rotating(imsi, cui.Scope{TenantID: 7}, testNow, 24*time.Hour)
	foreign, _, _ := foreignRing.Rotating(imsi, cui.Scope{TenantID: 42}, testNow, 24*time.Hour)
	fixed := fakeFixedCUI{byValue: map[string][]string{"alice": {imsi}, "shared": {imsi, other}}}
	permanent := "0" + other + "@wlan.example"

	tests := []struct {
		name         string
		cui          string
		operatorName string
		userName     string
		keys         *cui.Holder
		fixed        FixedCUILookup
		trusted      bool
		want         string
		wantLog      string
		// session は、Class のセッションがあった（IMSI がセッションで決まった）場面
		session bool
	}{
		{"回転の値（範囲が合う）", plain, "", "", keys, fixed, true, imsi, "", false},
		{"回転の値は User-Name より先", plain, "", permanent, keys, fixed, true, imsi, "", false},
		{"Operator-Name つきの値", scoped, "1example.net", "", keys, fixed, true, imsi, "", false},
		{"Operator-Name が違う", scoped, "1example.org", permanent, keys, fixed, true, other, "ACCT_CUI_SCOPE_MISMATCH", false},
		{"Operator-Name が付いていない", scoped, "", "", keys, fixed, true, "", "ACCT_CUI_SCOPE_MISMATCH", false},
		{"ほかのテナントに向けた値", otherTenant, "", permanent, keys, fixed, true, other, "ACCT_CUI_SCOPE_MISMATCH", false},
		{"刻印を信頼しない送信元（範囲を確かめられない）", plain, "", "", keys, fixed, false, "", "ACCT_CUI_SCOPE_MISMATCH", false},
		{"範囲が合わなくても、セッションで IMSI が決まっていれば WARN にしない", scoped, "", "", keys, fixed, true, "", "", true},
		{"刻印を信頼しない送信元では固定の値を使わない", "alice", "", "", keys, fixed, false, "", "", false},
		{"ほかの鍵の値は User-Name に落ちる", foreign, "", permanent, keys, fixed, true, other, "", false},
		{"鍵がない", plain, "", permanent, &cui.Holder{}, fixed, true, other, "", false},
		{"鍵の入れ物がない", plain, "", "", nil, fixed, true, "", "", false},
		{"固定の値（1 人に決まる）", "alice", "", permanent, keys, fixed, true, imsi, "", false},
		{"固定の値（複数の加入者）は使わない", "shared", "", permanent, keys, fixed, true, other, "", false},
		{"固定の値（当たらない）", "nobody", "", "", keys, fixed, true, "", "", false},
		{"固定の値の索引を読めない", "alice", "", permanent, keys, fakeFixedCUI{err: errors.New("down")}, true, other, "ACCT_CUI_LOOKUP_ERR", false},
		{"固定の値に使えない形", "a b", "", permanent, keys, fixed, true, other, "", false},
		{"CUI なし", "", "", permanent, keys, fixed, true, other, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)
			rec := &fakeRecorder{res: store.Result{IMSI: tt.want, TenantID: 42, TenantSource: "stamp", SessionFound: tt.session}}
			p := newProc(rec, fakeTrust{trusted: tt.trusted})
			p.SetCUI(tt.keys, tt.fixed)
			a := attrs(radius.AcctStatusTypeInterim)
			a.Stamps = [][]byte{[]byte("42")}
			a.CUI, a.OperatorName, a.UserName = tt.cui, tt.operatorName, tt.userName
			if err := p.Process(t.Context(), a, "192.0.2.1", "t1"); err != nil {
				t.Fatal(err)
			}
			if got := rec.got[0].UserNameIMSI; got != tt.want {
				t.Errorf("IMSI の手がかり = %q, want %q", got, tt.want)
			}
			// WARN・ERROR の行として出たか（DEBUG の行は数えない）
			loud := func(event string) bool {
				for line := range strings.SplitSeq(logs.String(), "\n") {
					if strings.Contains(line, event) && !strings.Contains(line, `"level":"DEBUG"`) {
						return true
					}
				}
				return false
			}
			for _, event := range []string{"ACCT_CUI_SCOPE_MISMATCH", "ACCT_CUI_LOOKUP_ERR"} {
				if got := loud(event); got != (event == tt.wantLog) {
					t.Errorf("ログの %s = %v", event, got)
				}
			}
			// どの Accounting の行かを追えるように、Acct-Session-Id を出す
			for line := range strings.SplitSeq(logs.String(), "\n") {
				if tt.wantLog != "" && strings.Contains(line, tt.wantLog) && !strings.Contains(line, `"acct_session_id":"acct-1"`) {
					t.Errorf("%s の行に acct_session_id がない: %s", tt.wantLog, line)
				}
			}
		})
	}
}
