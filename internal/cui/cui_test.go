package cui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oyaguma3/aka-radius/internal/pseudonym"
)

const (
	testKey1 = "1=000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	testKey2 = "2=ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
	testIMSI = "440109999100001"
)

func ring(t *testing.T, lines ...string) *Keyring {
	t.Helper()
	k, err := Parse(strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

var jst = time.FixedZone("JST", 9*3600)

func TestRotating_SameWithinPeriodAndScope(t *testing.T) {
	k := ring(t, testKey1)
	scope := Scope{TenantID: 42}
	at := time.Date(2027, 1, 2, 0, 0, 0, 0, jst)
	v1, p1, err := k.Rotating(testIMSI, scope, at, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(v1) != RotatingLength || v1[0] != RotatingPrefix || ValidFixed(v1) || !IsRotatingForm(v1) {
		t.Fatalf("値の形が違う: %q", v1)
	}
	// 期間は日本時間の 0 時から 24 時間
	if !p1.Start.Equal(at) || !p1.End().Equal(at.Add(24*time.Hour)) {
		t.Fatalf("期間が違う: %v〜%v", p1.Start, p1.End())
	}
	// 同じ期間の終わりの直前まで同じ値
	v2, _, _ := k.Rotating(testIMSI, scope, at.Add(24*time.Hour-time.Second), 24*time.Hour)
	if v2 != v1 {
		t.Errorf("同じ期間で値が変わった: %q %q", v1, v2)
	}
	// 次の期間は別の値
	v3, p3, _ := k.Rotating(testIMSI, scope, at.Add(24*time.Hour), 24*time.Hour)
	if v3 == v1 || !p3.Start.Equal(at.Add(24*time.Hour)) {
		t.Errorf("次の期間で値が変わらない: %q（期間 %v）", v3, p3.Start)
	}
	// 範囲（テナント、Operator-Name）か加入者が違えば別の値
	for name, other := range map[string]func() (string, Period, error){
		"テナント": func() (string, Period, error) { return k.Rotating(testIMSI, Scope{TenantID: 43}, at, 24*time.Hour) },
		"Operator-Name": func() (string, Period, error) {
			return k.Rotating(testIMSI, Scope{TenantID: 42, OperatorName: "1example.net"}, at, 24*time.Hour)
		},
		"加入者": func() (string, Period, error) { return k.Rotating("440109999100002", scope, at, 24*time.Hour) },
	} {
		if v, _, err := other(); err != nil || v == v1 {
			t.Errorf("%s が違うのに同じ値: %q（err %v）", name, v, err)
		}
	}
}

func TestDecode_RoundTrip(t *testing.T) {
	k := ring(t, testKey1)
	scope := Scope{TenantID: 42, OperatorName: "1example.net"}
	at := time.Date(2027, 1, 2, 13, 30, 0, 0, jst)
	for _, length := range []time.Duration{2 * time.Hour, 24 * time.Hour, 7 * 24 * time.Hour, 31 * 24 * time.Hour} {
		v, p, err := k.Rotating(testIMSI, scope, at, length)
		if err != nil {
			t.Fatal(err)
		}
		if p.Start.After(at) || !p.End().After(at) {
			t.Errorf("%v: 期間 %v〜%v が今を含まない", length, p.Start, p.End())
		}
		// 期間が過ぎた後でも戻せる
		d, err := k.Decode(v, at.Add(400*24*time.Hour))
		if err != nil {
			t.Fatalf("%v: %v", length, err)
		}
		if d.IMSI != testIMSI || !d.Period.Start.Equal(p.Start) || d.Period.Length != length || d.Indicator != 1 {
			t.Errorf("%v: 戻した値が違う: %+v", length, d)
		}
		if !d.InScope(scope) {
			t.Errorf("%v: 範囲が合わない", length)
		}
		for _, other := range []Scope{{TenantID: 43, OperatorName: "1example.net"}, {TenantID: 42}, {TenantID: 42, OperatorName: "1example.org"}} {
			if d.InScope(other) {
				t.Errorf("%v: 別の範囲 %+v に合った", length, other)
			}
		}
	}
}

// 期間の設定を変えた後も、前の値は前の期間のまま戻せる（期間の長さを値に入れている）。
func TestDecode_KeepsOldPeriodLength(t *testing.T) {
	k := ring(t, testKey1)
	at := time.Date(2027, 1, 2, 13, 0, 0, 0, jst)
	v, _, _ := k.Rotating(testIMSI, Scope{TenantID: 1}, at, 24*time.Hour)
	d, err := k.Decode(v, at)
	if err != nil || d.Period.Length != 24*time.Hour {
		t.Fatalf("got %+v %v", d, err)
	}
	if want := time.Date(2027, 1, 2, 0, 0, 0, 0, jst); !d.Period.Start.Equal(want) {
		t.Errorf("始まり %v, want %v", d.Period.Start, want)
	}
}

func TestDecode_Errors(t *testing.T) {
	k := ring(t, testKey1)
	at := time.Date(2027, 1, 2, 13, 0, 0, 0, jst)
	v, _, _ := k.Rotating(testIMSI, Scope{TenantID: 1}, at, 24*time.Hour)

	for _, bad := range []string{"", "abc", v[1:], "x" + v[1:], v + "A", "~" + strings.Repeat("!", 22)} {
		if _, err := k.Decode(bad, at); !errors.Is(err, ErrNotRotating) {
			t.Errorf("%q: got %v, want ErrNotRotating", bad, err)
		}
	}
	// 別の鍵（同じ印）では戻せない
	other := ring(t, "1=ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100")
	if _, err := other.Decode(v, at); !errors.Is(err, ErrInvalid) {
		t.Errorf("別の鍵: got %v, want ErrInvalid", err)
	}
	// 鍵の印に当たる鍵がない
	if _, err := ring(t, testKey2).Decode(v, at); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("鍵なし: got %v, want ErrUnknownKey", err)
	}
	// 1 文字変えると戻せない（でたらめな値が IMSI に戻る割合はごく小さい）
	valid := 0
	for i := 1; i < len(v); i++ {
		for _, c := range "ABab01-_" {
			if byte(c) == v[i] {
				continue
			}
			if _, err := k.Decode(v[:i]+string(c)+v[i+1:], at); err == nil {
				valid++
			}
		}
	}
	if valid != 0 {
		t.Errorf("変えた値が %d 個戻った", valid)
	}
	// 期間の始まりが先の値は受けない
	if _, err := k.Decode(v, at.Add(-48*time.Hour)); !errors.Is(err, ErrInvalid) {
		t.Errorf("先の期間: got %v, want ErrInvalid", err)
	}
}

// 鍵を足すと新しい鍵で作り、前の鍵の値も戻せる。
func TestKeyGenerations(t *testing.T) {
	old := ring(t, testKey1)
	at := time.Date(2027, 1, 2, 13, 0, 0, 0, jst)
	v1, _, _ := old.Rotating(testIMSI, Scope{TenantID: 1}, at, 24*time.Hour)

	both := ring(t, testKey1, testKey2)
	if both.Count() != 2 || both.Issuing() != 2 {
		t.Fatalf("count %d issuing %d", both.Count(), both.Issuing())
	}
	v2, _, _ := both.Rotating(testIMSI, Scope{TenantID: 1}, at, 24*time.Hour)
	if v2 == v1 {
		t.Error("鍵を足しても値が変わらない")
	}
	for _, v := range []string{v1, v2} {
		if d, err := both.Decode(v, at); err != nil || d.IMSI != testIMSI {
			t.Errorf("%q: %+v %v", v, d, err)
		}
	}
}

// 仮名の鍵と同じファイルを置かれても、仮名と CUI は別の鍵になる（仮名として読めない）。
func TestKeySeparationFromPseudonym(t *testing.T) {
	k := ring(t, testKey1)
	pk, err := pseudonym.Parse(strings.NewReader(testKey1))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2027, 1, 2, 13, 0, 0, 0, jst)
	v, _, _ := k.Rotating(testIMSI, Scope{TenantID: 1}, at, 24*time.Hour)
	// 同じ鍵をそのまま使うと、CUI の値のブロックは仮名の鍵で IMSI に戻せてしまう（発行の時刻が先に見えるだけ）。
	// 遠い先の時刻で読んでも戻せないことで、別の鍵になっていることを確かめる
	if _, err := pk.Open("2"+v[1:], at.AddDate(300, 0, 0), 0); err == nil {
		t.Error("CUI の値が仮名として読めた")
	}
	p, _ := pk.Issue(pseudonym.PrefixAKA, testIMSI, at)
	if _, err := k.Decode("~"+p[1:], at); err == nil {
		t.Error("仮名が CUI として読めた")
	}
}

func TestPeriodAt(t *testing.T) {
	tests := []struct {
		now    time.Time
		length time.Duration
		start  time.Time
	}{
		{time.Date(2027, 1, 2, 0, 0, 0, 0, jst), 24 * time.Hour, time.Date(2027, 1, 2, 0, 0, 0, 0, jst)},
		{time.Date(2027, 1, 2, 23, 59, 59, 0, jst), 24 * time.Hour, time.Date(2027, 1, 2, 0, 0, 0, 0, jst)},
		{time.Date(2027, 1, 1, 15, 0, 0, 0, time.UTC), 24 * time.Hour, time.Date(2027, 1, 2, 0, 0, 0, 0, jst)},
		{time.Date(2027, 1, 2, 13, 30, 0, 0, jst), 2 * time.Hour, time.Date(2027, 1, 2, 12, 0, 0, 0, jst)},
		{time.Date(2027, 1, 2, 13, 30, 0, 0, jst), 12 * time.Hour, time.Date(2027, 1, 2, 12, 0, 0, 0, jst)},
	}
	for _, tt := range tests {
		if got := PeriodAt(tt.now, tt.length); !got.Start.Equal(tt.start) {
			t.Errorf("PeriodAt(%v, %v) = %v, want %v", tt.now, tt.length, got.Start, tt.start)
		}
	}
}

func TestValidFixedAndPeriod(t *testing.T) {
	for _, ok := range []string{"a", "user-01", "alice@example.com", "A.b_c-9", strings.Repeat("x", 64)} {
		if !ValidFixed(ok) {
			t.Errorf("%q を受けない", ok)
		}
	}
	for _, bad := range []string{"", strings.Repeat("x", 65), "~abc", "a b", "日本語", "a/b", "a:b", "a\n"} {
		if ValidFixed(bad) {
			t.Errorf("%q を受けた", bad)
		}
	}
	for d, want := range map[time.Duration]bool{
		time.Hour: false, 2 * time.Hour: true, 90 * time.Minute: false, 24 * time.Hour: true,
		31 * 24 * time.Hour: true, 31*24*time.Hour + time.Hour: false, 0: false,
	} {
		if ValidPeriod(d) != want {
			t.Errorf("ValidPeriod(%v) = %v", d, !want)
		}
	}
	if _, _, err := ring(t, testKey1).Rotating(testIMSI, Scope{}, time.Now(), time.Hour); err == nil {
		t.Error("短すぎる期間を受けた")
	}
}

func TestLoadInto(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "keys")
	keys := &Holder{}
	// ファイルがなくても続ける（鍵は入らない）
	if !LoadInto(keys, file, true, "CUI_KEYS_LOADED") || keys.Current() != nil {
		t.Fatal("ファイルがないときに続けない")
	}
	if err := os.WriteFile(file, []byte("# cui\n"+testKey1+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !LoadInto(keys, file, true, "CUI_KEYS_LOADED") || keys.Current() == nil || keys.Current().Issuing() != 1 {
		t.Fatal("鍵を読めない")
	}
	// 壊れたファイルは false を返し、前の鍵のまま
	if err := os.WriteFile(file, []byte("1=zz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if LoadInto(keys, file, true, "CUI_KEYS_RELOADED") || keys.Current() == nil {
		t.Fatal("壊れたファイルで前の鍵を保たない")
	}
	// 鍵が 1 行もないファイル（置いただけ）は、鍵なしと同じに続ける（前の鍵のまま）
	if err := os.WriteFile(file, []byte("# まだ鍵を足していない\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !LoadInto(keys, file, true, "CUI_KEYS_RELOADED") || keys.Current() == nil {
		t.Fatal("鍵が 1 行もないファイルで続けない")
	}
	if fresh := (&Holder{}); !LoadInto(fresh, file, true, "CUI_KEYS_LOADED") || fresh.Current() != nil {
		t.Fatal("鍵が 1 行もないファイルを、鍵なしとして扱わない")
	}
	// nil の入れ物は nil を返す
	var none *Holder
	if none.Current() != nil {
		t.Fatal("nil の入れ物が鍵を返した")
	}
}
