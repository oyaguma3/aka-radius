package main

import (
	"strings"
	"testing"

	"github.com/oyaguma3/aka-radius/internal/reauth"
)

func TestReauthClearCommand(t *testing.T) {
	const imsi = "440109999200001"
	mr, dir := setValkey(t)
	_ = mr.Set(reauth.IMSIKey(imsi), "4abc")
	mr.HSet(reauth.Key("4abc"), "imsi", imsi)
	if _, err := mr.ZAdd(reauth.IndexKey, 1, imsi); err != nil {
		t.Fatal(err)
	}

	out := setIO(t, "")
	if err := reauthCommand(t.Context(), []string{"clear", "-imsi", imsi, "-operator", "alice"}); err != nil {
		t.Fatal(err)
	}
	if mr.Exists(reauth.IMSIKey(imsi)) || mr.Exists(reauth.Key("4abc")) || mr.Exists(reauth.IndexKey) || !strings.Contains(out.String(), "cleared") {
		t.Fatalf("the context was left, or the output is wrong: %q", out.String())
	}
	// 文脈がなくても誤りにしない
	out.Reset()
	if err := reauthCommand(t.Context(), []string{"clear", "-imsi", imsi}); err != nil || !strings.Contains(out.String(), "no re-authentication context") {
		t.Fatalf("second clear: %v %q", err, out.String())
	}
	lines := auditLines(t, dir)
	cleared := func(i int) any { d, _ := lines[i]["detail"].(map[string]any); return d["cleared"] }
	if len(lines) != 2 || lines[0]["action"] != "subscriber.reauth.clear" || lines[0]["operator"] != "alice" || lines[0]["mgmtClient"] != "cli" ||
		lines[0]["target"] != imsi || cleared(0) != true || cleared(1) != false {
		t.Fatalf("audit = %v", lines)
	}

	for _, args := range [][]string{nil, {"list"}, {"clear"}, {"clear", "-imsi", "123"}, {"clear", "-imsi", imsi, "extra"}} {
		if err := reauthCommand(t.Context(), args); err == nil {
			t.Errorf("args %v: err = nil", args)
		}
	}
}
