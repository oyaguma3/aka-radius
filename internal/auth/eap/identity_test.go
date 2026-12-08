package eap

import (
	"errors"
	"testing"

	eapaka "github.com/oyaguma3/go-eapaka"
)

func TestParseIdentity_PermanentAKA(t *testing.T) {
	id, err := ParseIdentity("0001010123456789@realm")
	if err != nil {
		t.Fatalf("予期しないエラー: %v", err)
	}
	if id.Type != IdentityTypePermanentAKA {
		t.Errorf("Type: got %d, want %d", id.Type, IdentityTypePermanentAKA)
	}
	if id.IMSI != "001010123456789" {
		t.Errorf("IMSI: got %q, want %q", id.IMSI, "001010123456789")
	}
	if id.Realm != "realm" {
		t.Errorf("Realm: got %q, want %q", id.Realm, "realm")
	}
	if id.EAPType != eapaka.TypeAKA {
		t.Errorf("EAPType: got %d, want %d", id.EAPType, eapaka.TypeAKA)
	}
	if id.Raw != "0001010123456789@realm" {
		t.Errorf("Raw: got %q, want %q", id.Raw, "0001010123456789@realm")
	}
}

func TestParseIdentity_PermanentAKAPrime(t *testing.T) {
	id, err := ParseIdentity("6001010123456789@realm")
	if err != nil {
		t.Fatalf("予期しないエラー: %v", err)
	}
	if id.Type != IdentityTypePermanentAKAPrime {
		t.Errorf("Type: got %d, want %d", id.Type, IdentityTypePermanentAKAPrime)
	}
	if id.IMSI != "001010123456789" {
		t.Errorf("IMSI: got %q, want %q", id.IMSI, "001010123456789")
	}
	if id.EAPType != eapaka.TypeAKAPrime {
		t.Errorf("EAPType: got %d, want %d", id.EAPType, eapaka.TypeAKAPrime)
	}
}

func TestParseIdentity_PseudonymAKA(t *testing.T) {
	id, err := ParseIdentity("2pseudonym@realm")
	if err != nil {
		t.Fatalf("予期しないエラー: %v", err)
	}
	if id.Type != IdentityTypePseudonymAKA {
		t.Errorf("Type: got %d, want %d", id.Type, IdentityTypePseudonymAKA)
	}
	if id.IMSI != "" {
		t.Errorf("IMSI: got %q, want empty", id.IMSI)
	}
	if id.EAPType != eapaka.TypeAKA {
		t.Errorf("EAPType: got %d, want %d", id.EAPType, eapaka.TypeAKA)
	}
}

func TestParseIdentity_PseudonymAKAPrime(t *testing.T) {
	id, err := ParseIdentity("7pseudonym@realm")
	if err != nil {
		t.Fatalf("予期しないエラー: %v", err)
	}
	if id.Type != IdentityTypePseudonymAKAPrime {
		t.Errorf("Type: got %d, want %d", id.Type, IdentityTypePseudonymAKAPrime)
	}
	if id.EAPType != eapaka.TypeAKAPrime {
		t.Errorf("EAPType: got %d, want %d", id.EAPType, eapaka.TypeAKAPrime)
	}
}

func TestParseIdentity_ReauthAKA(t *testing.T) {
	id, err := ParseIdentity("4reauth@realm")
	if err != nil {
		t.Fatalf("予期しないエラー: %v", err)
	}
	if id.Type != IdentityTypeReauthAKA {
		t.Errorf("Type: got %d, want %d", id.Type, IdentityTypeReauthAKA)
	}
	if id.EAPType != eapaka.TypeAKA {
		t.Errorf("EAPType: got %d, want %d", id.EAPType, eapaka.TypeAKA)
	}
}

