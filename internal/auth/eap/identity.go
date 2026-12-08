package eap

import (
	"strings"

	eapaka "github.com/oyaguma3/go-eapaka"
)

// IdentityType はIdentityの種別を表す
type IdentityType int

const (
	IdentityTypePermanentAKA      IdentityType = iota // '0' EAP-AKA永続ID
	IdentityTypePseudonymAKA                          // '2' EAP-AKA仮名
	IdentityTypeReauthAKA                             // '4' EAP-AKA再認証ID
	IdentityTypePermanentAKAPrime                     // '6' EAP-AKA'永続ID
	IdentityTypePseudonymAKAPrime                     // '7' EAP-AKA'仮名
	IdentityTypeReauthAKAPrime                        // '8' EAP-AKA'再認証ID
	IdentityTypeUnsupported                           // EAP-SIM等の非対応種別
	IdentityTypeInvalid                               // 不正形式
)

// ParsedIdentity はパース済みのIdentity情報を保持する
type ParsedIdentity struct {
	Type    IdentityType // Identity種別
	IMSI    string       // 永続IDの場合のIMSI（先頭プレフィックス除く）
	Raw     string       // 元のIdentity文字列
	Realm   string       // @以降の部分（realm のない仮名・再認証 ID では空）
	EAPType uint8        // eapaka.TypeAKA(23) or eapaka.TypeAKAPrime(50)
	// StaleIMSI は、期限を過ぎた仮名から戻した IMSI（ログに残すだけ。判定と認証には使わない）
	StaleIMSI string
}

// ParseIdentity はIdentity文字列を解析してParsedIdentityを返す
func ParseIdentity(identity string) (*ParsedIdentity, error) {
	if identity == "" {
		return nil, ErrInvalidIdentity
	}

	// 公開鍵で暗号化された永続 ID は先頭が NUL（対応していない。後で足せるように見分けるだけ）
	if identity[0] == 0 {
		return nil, ErrEncryptedIdentity
	}

	// @でRealmを分離
	userPart, realm, found := strings.Cut(identity, "@")
	if !found && !temporaryPrefix(identity[0]) {
		// 永続 ID には realm が要る。仮名と再認証 ID は、渡したサーバーが realm を付けなければ端末は realm なしで返す
		// （RFC 4187 §4.1.1.7。ほかの EAP サーバーが渡した ID を持ったままの端末）。受けて、フル認証の ID を求め直す
		return nil, ErrMissingRealm
	}

	// userPartが空（"@realm"形式）
	if userPart == "" {
		return nil, ErrInvalidIdentity
	}

	prefix := byte(userPart[0])
	parsed := &ParsedIdentity{
		Raw:   identity,
		Realm: realm,
	}

	switch prefix {
	case byte(IdentityPrefixAKAPermanent): // '0'
		parsed.Type = IdentityTypePermanentAKA
		parsed.IMSI = userPart[1:]
		parsed.EAPType = eapaka.TypeAKA
	case byte(IdentityPrefixAKAPseudonym): // '2'
		parsed.Type = IdentityTypePseudonymAKA
		parsed.EAPType = eapaka.TypeAKA
	case byte(IdentityPrefixAKAReauth): // '4'
		parsed.Type = IdentityTypeReauthAKA
		parsed.EAPType = eapaka.TypeAKA
	case byte(IdentityPrefixAKAPrimePermanent): // '6'
		parsed.Type = IdentityTypePermanentAKAPrime
		parsed.IMSI = userPart[1:]
		parsed.EAPType = eapaka.TypeAKAPrime
	case byte(IdentityPrefixAKAPrimePseudonym): // '7'
		parsed.Type = IdentityTypePseudonymAKAPrime
		parsed.EAPType = eapaka.TypeAKAPrime
	case byte(IdentityPrefixAKAPrimeReauth): // '8'
		parsed.Type = IdentityTypeReauthAKAPrime
		parsed.EAPType = eapaka.TypeAKAPrime
	case byte(IdentityPrefixSIMPermanent), // '1'
		byte(IdentityPrefixSIMPseudonym), // '3'
		byte(IdentityPrefixSIMReauth):    // '5'
		return nil, ErrUnsupportedIdentity
	default:
		return nil, ErrInvalidIdentity
	}

	return parsed, nil
}

// temporaryPrefix は、先頭の 1 文字が仮名か再認証 ID のものかどうかを返す。
func temporaryPrefix(prefix byte) bool {
	switch prefix {
	case byte(IdentityPrefixAKAPseudonym), byte(IdentityPrefixAKAReauth),
		byte(IdentityPrefixAKAPrimePseudonym), byte(IdentityPrefixAKAPrimeReauth):
		return true
	}
	return false
}

// WithRealm は、端末に渡す ID（@ より前）に、端末が出した ID と同じ realm を付けて返す。realm のない ID で始まった認証では付けない。
func (p *ParsedIdentity) WithRealm(user string) string {
	if p.Realm == "" {
		return user
	}
	return user + "@" + p.Realm
}

// IsPseudonym は仮名（'2' or '7'）かどうかを判定する
func (p *ParsedIdentity) IsPseudonym() bool {
	return p.Type == IdentityTypePseudonymAKA || p.Type == IdentityTypePseudonymAKAPrime
}

// IsReauth は再認証 ID（'4' or '8'）かどうかを判定する
func (p *ParsedIdentity) IsReauth() bool {
	return p.Type == IdentityTypeReauthAKA || p.Type == IdentityTypeReauthAKAPrime
}

// User は @ より前の部分を返す
func (p *ParsedIdentity) User() string {
	user, _, _ := strings.Cut(p.Raw, "@")
	return user
}

// Kind はログに出す種別の名前を返す
func (p *ParsedIdentity) Kind() string {
	switch {
	case p.IsPermanent():
		return "permanent"
	case p.IsPseudonym():
		return "pseudonym"
	default:
		return "reauth"
	}
}

// IsPermanent は永続ID（'0' or '6'）かどうかを判定する
func (p *ParsedIdentity) IsPermanent() bool {
	return p.Type == IdentityTypePermanentAKA || p.Type == IdentityTypePermanentAKAPrime
}

// IsAKAPrime はEAP-AKA'方式（'6','7','8'）かどうかを判定する
func (p *ParsedIdentity) IsAKAPrime() bool {
	return p.Type == IdentityTypePermanentAKAPrime ||
		p.Type == IdentityTypePseudonymAKAPrime ||
		p.Type == IdentityTypeReauthAKAPrime
}
