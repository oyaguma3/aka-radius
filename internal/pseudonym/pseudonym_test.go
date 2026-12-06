package pseudonym

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	testIMSI = "440109999200001"
	keyA     = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	keyB     = "ff0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
)

var testNow = time.Date(2026, 12, 6, 15, 30, 0, 0, time.UTC)

func ring(t *testing.T, file string) *Keyring {
	t.Helper()
	k, err := Parse(strings.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestIssueAndOpen(t *testing.T) {
	k := ring(t, "# 仮名の鍵\n3="+keyA+"\n\n7="+keyB+"\n")
	if k.Count() != 2 || k.Issuing() != 7 {
		t.Fatalf("count = %d, issuing = %d", k.Count(), k.Issuing())
	}
	seen := map[string]bool{}
	for _, prefix := range []byte{PrefixAKA, PrefixAKAPrime} {
		for range 50 {
			p, err := k.Issue(prefix, testIMSI, testNow)
			if err != nil {
				t.Fatal(err)
			}
			if len(p) != Length || p[0] != prefix || strings.ContainsAny(p, "+/=@") {
				t.Fatalf("pseudonym = %q", p)
			}
			if seen[p[1:]] {
				t.Fatalf("the same pseudonym was issued twice: %q", p)
			}
			seen[p[1:]] = true
			got, err := k.Open(p, testNow.Add(10*time.Minute), 24*time.Hour)
			if err != nil {
				t.Fatalf("Open(%q): %v", p, err)
			}
			if got.IMSI != testIMSI || got.Indicator != 7 || !got.IssuedAt.Equal(testNow.Truncate(time.Hour)) {
				t.Fatalf("opened = %+v", got)
			}
		}
	}
}

// 古い世代の鍵で発行した仮名は、その鍵が残っている間は読める。鍵を外すと ErrUnknownKey になる。
func TestKeyGenerations(t *testing.T) {
	old := ring(t, "3="+keyA)
	p, err := old.Issue(PrefixAKA, testIMSI, testNow)
	if err != nil {
		t.Fatal(err)
	}
	both := ring(t, "3="+keyA+"\n4="+keyB)
	if got, err := both.Open(p, testNow, 0); err != nil || got.IMSI != testIMSI || got.Indicator != 3 {
		t.Fatalf("opened = %+v, %v", got, err)
	}
	if _, err := ring(t, "4="+keyB).Open(p, testNow, 0); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("err = %v, want ErrUnknownKey", err)
	}
	// 同じ印で鍵だけが違えば、戻した平文が IMSI の形にならない
	if _, err := ring(t, "3="+keyB).Open(p, testNow, 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

func TestOpenRejects(t *testing.T) {
	k := ring(t, "0="+keyA)
	p, err := k.Issue(PrefixAKA, testIMSI, testNow)
	if err != nil {
		t.Fatal(err)
	}
	flipped := []byte(p)
	if flipped[10] == 'A' {
		flipped[10] = 'B'
	} else {
		flipped[10] = 'A'
	}
	tests := []struct {
		name   string
		in     string
		now    time.Time
		maxAge time.Duration
		want   error
	}{
		{"期限の内", p, testNow.Add(47 * time.Hour), 48 * time.Hour, nil},
		{"期限切れ", p, testNow.Add(49 * time.Hour), 48 * time.Hour, ErrExpired},
		{"期限なし", p, testNow.Add(10000 * time.Hour), 0, nil},
		{"発行の時刻が先", p, testNow.Add(-3 * time.Hour), 0, ErrInvalid},
		{"1 文字を変えた", string(flipped), testNow, 0, ErrInvalid},
		{"短い", p[:Length-1], testNow, 0, ErrNotPseudonym},
		{"長い", p + "A", testNow, 0, ErrNotPseudonym},
		{"先頭が再認証 ID", "4" + p[1:], testNow, 0, ErrNotPseudonym},
		{"base64url でない文字", p[:5] + "+" + p[6:], testNow, 0, ErrNotPseudonym},
		{"hostapd の形（16 進 20 桁）", "2" + strings.Repeat("ab", 10), testNow, 0, ErrNotPseudonym},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := k.Open(tt.in, tt.now, tt.maxAge)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			// 期限切れは鍵では戻せているので、誰の仮名かを返す（ログ用）。ほかの誤りでは何も返さない
			wantIMSI := ""
			if err == nil || errors.Is(err, ErrExpired) {
				wantIMSI = testIMSI
			}
			if got.IMSI != wantIMSI {
				t.Errorf("IMSI = %q, want %q", got.IMSI, wantIMSI)
			}
		})
	}
}

// でたらめな 22 文字は、まず IMSI の形にならない（埋めの 4 ビットと 15 桁の数字）。
func TestOpenRandomStrings(t *testing.T) {
	k := ring(t, "0="+keyA)
	other := ring(t, "0="+keyB)
	accepted := 0
	for range 2000 {
		p, err := other.Issue(PrefixAKA, testIMSI, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := k.Open(p, testNow, 0); err == nil {
			accepted++
		}
	}
	if accepted > 1 {
		t.Fatalf("%d of 2000 pseudonyms made with another key were accepted", accepted)
	}
}

func TestIssueRejectsBadIMSI(t *testing.T) {
	k := ring(t, "0="+keyA)
	for _, imsi := range []string{"", "44010999920000", "4401099992000012", "44010999920000a"} {
		if _, err := k.Issue(PrefixAKA, imsi, testNow); err == nil {
			t.Errorf("Issue(%q) = nil error", imsi)
		}
	}
	if _, err := k.Issue('4', testIMSI, testNow); err == nil {
		t.Error("Issue with the re-authentication prefix = nil error")
	}
}

func TestParseErrors(t *testing.T) {
	for name, file := range map[string]string{
		"空":          "# 鍵なし\n",
		"= がない":      keyA,
		"印が範囲の外":     "16=" + keyA,
		"印が数でない":     "a=" + keyA,
		"鍵が短い":       "0=" + keyA[:62],
		"鍵が 16 進でない": "0=" + strings.Repeat("zz", 32),
		"印が重なる":      "1=" + keyA + "\n1=" + keyB,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(file)); err == nil {
				t.Fatal("err = nil")
			} else if strings.Contains(err.Error(), keyA[:16]) {
				t.Fatalf("the error contains the key: %v", err)
			}
		})
	}
}

func TestGenerateLine(t *testing.T) {
	line, err := GenerateLine(5)
	if err != nil {
		t.Fatal(err)
	}
	k := ring(t, line)
	if k.Issuing() != 5 {
		t.Fatalf("issuing = %d", k.Issuing())
	}
	if _, err := GenerateLine(16); err == nil {
		t.Fatal("GenerateLine(16) = nil error")
	}
}