func TestParseIdentity_ReauthAKAPrime(t *testing.T) {
	id, err := ParseIdentity("8reauth@realm")
	if err != nil {
		t.Fatalf("予期しないエラー: %v", err)
	}
	if id.Type != IdentityTypeReauthAKAPrime {
		t.Errorf("Type: got %d, want %d", id.Type, IdentityTypeReauthAKAPrime)
	}
	if id.EAPType != eapaka.TypeAKAPrime {
		t.Errorf("EAPType: got %d, want %d", id.EAPType, eapaka.TypeAKAPrime)
	}
}

func TestParseIdentity_SIMPermanent(t *testing.T) {
	_, err := ParseIdentity("1001010123456789@realm")
	if !errors.Is(err, ErrUnsupportedIdentity) {
		t.Errorf("got %v, want ErrUnsupportedIdentity", err)
	}
}

func TestParseIdentity_SIMPseudonym(t *testing.T) {
	_, err := ParseIdentity("3pseudonym@realm")
	if !errors.Is(err, ErrUnsupportedIdentity) {
		t.Errorf("got %v, want ErrUnsupportedIdentity", err)
	}
}

func TestParseIdentity_SIMReauth(t *testing.T) {
	_, err := ParseIdentity("5reauth@realm")
	if !errors.Is(err, ErrUnsupportedIdentity) {
		t.Errorf("got %v, want ErrUnsupportedIdentity", err)
	}
}

func TestParseIdentity_MissingRealm(t *testing.T) {
	_, err := ParseIdentity("0001010123456789")
	if !errors.Is(err, ErrMissingRealm) {
		t.Errorf("got %v, want ErrMissingRealm", err)
	}
}

// 永続 ID は、EAP-AKA' でも realm がなければ断る。
func TestParseIdentity_MissingRealmAKAPrime(t *testing.T) {
	_, err := ParseIdentity("6001010123456789")
	if !errors.Is(err, ErrMissingRealm) {
		t.Errorf("got %v, want ErrMissingRealm", err)
	}
}

// 仮名と再認証 ID は realm がなくても受ける（渡したサーバーが realm を付けなければ、端末は realm なしで返す）。
func TestParseIdentity_TemporaryWithoutRealm(t *testing.T) {
	for _, tt := range []struct {
		identity string
		kind     string
		eapType  uint8
	}{
		{"2f0e1d2c3b4a59687766", "pseudonym", eapaka.TypeAKA},
		{"4e21e2e6e0c1adcf7310d", "reauth", eapaka.TypeAKA},
		{"7f0e1d2c3b4a59687766", "pseudonym", eapaka.TypeAKAPrime},
		{"8e21e2e6e0c1adcf7310d", "reauth", eapaka.TypeAKAPrime},
	} {
		got, err := ParseIdentity(tt.identity)
		if err != nil {
			t.Errorf("%s: %v", tt.identity, err)
			continue
		}
		if got.Kind() != tt.kind || got.EAPType != tt.eapType || got.Realm != "" || got.User() != tt.identity || got.Raw != tt.identity || got.IMSI != "" {
			t.Errorf("%s: %+v", tt.identity, got)
		}
		if next := got.WithRealm("4next"); next != "4next" {
			t.Errorf("%s: WithRealm = %q", tt.identity, next)
		}
	}
	// realm があれば、渡す ID にも同じ realm を付ける
	got, err := ParseIdentity("4abc@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if next := got.WithRealm("4next"); next != "4next@example.org" {
		t.Errorf("WithRealm = %q", next)
	}
	// EAP-SIM の ID と、種別の分からない ID は、realm がなくても今までどおりの誤り
	if _, err := ParseIdentity("5reauth"); !errors.Is(err, ErrMissingRealm) {
		t.Errorf("got %v, want ErrMissingRealm", err)
	}
	if _, err := ParseIdentity("anonymous"); !errors.Is(err, ErrMissingRealm) {
		t.Errorf("got %v, want ErrMissingRealm", err)
	}
}

