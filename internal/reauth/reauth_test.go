package reauth

import (
	"bytes"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/oyaguma3/aka-radius/internal/pseudonym"
	"github.com/redis/go-redis/v9"
)

var testNow = time.Unix(1796540000, 0)

const (
	keyA = "1=000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	keyB = "2=ff0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	imsi = "440109999200001"
)

func holder(t *testing.T, file string) *pseudonym.Holder {
	t.Helper()
	k, err := pseudonym.Parse(strings.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	h := &pseudonym.Holder{}
	h.Store(k)
	return h
}

func newStore(t *testing.T) (*Store, *miniredis.Miniredis, *pseudonym.Holder) {
	t.Helper()
	mr := miniredis.RunT(t)
	h := holder(t, keyA)
	return NewStore(redis.NewClient(&redis.Options{Addr: mr.Addr()}), h), mr, h
}

func sample(id string, eapType uint8) Context {
	c := Context{
		ID: id, IMSI: imsi, EAPType: eapType,
		KEncr: bytes.Repeat([]byte{0x11}, 16), Counter: 3, Count: 2, TenantID: 42, RuleIndex: 1,
		FullAuthAt: time.Unix(1796500000, 0),
	}
	if eapType == eapTypeAKAPrime {
		c.ReauthKey, c.KAut = bytes.Repeat([]byte{0x22}, 32), bytes.Repeat([]byte{0x33}, 32)
	} else {
		c.ReauthKey, c.KAut = bytes.Repeat([]byte{0x22}, 20), bytes.Repeat([]byte{0x33}, 16)
	}
	return c
}

func same(a, b Context) bool {
	return a.ID == b.ID && a.IMSI == b.IMSI && a.EAPType == b.EAPType && bytes.Equal(a.ReauthKey, b.ReauthKey) &&
		bytes.Equal(a.KEncr, b.KEncr) && bytes.Equal(a.KAut, b.KAut) && a.Counter == b.Counter && a.Count == b.Count &&
		a.TenantID == b.TenantID && a.RuleIndex == b.RuleIndex && a.FullAuthAt.Equal(b.FullAuthAt)
}

func TestNewID(t *testing.T) {
	a, err := NewID(PrefixAKA, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewID(PrefixAKAPrime, rand.Reader)
	if len(a) != IDLength || a[0] != '4' || len(b) != IDLength || b[0] != '8' || a[1:] == b[1:] || strings.ContainsAny(a+b, "+/=@") {
		t.Fatalf("ids = %q, %q", a, b)
	}
}

func TestPutTake(t *testing.T) {
	for _, eapType := range []uint8{eapTypeAKA, eapTypeAKAPrime} {
		s, mr, _ := newStore(t)
		want := sample("4first", eapType)
		if err := s.Put(t.Context(), want, time.Hour, testNow); err != nil {
			t.Fatal(err)
		}
		if ttl := mr.TTL(Key("4first")); ttl != time.Hour || mr.TTL(IMSIKey(imsi)) != time.Hour {
			t.Fatalf("ttl = %v", ttl)
		}
		// 鍵は Valkey に平文で入らない
		if raw := mr.HGet(Key("4first"), "keys"); strings.Contains(raw, "IiIi") || len(raw) < 80 {
			t.Fatalf("keys field = %q", raw)
		}
		got, err := s.Take(t.Context(), "4first")
		if err != nil || !same(got, want) {
			t.Fatalf("took %+v, %v", got, err)
		}
		// 1 回で使い切り
		if _, err := s.Take(t.Context(), "4first"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("second take: err = %v, want ErrNotFound", err)
		}
		if mr.Exists(IMSIKey(imsi)) {
			t.Fatal("the IMSI key was left")
		}
	}
}

// IMSI ごとに 1 つ。新しい文脈を置くと前の文脈は消える。
func TestPutReplaces(t *testing.T) {
	s, mr, _ := newStore(t)
	if err := s.Put(t.Context(), sample("4old", eapTypeAKA), time.Hour, testNow); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(t.Context(), sample("4new", eapTypeAKA), 30*time.Minute, testNow); err != nil {
		t.Fatal(err)
	}
	if mr.Exists(Key("4old")) {
		t.Fatal("the old context was left")
	}
	if got, _ := mr.Get(IMSIKey(imsi)); got != "4new" {
		t.Fatalf("imsi key = %q", got)
	}
	// 古い ID を取り出そうとしても、新しい文脈は消えない
	if _, err := s.Take(t.Context(), "4old"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.Take(t.Context(), "4new"); err != nil {
		t.Fatal(err)
	}
}

func TestExpiry(t *testing.T) {
	s, mr, _ := newStore(t)
	if err := s.Put(t.Context(), sample("4a", eapTypeAKA), time.Hour, testNow); err != nil {
		t.Fatal(err)
	}
	mr.FastForward(time.Hour + time.Second)
	if _, err := s.Take(t.Context(), "4a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	// 残りの期限がなければ置かない
	if err := s.Put(t.Context(), sample("4b", eapTypeAKA), 500*time.Millisecond, testNow); err != nil || mr.Exists(Key("4b")) {
		t.Fatalf("put with no time left: err = %v, exists = %v", err, mr.Exists(Key("4b")))
	}
}

func TestDeleteByIMSI(t *testing.T) {
	s, mr, _ := newStore(t)
	if ok, err := s.DeleteByIMSI(t.Context(), imsi); err != nil || ok {
		t.Fatalf("delete nothing: %v, %v", ok, err)
	}
	if err := s.Put(t.Context(), sample("4a", eapTypeAKA), time.Hour, testNow); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DeleteByIMSI(t.Context(), imsi); err != nil || !ok {
		t.Fatalf("delete: %v, %v", ok, err)
	}
	if mr.Exists(Key("4a")) || mr.Exists(IMSIKey(imsi)) {
		t.Fatal("keys were left")
	}
}

// DropScript は、ほかの Lua に足して文脈を消せる。
func TestDropScript(t *testing.T) {
	s, mr, _ := newStore(t)
	if err := s.Put(t.Context(), sample("4a", eapTypeAKA), time.Hour, testNow); err != nil {
		t.Fatal(err)
	}
	script := redis.NewScript(DropScript("KEYS[1]", "ARGV[1]") + "return 7")
	for range 2 { // 2 回目は文脈がないが、誤りにならない
		if n, err := script.Run(t.Context(), s.rdb, []string{IMSIKey(imsi)}, KeyPrefix).Int(); err != nil || n != 7 {
			t.Fatalf("script = %d, %v", n, err)
		}
	}
	if mr.Exists(Key("4a")) || mr.Exists(IMSIKey(imsi)) {
		t.Fatal("keys were left")
	}
}

// 鍵を外した・替えた・Valkey の中身を書き換えた場合は読めず、文脈は残らない。
func TestUnreadable(t *testing.T) {
	t.Run("鍵の世代を外した", func(t *testing.T) {
		s, mr, h := newStore(t)
		if err := s.Put(t.Context(), sample("4a", eapTypeAKA), time.Hour, testNow); err != nil {
			t.Fatal(err)
		}
		h.Store(holder(t, keyB).Current())
		if _, err := s.Take(t.Context(), "4a"); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("err = %v, want ErrUnreadable", err)
		}
		if mr.Exists(Key("4a")) {
			t.Fatal("the context was left")
		}
	})
	t.Run("世代を足した後も読める", func(t *testing.T) {
		s, _, h := newStore(t)
		if err := s.Put(t.Context(), sample("4a", eapTypeAKA), time.Hour, testNow); err != nil {
			t.Fatal(err)
		}
		h.Store(holder(t, keyA+"\n"+keyB).Current())
		if _, err := s.Take(t.Context(), "4a"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("別の ID に写した", func(t *testing.T) {
		s, mr, _ := newStore(t)
		if err := s.Put(t.Context(), sample("4a", eapTypeAKA), time.Hour, testNow); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"imsi", "eap_type", "keys", "counter", "count", "tenant_id", "rule_index", "full_auth_at"} {
			mr.HSet(Key("4copy"), f, mr.HGet(Key("4a"), f))
		}
		if _, err := s.Take(t.Context(), "4copy"); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("err = %v, want ErrUnreadable", err)
		}
	})
	t.Run("鍵がない", func(t *testing.T) {
		mr := miniredis.RunT(t)
		s := NewStore(redis.NewClient(&redis.Options{Addr: mr.Addr()}), &pseudonym.Holder{})
		if err := s.Put(t.Context(), sample("4a", eapTypeAKA), time.Hour, testNow); !errors.Is(err, pseudonym.ErrNoKeys) {
			t.Fatalf("err = %v, want ErrNoKeys", err)
		}
	})
	t.Run("鍵の長さが違う", func(t *testing.T) {
		s, _, _ := newStore(t)
		c := sample("8a", eapTypeAKAPrime)
		c.KAut = c.KAut[:16]
		if err := s.Put(t.Context(), c, time.Hour, testNow); err == nil {
			t.Fatal("err = nil")
		}
	})
}

// 索引は、文脈のある IMSI を数える。使い切り・消去・期限で減る。
func TestCount(t *testing.T) {
	s, mr, _ := newStore(t)
	count := func(now time.Time) int64 {
		t.Helper()
		n, err := s.Count(t.Context(), now)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	put := func(id, imsi string, ttl time.Duration) {
		t.Helper()
		c := sample(id, eapTypeAKA)
		c.IMSI = imsi
		if err := s.Put(t.Context(), c, ttl, testNow); err != nil {
			t.Fatal(err)
		}
	}
	put("4a", "440109999200001", time.Hour)
	put("4b", "440109999200002", time.Hour)
	put("4c", "440109999200003", 10*time.Minute)
	put("4a2", "440109999200001", time.Hour) // 同じ IMSI の置き直しは 1 つのまま
	if got := count(testNow); got != 3 {
		t.Fatalf("count = %d, want 3", got)
	}
	if _, err := s.Take(t.Context(), "4a2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteByIMSI(t.Context(), "440109999200002"); err != nil {
		t.Fatal(err)
	}
	if got := count(testNow); got != 1 {
		t.Fatalf("count = %d, want 1", got)
	}
	// 期限が切れた IMSI は数えない
	if got := count(testNow.Add(11 * time.Minute)); got != 0 {
		t.Fatalf("count = %d, want 0", got)
	}
	// DropScript も索引から外す
	put("4d", "440109999200004", time.Hour)
	script := redis.NewScript(DropScript("KEYS[1]", "ARGV[1]") + "return 1")
	if err := script.Run(t.Context(), s.rdb, []string{IMSIKey("440109999200004")}, KeyPrefix).Err(); err != nil {
		t.Fatal(err)
	}
	if got := count(testNow); got != 0 || mr.Exists(Key("4d")) {
		t.Fatalf("count = %d after the drop script", got)
	}
}
