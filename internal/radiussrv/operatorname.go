package radiussrv

// CleanOperatorName は、Operator-Name（RFC 5580）の値が印字できる ASCII（0x21〜0x7E。1〜253 オクテット）ならそのまま返し、
// そうでなければ空を返す。回転の CUI の範囲とログ・セッションに使うので、形の決まった値だけを受ける（auth と acct で同じ）。
func CleanOperatorName(v []byte) string {
	if len(v) == 0 || len(v) > 253 {
		return ""
	}
	for _, c := range v {
		if c < 0x21 || c > 0x7e {
			return ""
		}
	}
	return string(v)
}
