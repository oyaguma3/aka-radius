package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oyaguma3/aka-radius/internal/cui"
	"github.com/oyaguma3/aka-radius/internal/subscriber"
	"github.com/redis/go-redis/v9"
)

func TestCUIKeyCommand(t *testing.T) {
	out := setIO(t, "")
	if err := cuiKeyCommand(t.Context(), []string{"gen", "-indicator", "2"}); err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(out.String())
	if !strings.HasPrefix(line, "2=") || len(line) != 2+64 {
		t.Fatalf("gen wrote a line of %d characters", len(line))
	}
	file := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(file, []byte("# CUI の鍵\n"+line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := cuiKeyCommand(t.Context(), []string{"check", "-file", file}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "keys: 1") || !strings.Contains(got, "issuing indicator: 2") || strings.Contains(got, line[2:]) {
		t.Fatalf("check wrote %q", got)
	}
	for _, args := range [][]string{nil, {"gen", "-indicator", "16"}, {"check", "-file", filepath.Join(t.TempDir(), "none")}, {"rotate"}} {
		if err := cuiKeyCommand(t.Context(), args); err == nil {
			t.Errorf("args %v: err = nil", args)
		}
	}
}

func TestCUIDecodeCommand(t *testing.T) {
	const imsi, key = "440109999200001", "1=101112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f"
	mr, dir := setValkey(t)
	file := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(file, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RADIUS_CUI_KEYS_FILE", file)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), Password: "pw"})
	defer func() { _ = rdb.Close() }()
	subs := subscriber.NewStore(rdb)
	if err := subs.Create(t.Context(), subscriber.Subscriber{IMSI: imsi, State: subscriber.StateActive, SourceID: "vecgen",
		Rules: []subscriber.Rule{{TenantID: 42, NasID: "*", SSIDs: []string{"*"}}}}); err != nil {
		t.Fatal(err)
	}
	ring, err := cui.Parse(strings.NewReader(key))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	plain, period, _ := ring.Rotating(imsi, cui.Scope{TenantID: 42}, now.Add(-48*time.Hour), 24*time.Hour)
	scoped, _, _ := ring.Rotating(imsi, cui.Scope{TenantID: 42, OperatorName: "1example.net"}, now, 24*time.Hour)

	// 回転の値: IMSI と期間と範囲を出し、監査ログに残す
	out := setIO(t, "")
	if err := cuiCommand(t.Context(), []string{"decode", "-cui", plain, "-operator", "alice", "-reason", "ticket 123"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"kind: rotate", "imsi: " + imsi, period.Start.Format(time.RFC3339), "scope: tenant 42", "subscriber exists: true"} {
		if !strings.Contains(got, want) {
			t.Errorf("出力に %q がない: %q", want, got)
		}
	}
	// Operator-Name の付いた値は、指定しなければ範囲を確かめられない
	out.Reset()
	if err := cuiCommand(t.Context(), []string{"decode", "-cui", scoped, "-operator", "alice", "-reason", "r"}); err != nil || !strings.Contains(out.String(), "scope: not confirmed") {
		t.Fatalf("Operator-Name なし: %v %q", err, out.String())
	}
	out.Reset()
	if err := cuiCommand(t.Context(), []string{"decode", "-cui", scoped, "-operator-name", "1example.net", "-operator", "alice", "-reason", "r"}); err != nil ||
		!strings.Contains(out.String(), "scope: tenant 42") {
		t.Fatalf("Operator-Name あり: %v %q", err, out.String())
	}

	// 固定の値: 今その値を持つ加入者
	if err := subs.Update(t.Context(), imsi, subscriber.Patch{CUI: &subscriber.CUI{Mode: subscriber.CUIFixed, Value: "alice@example.com"}}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := cuiCommand(t.Context(), []string{"decode", "-cui", "alice@example.com", "-operator", "bob", "-reason", "調査"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "kind: fixed") || !strings.Contains(got, "subscribers: 1") || !strings.Contains(got, "imsi: "+imsi) {
		t.Fatalf("固定の値の出力 = %q", got)
	}

	// 戻せない値は誤りにし、それも監査ログに残す
	if err := cuiCommand(t.Context(), []string{"decode", "-cui", "~" + strings.Repeat("A", 22), "-operator", "bob", "-reason", "r"}); err == nil {
		t.Error("戻せない値で誤りにならない")
	}

	// 鍵のファイルがないときも誤りにし、調べようとしたことを監査ログに残す
	if err := cuiCommand(t.Context(), []string{"decode", "-cui", plain, "-operator", "bob", "-reason", "r", "-file", filepath.Join(t.TempDir(), "none")}); err == nil {
		t.Error("鍵のファイルがないのに誤りにならない")
	}

	lines := auditLines(t, dir)
	if len(lines) != 6 {
		t.Fatalf("監査ログ %d 行: %v", len(lines), lines)
	}
	first, _ := lines[0]["detail"].(map[string]any)
	if lines[0]["action"] != "cui.decode" || lines[0]["operator"] != "alice" || lines[0]["mgmtClient"] != "cli" || lines[0]["target"] != plain ||
		first["reason"] != "ticket 123" || first["imsi"] != imsi || first["kind"] != "rotate" || first["tenantId"] != float64(42) {
		t.Errorf("監査ログ（回転）= %v", lines[0])
	}
	if d, _ := lines[2]["detail"].(map[string]any); d["operatorName"] != "1example.net" {
		t.Errorf("監査ログ（Operator-Name）= %v", lines[2])
	}
	if d, _ := lines[3]["detail"].(map[string]any); d["kind"] != "fixed" || d["total"] != float64(1) || lines[3]["operator"] != "bob" {
		t.Errorf("監査ログ（固定）= %v", lines[3])
	}
	if d, _ := lines[4]["detail"].(map[string]any); d["result"] != "not_decodable" {
		t.Errorf("監査ログ（戻せない）= %v", lines[4])
	}
	if d, _ := lines[5]["detail"].(map[string]any); d["result"] != "keys_unavailable" {
		t.Errorf("監査ログ（鍵なし）= %v", lines[5])
	}

	// 操作者と理由は必須。値の形も確かめる（どれも監査ログに残さず、誤りにする）
	for _, args := range [][]string{
		nil, {"encode"},
		{"decode", "-cui", plain, "-reason", "r"},
		{"decode", "-cui", plain, "-operator", "alice"},
		{"decode", "-cui", plain, "-operator", " ", "-reason", "r"},
		{"decode", "-operator", "alice", "-reason", "r"},
		{"decode", "-cui", "a b", "-operator", "alice", "-reason", "r"},
		{"decode", "-cui", plain, "-operator", "alice", "-reason", "r", "-operator-name", "has space"},
		{"decode", "-cui", plain, "-operator", "alice", "-reason", "r", "extra"},
	} {
		if err := cuiCommand(t.Context(), args); err == nil {
			t.Errorf("args %v: err = nil", args)
		}
	}
	if n := len(auditLines(t, dir)); n != 6 {
		t.Errorf("断った要求が監査ログに残った: %d 行", n)
	}
}
