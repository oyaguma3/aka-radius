package subscriber

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/oyaguma3/aka-radius/internal/reauth"
	"github.com/redis/go-redis/v9"
)

func newTestStore(t *testing.T) (*Store, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	s := NewStore(rdb)
	s.now = func() time.Time { return time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC) }
	return s, mr
}

func testSub(imsi, source string) Subscriber {
	return Subscriber{
		IMSI:     imsi,
		State:    StateActive,
		SourceID: source,
		Rules:    []Rule{{TenantID: 42, NasID: "*", SSIDs: []string{"*"}, VlanID: 100}},
	}
}

func count(t *testing.T, mr *miniredis.Miniredis, source string) string {
	t.Helper()
	v, _ := mr.Get(SourceCountKey(source))
	return v
}

func TestCreateGetDelete(t *testing.T) {
	s, mr := newTestStore(t)
	ctx := t.Context()

	if err := s.Create(ctx, testSub("440100000000001", "vecgen")); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, testSub("440100000000001", "vecgen")); !errors.Is(err, ErrExists) {
		t.Fatalf("second create: %v, want ErrExists", err)
	}
	got, err := s.Get(ctx, "440100000000001")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateActive || got.SourceID != "vecgen" || len(got.Rules) != 1 || got.Rules[0].VlanID != 100 ||
		got.CreatedAt.IsZero() || !got.StateChangedAt.Equal(got.CreatedAt) {
		t.Errorf("got %+v", got)
	}
	if c := count(t, mr, "vecgen"); c != "1" {
		t.Errorf("cnt = %q, want 1", c)
	}
	// rules の JSON は既定の値（0）の項目を持たない
	if raw := mr.HGet(Key("440100000000001"), "rules"); raw != `[{"tenantId":42,"nasId":"*","ssids":["*"],"vlanId":100}]` {
		t.Errorf("rules = %s", raw)
	}

	if err := s.Delete(ctx, "440100000000001"); !errors.Is(err, ErrActive) {
		t.Fatalf("delete active: %v, want ErrActive", err)
	}
	if _, _, err := s.SetState(ctx, "440100000000001", StateInactive); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "440100000000001"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "440100000000001"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete again: %v, want ErrNotFound", err)
	}
	if _, err := s.Get(ctx, "440100000000001"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get deleted: %v", err)
	}
	if c := count(t, mr, "vecgen"); c != "0" {
		t.Errorf("cnt after delete = %q, want 0", c)
	}
	if n, _ := s.Count(ctx); n != 0 {
		t.Errorf("count = %d", n)
	}
}

