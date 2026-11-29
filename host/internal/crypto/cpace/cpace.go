// Package cpace 实现 CPace（draft-irtf-cfrg-cpace-21）的 ristretto255 + SHA-512 套件。
//
// 只实现发起方 / 响应方（initiator-responder）模式：Controller 为发起方 A，Host 为响应方 B，
// ISK 使用 transcript_ir。Portal 中的参数取法见 Portal 层的 JoinParams。
package cpace

import (
	"bytes"
	"crypto/rand"
	"crypto/sha512"
	"errors"

	"github.com/gtank/ristretto255"
)

// DSI 是 ristretto255 套件的域分隔串。
const DSI = "CPaceRistretto255"

// sInBytes 是 SHA-512 的输入块长度。
const sInBytes = 128

// ShareSize 是 Ya / Yb 的长度。
const ShareSize = 32

// ErrInvalidShare 表示对方的消息无法解码或得到单位元，协议必须中止。
var ErrInvalidShare = errors.New("cpace: invalid share")

// PrependLen 在 data 前加上 LEB128 编码的长度。
func PrependLen(data []byte) []byte {
	out := make([]byte, 0, len(data)+3)
	n := len(data)
	for {
		if n < 128 {
			out = append(out, byte(n))
		} else {
			out = append(out, byte(n&0x7f)|0x80)
		}
		n >>= 7
		if n == 0 {
			break
		}
	}
	return append(out, data...)
}

// LvCat 依次拼接每个参数的 PrependLen。
func LvCat(args ...[]byte) []byte {
	var out []byte
	for _, a := range args {
		out = append(out, PrependLen(a)...)
	}
	return out
}

// OCat 是有序拼接：按字典序较大者在前，并加前缀 "oc"。
func OCat(a, b []byte) []byte {
	out := []byte("oc")
	if bytes.Compare(a, b) > 0 {
		return append(append(out, a...), b...)
	}
	return append(append(out, b...), a...)
}

// GeneratorString 按草案 A.2 构造生成元串。
func GeneratorString(prs, ci, sid []byte) []byte {
	zpad := max(0, sInBytes-1-len(PrependLen(prs))-len(PrependLen([]byte(DSI))))
	return LvCat([]byte(DSI), prs, make([]byte, zpad), ci, sid)
}

// Generator 计算生成元 g。
func Generator(prs, ci, sid []byte) *ristretto255.Element {
	h := sha512.Sum512(GeneratorString(prs, ci, sid))
	g, err := ristretto255.NewIdentityElement().SetUniformBytes(h[:])
	if err != nil {
		panic(err) // 输入恒为 64 字节
	}
	return g
}

// TranscriptIR 是发起方 / 响应方模式的会话记录。
func TranscriptIR(ya, ada, yb, adb []byte) []byte {
	return append(LvCat(ya, ada), LvCat(yb, adb)...)
}

// ISK 由密钥点 K 与会话记录派生中间会话密钥（64 字节）。
func ISK(sid, k, transcript []byte) []byte {
	h := sha512.New()
	h.Write(LvCat([]byte(DSI+"_ISK"), sid, k))
	h.Write(transcript)
	return h.Sum(nil)
}

// ScalarMultVfy 解码 x 并乘以 y；x 无法解码或结果为单位元时返回 ErrInvalidShare。
func ScalarMultVfy(y *ristretto255.Scalar, x []byte) ([]byte, error) {
	p, err := ristretto255.NewIdentityElement().SetCanonicalBytes(x)
	if err != nil {
		return nil, ErrInvalidShare
	}
	k := ristretto255.NewIdentityElement().ScalarMult(y, p)
	if k.Equal(ristretto255.NewIdentityElement()) == 1 {
		return nil, ErrInvalidShare
	}
	return k.Bytes(), nil
}

// SampleScalar 均匀随机选取非零标量。
func SampleScalar() *ristretto255.Scalar {
	var b [64]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			panic(err)
		}
		s, err := ristretto255.NewScalar().SetUniformBytes(b[:])
		if err != nil {
			panic(err)
		}
		if s.Equal(ristretto255.NewScalar()) == 0 {
			return s
		}
	}
}

// Params 是双方事先约定的输入。
type Params struct {
	PRS []byte
	CI  []byte
	Sid []byte
	ADa []byte
	ADb []byte
}

// Initiator 是发起方 A 的状态。
type Initiator struct {
	p     Params
	y     *ristretto255.Scalar
	Share []byte // Ya
}

// Start 以随机标量开始发起方流程。
func Start(p Params) *Initiator { return StartWithScalar(p, SampleScalar()) }

// StartWithScalar 以指定标量开始发起方流程（仅用于测试向量）。
func StartWithScalar(p Params, y *ristretto255.Scalar) *Initiator {
	ya := ristretto255.NewIdentityElement().ScalarMult(y, Generator(p.PRS, p.CI, p.Sid))
	return &Initiator{p: p, y: y, Share: ya.Bytes()}
}

// Finish 收到响应方的 Yb 后计算 ISK。
func (a *Initiator) Finish(yb []byte) ([]byte, error) {
	k, err := ScalarMultVfy(a.y, yb)
	if err != nil {
		return nil, err
	}
	return ISK(a.p.Sid, k, TranscriptIR(a.Share, a.p.ADa, yb, a.p.ADb)), nil
}

// Respond 是响应方 B：收到 Ya 后返回 Yb 与 ISK。
func Respond(p Params, ya []byte) (yb, isk []byte, err error) {
	return RespondWithScalar(p, ya, SampleScalar())
}

// RespondWithScalar 以指定标量响应（仅用于测试向量）。
func RespondWithScalar(p Params, ya []byte, y *ristretto255.Scalar) (yb, isk []byte, err error) {
	k, err := ScalarMultVfy(y, ya)
	if err != nil {
		return nil, nil, err
	}
	yb = ristretto255.NewIdentityElement().ScalarMult(y, Generator(p.PRS, p.CI, p.Sid)).Bytes()
	return yb, ISK(p.Sid, k, TranscriptIR(ya, p.ADa, yb, p.ADb)), nil
}