func TestParseIdentity_EmptyString(t *testing.T) {
	_, err := ParseIdentity("")
	if !errors.Is(err, ErrInvalidIdentity) {
		t.Errorf("got %v, want ErrInvalidIdentity", err)
	}
}

func TestParseIdentity_OnlyAtSign(t *testing.T) {
	_, err := ParseIdentity("@realm")
	if !errors.Is(err, ErrInvalidIdentity) {
		t.Errorf("got %v, want ErrInvalidIdentity", err)
	}
}

func TestParseIdentity_UnknownPrefix(t *testing.T) {
	_, err := ParseIdentity("Xtest@realm")
	if !errors.Is(err, ErrInvalidIdentity) {
		t.Errorf("got %v, want ErrInvalidIdentity", err)
	}
}

func TestRequiresFullAuth_Permanent(t *testing.T) {
	tests := []struct {
		name     string
		identity string
	}{
		{"AKA永続ID", "0001010123456789@realm"},
		{"AKA'永続ID", "6001010123456789@realm"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := ParseIdentity(tt.identity)
			if err != nil {
				t.Fatalf("予期しないエラー: %v", err)
			}
			if id.IsPseudonym() || id.IsReauth() || id.Kind() != "permanent" {
				t.Error("永続IDは仮名でも再認証IDでもない")
			}
		})
	}
}

func TestRequiresFullAuth_Pseudonym(t *testing.T) {
	tests := []struct {
		name     string
		identity string
	}{
		{"AKA仮名", "2pseudonym@realm"},
		{"AKA'仮名", "7pseudonym@realm"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := ParseIdentity(tt.identity)
			if err != nil {
				t.Fatalf("予期しないエラー: %v", err)
			}
			if !id.IsPseudonym() || id.IsReauth() || id.Kind() != "pseudonym" {
				t.Error("仮名IDはIsPseudonym()=trueであるべき")
			}
		})
	}
}

func TestRequiresFullAuth_Reauth(t *testing.T) {
	tests := []struct {
		name     string
		identity string
	}{
		{"AKA再認証", "4reauth@realm"},
		{"AKA'再認証", "8reauth@realm"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := ParseIdentity(tt.identity)
			if err != nil {
				t.Fatalf("予期しないエラー: %v", err)
			}
			if !id.IsReauth() || id.IsPseudonym() || id.Kind() != "reauth" {
				t.Error("再認証IDはIsReauth()=trueであるべき")
			}
		})
	}
}

func TestIsPermanent(t *testing.T) {
	tests := []struct {
		name     string
		identity string
		want     bool
	}{
		{"AKA永続ID", "0001010123456789@realm", true},
		{"AKA'永続ID", "6001010123456789@realm", true},
		{"AKA仮名", "2pseudonym@realm", false},
		{"AKA'仮名", "7pseudonym@realm", false},
		{"AKA再認証", "4reauth@realm", false},
		{"AKA'再認証", "8reauth@realm", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := ParseIdentity(tt.identity)
			if err != nil {
				t.Fatalf("予期しないエラー: %v", err)
			}
			if got := id.IsPermanent(); got != tt.want {
				t.Errorf("IsPermanent() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsAKAPrime(t *testing.T) {
	tests := []struct {
		name     string
		identity string
		want     bool
	}{
		{"AKA永続ID", "0001010123456789@realm", false},
		{"AKA仮名", "2pseudonym@realm", false},
		{"AKA再認証", "4reauth@realm", false},
		{"AKA'永続ID", "6001010123456789@realm", true},
		{"AKA'仮名", "7pseudonym@realm", true},
		{"AKA'再認証", "8reauth@realm", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := ParseIdentity(tt.identity)
			if err != nil {
				t.Fatalf("予期しないエラー: %v", err)
			}
			if got := id.IsAKAPrime(); got != tt.want {
				t.Errorf("IsAKAPrime() = %v, want %v", got, tt.want)
			}
		})
	}
}