func TestGetInvalid(t *testing.T) {
	s, mr := newTestStore(t)
	// 本PoC の形の sub:（鍵と SQN だけ）
	mr.HSet(Key("440100000000009"), "ki", "00", "opc", "00", "sqn", "000000000000")
	if _, err := s.Get(t.Context(), "440100000000009"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	mr.HSet(Key("440100000000008"), "state", "active", "source_id", "vecgen", "rules", "{bad")
	if _, err := s.Get(t.Context(), "440100000000008"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad rules: err = %v, want ErrInvalid", err)
	}
}

func TestUpdate(t *testing.T) {
	s, mr := newTestStore(t)
	ctx := t.Context()
	if err := s.Create(ctx, testSub("440100000000001", "vecgen")); err != nil {
		t.Fatal(err)
	}
	other := "other"
	rules := []Rule{{TenantID: 7, NasID: "ap-1", SSIDs: []string{"corp"}}}
	if err := s.Update(ctx, "440100000000001", Patch{SourceID: &other, Rules: &rules}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, "440100000000001")
	if got.SourceID != "other" || got.Rules[0].TenantID != 7 {
		t.Errorf("got %+v", got)
	}
	if count(t, mr, "vecgen") != "0" || count(t, mr, "other") != "1" {
		t.Errorf("counts vecgen=%q other=%q", count(t, mr, "vecgen"), count(t, mr, "other"))
	}
	// 同じ取得先への変更では数を変えない
	if err := s.Update(ctx, "440100000000001", Patch{SourceID: &other}); err != nil {
		t.Fatal(err)
	}
	if count(t, mr, "other") != "1" {
		t.Errorf("count other = %q", count(t, mr, "other"))
	}
	if err := s.Update(ctx, "440100000000002", Patch{Rules: &rules}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update missing: %v", err)
	}
	if _, _, err := s.SetState(ctx, "440100000000001", StateTerminated); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(ctx, "440100000000001", Patch{Rules: &rules}); !errors.Is(err, ErrTerminated) {
		t.Errorf("update terminated: %v", err)
	}
}

func TestStateTransitions(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := t.Context()
	if err := s.Create(ctx, testSub("440100000000001", "vecgen")); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		to        State
		from      State
		unchanged bool
		err       error
	}{
		{StateActive, StateActive, true, nil},
		{StateInactive, StateActive, false, nil},
		{StateTerminated, StateInactive, false, nil},
		{StateTerminated, StateTerminated, true, nil},
		{StateActive, StateTerminated, false, ErrTransitionNotAllowed},
		{StateInactive, StateTerminated, false, ErrTransitionNotAllowed},
	}
	for _, st := range steps {
		from, unchanged, err := s.SetState(ctx, "440100000000001", st.to)
		if !errors.Is(err, st.err) || from != st.from || unchanged != st.unchanged {
			t.Errorf("to %s: from=%s unchanged=%v err=%v, want %s %v %v", st.to, from, unchanged, err, st.from, st.unchanged, st.err)
		}
	}
	if from, err := s.Reinstate(ctx, "440100000000001"); err != nil || from != StateTerminated {
		t.Fatalf("reinstate: %s %v", from, err)
	}
	if got, _ := s.Get(ctx, "440100000000001"); got.State != StateInactive {
		t.Errorf("state after reinstate = %s", got.State)
	}
	if _, err := s.Reinstate(ctx, "440100000000001"); !errors.Is(err, ErrTransitionNotAllowed) {
		t.Errorf("reinstate inactive: %v", err)
	}
	if _, _, err := s.SetState(ctx, "440100000000002", StateActive); !errors.Is(err, ErrNotFound) {
		t.Errorf("set state missing: %v", err)
	}
	if _, err := s.Reinstate(ctx, "440100000000002"); !errors.Is(err, ErrNotFound) {
		t.Errorf("reinstate missing: %v", err)
	}
}

