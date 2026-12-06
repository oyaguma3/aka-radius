package auth

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oyaguma3/aka-radius/internal/auth/config"
	"github.com/oyaguma3/aka-radius/internal/pseudonym"
)

// 仮名の鍵の読み込み: 仮名を渡す設定で鍵がなければ失敗（起動しない）、渡さない設定なら鍵なしで動く。読み直しの失敗では前の鍵が残る。
func TestLoadPseudonymKeys(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "keys")
	line, err := pseudonym.GenerateLine(4)
	if err != nil {
		t.Fatal(err)
	}
	cfg := func(issue config.IdentityIssue) *config.Config {
		return &config.Config{IdentityIssue: issue, PseudonymKeysFile: file}
	}

	keys := &pseudonym.Holder{}
	if !loadPseudonymKeys(cfg(config.IssueNone), keys, "PSEUDONYM_KEYS_LOADED") || keys.Current() != nil {
		t.Fatal("issue none without the file: want ok without keys")
	}
	if !loadPseudonymKeys(cfg(config.IssueReauth), keys, "PSEUDONYM_KEYS_LOADED") {
		t.Fatal("issue reauth without the file: want ok")
	}
	for _, issue := range []config.IdentityIssue{config.IssuePseudonym, config.IssueBoth} {
		if loadPseudonymKeys(cfg(issue), keys, "PSEUDONYM_KEYS_LOADED") {
			t.Fatalf("issue %s without the file: want failure", issue)
		}
	}

	if err := os.WriteFile(file, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !loadPseudonymKeys(cfg(config.IssueBoth), keys, "PSEUDONYM_KEYS_LOADED") || keys.Current() == nil || keys.Current().Issuing() != 4 {
		t.Fatal("with the file: want keys with the issuing indicator 4")
	}
	loaded := keys.Current()

	// 読み直しで壊れたファイル・消えたファイルに当たっても、前の鍵のまま続ける
	if err := os.WriteFile(file, []byte("broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if loadPseudonymKeys(cfg(config.IssueNone), keys, "PSEUDONYM_KEYS_RELOADED") || keys.Current() != loaded {
		t.Fatal("a broken file: want failure and the previous keys")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if !loadPseudonymKeys(cfg(config.IssueNone), keys, "PSEUDONYM_KEYS_RELOADED") || keys.Current() != loaded {
		t.Fatal("a removed file with issue none: want ok and the previous keys")
	}
	if loadPseudonymKeys(cfg(config.IssuePseudonym), keys, "PSEUDONYM_KEYS_RELOADED") || keys.Current() != loaded {
		t.Fatal("a removed file with issue pseudonym: want failure and the previous keys")
	}
}
