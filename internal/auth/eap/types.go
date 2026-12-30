package eap

import "context"

// Action はEAP処理結果のアクション種別を表す
type Action string

const (
	ActionAccept    Action = "ACCEPT"
	ActionReject    Action = "REJECT"
	ActionChallenge Action = "CHALLENGE"
	ActionDrop      Action = "DROP"
)

// Request はEAP処理への入力を表す
type Request struct {
	TraceID       string // リクエスト追跡用UUID
	SrcIP         string // 送信元IPアドレス
	NASIdentifier string // NAS-Identifier属性
	CalledStation string // Called-Station-Id属性
	UserName      string // User-Name属性（判定には使わず、ログに残すだけ。IMSI は EAP の Identity から取る）
	State         []byte // RADIUS State属性（TraceID格納）
	EAPMessage    []byte // EAP-Messageバイト列
	// Stamps はテナントの刻印（Vendor-Specific の値）。信頼の印のない送信元の刻印も含み、エンジンが印を確かめる
	Stamps [][]byte
	// CUIRequested は、Access-Request に Chargeable-User-Identity（RFC 4372）が付いていたか（値は問わない。NAS が CUI を求める印）
	CUIRequested bool
	// OperatorName は Operator-Name（RFC 5580。印字できる ASCII でなければ空）。回転の CUI の範囲に使う
	OperatorName string
}

// Result はEAP処理の結果を表す
type Result struct {
	Action         Action // 応答アクション
	EAPMessage     []byte // 応答EAPメッセージ
	State          []byte // Challenge時: []byte(TraceID)
	IMSI           string // 認証対象のIMSI
	SessionID      string // Accept時: セッションID
	MSK            []byte // Accept時: Master Session Key
	VlanID         string // Accept時: VLAN ID
	SessionTimeout int    // Accept時: セッションタイムアウト秒数
	CUI            string // Accept時: Chargeable-User-Identity（返さないときは空）
}

// EAPProcessor はEAP認証処理のインターフェース
type EAPProcessor interface {
	Process(ctx context.Context, req *Request) *Result
}