func TestListAndCounts(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := t.Context()
	imsis := []string{"440100000000003", "440100000000001", "440200000000001", "440100000000002"}
	for i, imsi := range imsis {
		src := "vecgen"
		if i%2 == 1 {
			src = "other"
		}
		if err := s.Create(ctx, testSub(imsi, src)); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.List(ctx, "4401", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || page.NextCursor != "440100000000002" || len(page.Items) != 2 || page.Items[0].IMSI != "440100000000001" {
		t.Fatalf("page 1 = %+v", page)
	}
	page, err = s.List(ctx, "4401", page.NextCursor, 2)
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "" || len(page.Items) != 1 || page.Items[0].IMSI != "440100000000003" {
		t.Fatalf("page 2 = %+v", page)
	}
	all, _ := s.List(ctx, "", "", 500)
	if all.Total != 4 {
		t.Errorf("total = %d", all.Total)
	}

	got, err := s.GetMany(ctx, []string{"440200000000001", "449999999999999", "440100000000001"})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, sub := range got {
		ids = append(ids, sub.IMSI)
	}
	if !slices.Equal(ids, []string{"440200000000001", "440100000000001"}) {
		t.Errorf("GetMany = %v", ids)
	}

	counts, err := s.SourceCounts(ctx, []string{"vecgen", "other", "none"})
	if err != nil {
		t.Fatal(err)
	}
	if counts["vecgen"] != 2 || counts["other"] != 2 || counts["none"] != 0 {
		t.Errorf("counts = %v", counts)
	}
}

func TestMatch(t *testing.T) {
	rules := []Rule{
		{TenantID: 1, NasID: "ap-1", SSIDs: []string{"Corp"}, VlanID: 10},
		{TenantID: 1, NasID: "*", SSIDs: []string{"*"}, VlanID: 20},
		{TenantID: 2, NasID: "*", SSIDs: []string{"guest", "corp"}},
	}
	tests := []struct {
		tenant    int64
		nas, ssid string
		want      int
		ok        bool
	}{
		{1, "ap-1", "corp", 0, true}, // SSID は大文字と小文字を区別しない
		{1, "AP-1", "corp", 1, true}, // NAS-Identifier は区別する
		{1, "ap-2", "x", 1, true},
		{2, "ap-1", "CORP", 2, true},
		{2, "ap-1", "other", 0, false},
		{3, "ap-1", "corp", 0, false},
	}
	for _, tt := range tests {
		got, ok := Match(rules, tt.tenant, tt.nas, tt.ssid)
		if got != tt.want || ok != tt.ok {
			t.Errorf("Match(%d,%q,%q) = %d,%v, want %d,%v", tt.tenant, tt.nas, tt.ssid, got, ok, tt.want, tt.ok)
		}
	}
	if SSIDOf("aa-bb-cc-dd-ee-ff:My:SSID") != "My:SSID" || SSIDOf("nocolon") != "nocolon" {
		t.Error("SSIDOf")
	}
}

// 状態・ルール・取得先の変更と削除で、その IMSI の高速再認証の文脈が消える。変えなかった操作では残る。
func TestChangesDropReauthContext(t *testing.T) {
	const imsi, other = "440100000000001", "440100000000002"
	put := func(mr *miniredis.Miniredis, imsi, id string) {
		_ = mr.Set(reauth.IMSIKey(imsi), id)
		mr.HSet(reauth.Key(id), "imsi", imsi)
	}
	has := func(mr *miniredis.Miniredis, imsi, id string) bool {
		return mr.Exists(reauth.IMSIKey(imsi)) && mr.Exists(reauth.Key(id))
	}
	source := "radius2"
	rules := []Rule{{TenantID: 7, NasID: "*", SSIDs: []string{"*"}}}
	tests := []struct {
		name  string
		setup func(*Store)
		op    func(*Store) error
		drops bool
	}{
		{"状態を inactive に", nil, func(s *Store) error { _, _, err := s.SetState(t.Context(), imsi, StateInactive); return err }, true},
		{"状態を terminated に", nil, func(s *Store) error { _, _, err := s.SetState(t.Context(), imsi, StateTerminated); return err }, true},
		{"同じ状態（変えない）", nil, func(s *Store) error { _, _, err := s.SetState(t.Context(), imsi, StateActive); return err }, false},
		{"ルールを変える", nil, func(s *Store) error { return s.Update(t.Context(), imsi, Patch{Rules: &rules}) }, true},
		{"取得先を変える", nil, func(s *Store) error { return s.Update(t.Context(), imsi, Patch{SourceID: &source}) }, true},
		{"CUI の設定だけを変える（消さない）", nil, func(s *Store) error {
			return s.Update(t.Context(), imsi, Patch{CUI: &CUI{Mode: CUIFixed, Value: "alice"}})
		}, false},
		{"削除", func(s *Store) { _, _, _ = s.SetState(t.Context(), imsi, StateInactive) }, func(s *Store) error { return s.Delete(t.Context(), imsi) }, true},
		{"terminated から戻す", func(s *Store) { _, _, _ = s.SetState(t.Context(), imsi, StateTerminated) },
			func(s *Store) error { _, err := s.Reinstate(t.Context(), imsi); return err }, true},
		{"active のままの削除（断られる）", nil, func(s *Store) error {
			if err := s.Delete(t.Context(), imsi); !errors.Is(err, ErrActive) {
				return fmt.Errorf("err = %v, want ErrActive", err)
			}
			return nil
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, mr := newTestStore(t)
			for _, i := range []string{imsi, other} {
				if err := s.Create(t.Context(), testSub(i, "vecgen")); err != nil {
					t.Fatal(err)
				}
			}
			if tt.setup != nil {
				tt.setup(s)
			}
			put(mr, imsi, "4mine")
			put(mr, other, "4other")
			if err := tt.op(s); err != nil {
				t.Fatal(err)
			}
			if got := !has(mr, imsi, "4mine"); got != tt.drops {
				t.Errorf("dropped = %v, want %v", got, tt.drops)
			}
			if tt.drops && (mr.Exists(reauth.IMSIKey(imsi)) || mr.Exists(reauth.Key("4mine"))) {
				t.Error("a part of the context was left")
			}
			if !has(mr, other, "4other") {
				t.Error("the context of another IMSI was dropped")
			}
		})
	}
}

// CUI の設定: 既定は rotate、固定の値と索引、付け替え、削除で索引から外れる。
func TestCUISetting(t *testing.T) {
	s, mr := newTestStore(t)
	ctx := t.Context()
	const a, b = "440100000000001", "440100000000002"
	for _, i := range []string{a, b} {
		if err := s.Create(ctx, testSub(i, "vecgen")); err != nil {
			t.Fatal(err)
		}
	}
	// 設定のない加入者は rotate
	got, _ := s.Get(ctx, a)
	if got.CUI != (CUI{Mode: CUIRotate}) {
		t.Fatalf("既定 = %+v", got.CUI)
	}
	members := func(v string) []string {
		t.Helper()
		imsis, total, err := s.FixedCUI(ctx, v, 100)
		if err != nil || int(total) != len(imsis) {
			t.Fatalf("FixedCUI(%q) = %v %d %v", v, imsis, total, err)
		}
		return imsis
	}
	set := func(imsi string, c CUI) {
		t.Helper()
		if err := s.Update(ctx, imsi, Patch{CUI: &c}); err != nil {
			t.Fatal(err)
		}
	}
	// 同じ値を 2 人に付けられる
	set(a, CUI{Mode: CUIFixed, Value: "alice@example.com"})
	set(b, CUI{Mode: CUIFixed, Value: "alice@example.com"})
	if got, _ := s.Get(ctx, a); got.CUI != (CUI{Mode: CUIFixed, Value: "alice@example.com"}) {
		t.Errorf("fixed = %+v", got.CUI)
	}
	if got := members("alice@example.com"); len(got) != 2 || got[0] != a || got[1] != b {
		t.Errorf("索引 = %v", got)
	}
	// 値を付け替えると、前の値の索引から外れる
	set(a, CUI{Mode: CUIFixed, Value: "bob"})
	if got := members("alice@example.com"); len(got) != 1 || got[0] != b {
		t.Errorf("付け替えの後の前の値 = %v", got)
	}
	if got := members("bob"); len(got) != 1 || got[0] != a {
		t.Errorf("付け替えの後の新しい値 = %v", got)
	}
	// rotate に戻すと索引から外れ、項目も消える
	set(a, CUI{Mode: CUIRotate})
	if got, _ := s.Get(ctx, a); got.CUI != (CUI{Mode: CUIRotate}) {
		t.Errorf("rotate に戻した後 = %+v", got.CUI)
	}
	if len(members("bob")) != 0 || mr.Exists(CUIFixedKey("bob")) {
		t.Error("rotate に戻しても索引が残った")
	}
	// ルールだけの変更では CUI の設定は変わらない
	rules := []Rule{{TenantID: 7, NasID: "*", SSIDs: []string{"*"}}}
	if err := s.Update(ctx, b, Patch{Rules: &rules}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, b); got.CUI.Value != "alice@example.com" {
		t.Errorf("ルールの変更で CUI が変わった: %+v", got.CUI)
	}
	// 削除で索引から外れる
	if _, _, err := s.SetState(ctx, b, StateInactive); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, b); err != nil {
		t.Fatal(err)
	}
	if len(members("alice@example.com")) != 0 {
		t.Error("削除しても索引が残った")
	}
	// 形の違う設定は断る（値の形は呼び出し側で確かめるが、方式と値の組み合わせはここでも見る）
	for _, bad := range []CUI{{Mode: CUIFixed}, {Mode: CUIRotate, Value: "x"}, {Mode: "other"}, {}} {
		if err := s.Update(ctx, a, Patch{CUI: &bad}); err == nil {
			t.Errorf("%+v を受けた", bad)
		}
	}
	// terminated の加入者は変えられない
	if _, _, err := s.SetState(ctx, a, StateTerminated); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(ctx, a, Patch{CUI: &CUI{Mode: CUIFixed, Value: "x"}}); !errors.Is(err, ErrTerminated) {
		t.Errorf("terminated: %v", err)
	}
}

func TestFixedCUILimit(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := t.Context()
	for i := range 5 {
		imsi := fmt.Sprintf("44010000000000%d", i)
		if err := s.Create(ctx, testSub(imsi, "vecgen")); err != nil {
			t.Fatal(err)
		}
		if err := s.Update(ctx, imsi, Patch{CUI: &CUI{Mode: CUIFixed, Value: "shared"}}); err != nil {
			t.Fatal(err)
		}
	}
	imsis, total, err := s.FixedCUI(ctx, "shared", 3)
	if err != nil || total != 5 || len(imsis) != 3 || imsis[0] != "440100000000000" {
		t.Errorf("got %v %d %v", imsis, total, err)
	}
}

// 索引に残った IMSI（加入者がいない、設定が違う）は返さない。
func TestFixedCUISkipsStale(t *testing.T) {
	s, mr := newTestStore(t)
	ctx := t.Context()
	const a, b = "440100000000001", "440100000000002"
	for _, i := range []string{a, b} {
		if err := s.Create(ctx, testSub(i, "vecgen")); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Update(ctx, a, Patch{CUI: &CUI{Mode: CUIFixed, Value: "alice"}}); err != nil {
		t.Fatal(err)
	}
	// 索引だけに残った IMSI: いない加入者と、設定が rotate の加入者
	if _, err := mr.SAdd(CUIFixedKey("alice"), "440100000000009", b); err != nil {
		t.Fatal(err)
	}
	imsis, total, err := s.FixedCUI(ctx, "alice", 10)
	if err != nil || total != 1 || len(imsis) != 1 || imsis[0] != a {
		t.Errorf("got %v %d %v", imsis, total, err)
	}
}

// テナントで絞ると、ルールにそのテナントを持つ加入者だけを返す（同じ値をほかのテナントの加入者が持っていても混ざらない）。
func TestFixedCUIForTenant(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := t.Context()
	const a, b = "440100000000001", "440100000000002"
	if err := s.Create(ctx, testSub(a, "vecgen")); err != nil { // テナント 42
		t.Fatal(err)
	}
	other := testSub(b, "vecgen")
	other.Rules = []Rule{{TenantID: 7, NasID: "*", SSIDs: []string{"*"}}}
	if err := s.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	for _, i := range []string{a, b} {
		if err := s.Update(ctx, i, Patch{CUI: &CUI{Mode: CUIFixed, Value: "alice"}}); err != nil {
			t.Fatal(err)
		}
	}
	for tenant, want := range map[int64]string{42: a, 7: b} {
		imsis, total, err := s.FixedCUIForTenant(ctx, "alice", tenant, 10)
		if err != nil || total != 1 || len(imsis) != 1 || imsis[0] != want {
			t.Errorf("テナント %d: %v %d %v", tenant, imsis, total, err)
		}
	}
	if imsis, total, _ := s.FixedCUIForTenant(ctx, "alice", 99, 10); total != 0 || len(imsis) != 0 {
		t.Errorf("テナント 99: %v %d", imsis, total)
	}
	if _, total, _ := s.FixedCUI(ctx, "alice", 10); total != 2 {
		t.Errorf("絞らないとき total = %d", total)
	}
}

func TestTenants(t *testing.T) {
	sub := Subscriber{Rules: []Rule{{TenantID: 7}, {TenantID: 3}, {TenantID: 7}}}
	if got := sub.Tenants(); len(got) != 2 || got[0] != 7 || got[1] != 3 {
		t.Errorf("got %v", got)
	}
}
