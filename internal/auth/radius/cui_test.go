package radius

import (
	"strings"
	"testing"

	"layeh.com/radius"
	"layeh.com/radius/rfc4372"
	"layeh.com/radius/rfc5580"
)

func TestHasChargeableUserIdentity(t *testing.T) {
	p := radius.New(radius.CodeAccessRequest, []byte("secret"))
	if HasChargeableUserIdentity(p) {
		t.Error("CUI がないのに true")
	}
	// NAS は値が NUL 1 オクテットの CUI で求める。前に受け取った値を付けてくることもある（値は問わない）
	for _, v := range [][]byte{{0}, []byte("~abc"), []byte("alice")} {
		p := radius.New(radius.CodeAccessRequest, []byte("secret"))
		_ = rfc4372.ChargeableUserIdentity_Set(p, v)
		if !HasChargeableUserIdentity(p) {
			t.Errorf("値 %q の CUI を見落とした", v)
		}
	}
}

func TestGetOperatorName(t *testing.T) {
	tests := []struct {
		value []byte
		want  string
	}{
		{nil, ""},
		{[]byte("1example.net"), "1example.net"},
		{[]byte("4WBA:EXAMPLE:JP"), "4WBA:EXAMPLE:JP"},
		{[]byte("has space"), ""},
		{[]byte("nul\x00"), ""},
		{[]byte("日本語"), ""},
		{[]byte(strings.Repeat("x", 253)), strings.Repeat("x", 253)},
	}
	for _, tt := range tests {
		p := radius.New(radius.CodeAccessRequest, []byte("secret"))
		if tt.value != nil {
			_ = rfc5580.OperatorName_Set(p, tt.value)
		}
		if got := GetOperatorName(p); got != tt.want {
			t.Errorf("GetOperatorName(%q) = %q, want %q", tt.value, got, tt.want)
		}
	}
}

func TestBuildAccessAccept_CUI(t *testing.T) {
	secret := []byte("secret")
	req := newTestRequest(secret)
	msk := make([]byte, 64)

	resp := BuildAccessAccept(req, secret, &AcceptParams{EAPMessage: []byte{3, 1, 0, 4}, MSK: msk, SessionID: "s", CUI: "~0123456789abcdefghijkl"})
	if got := rfc4372.ChargeableUserIdentity_GetString(resp); got != "~0123456789abcdefghijkl" {
		t.Errorf("CUI = %q", got)
	}
	// 空なら付けない
	resp = BuildAccessAccept(req, secret, &AcceptParams{EAPMessage: []byte{3, 1, 0, 4}, MSK: msk, SessionID: "s"})
	if _, err := rfc4372.ChargeableUserIdentity_Lookup(resp); err == nil {
		t.Error("CUI が空なのに属性を付けた")
	}
}
