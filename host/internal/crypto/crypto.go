// Package crypto 实现 Portal 信令的密钥派生与 Envelope 加解密，格式见 docs/protocol.md §2、§3、§5。
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"

	"portal.vuiki.com/host/internal/crypto/cpace"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// KeySize 是 portalKey 与各派生密钥的长度。
const KeySize = 32

// NonceSize 是 AES-256-GCM 的 nonce 长度。
const NonceSize = 12

// HostID 是 Host 在 Envelope 中的固定标识。
const HostID = "host"

var (
	// ErrDecrypt 表示密文无法以给定密钥和 AAD 解开。
	ErrDecrypt = errors.New("crypto: decryption failed")
	// ErrBadPublicKey 表示对方的 X25519 公钥无效或得到全零共享秘密。
	ErrBadPublicKey = errors.New("crypto: invalid public key")
)

// NewPortalKey 生成随机 256 bit 的 portalKey。
func NewPortalKey() []byte { return RandomBytes(KeySize) }

// RandomBytes 返回 n 个随机字节。
func RandomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

func derive(ikm, salt []byte, info string, n int) []byte {
	k, err := hkdf.Key(sha256.New, ikm, salt, info, n)
	if err != nil {
		panic(err)
	}
	return k
}

// HelloKey 派生 K_hello。
func HelloKey(portalKey []byte) []byte { return derive(portalKey, nil, "portal/hello", KeySize) }

// AAD 拼出 Envelope 的附加认证数据。
func AAD(kind portalv1.EnvelopeKind, from, to string) []byte {
	return []byte("portal/v1|" + strconv.Itoa(int(kind)) + "|" + from + "|" + to)
}

func gcm(key []byte) cipher.AEAD {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	a, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return a
}

// Seal 以随机 nonce 加密：nonce ‖ 密文 ‖ tag。
func Seal(key, plaintext, aad []byte) []byte {
	return SealWithNonce(key, RandomBytes(NonceSize), plaintext, aad)
}

// SealWithNonce 以指定 nonce 加密（仅用于测试向量）。
func SealWithNonce(key, nonce, plaintext, aad []byte) []byte {
	return gcm(key).Seal(append([]byte(nil), nonce...), nonce, plaintext, aad)
}

// Open 解开 Seal 的输出。
func Open(key, sealed, aad []byte) ([]byte, error) {
	if len(sealed) < NonceSize+16 {
		return nil, ErrDecrypt
	}
	pt, err := gcm(key).Open(nil, sealed[:NonceSize], sealed[NonceSize:], aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}

// NewEphemeral 生成 X25519 临时密钥对。
func NewEphemeral() *ecdh.PrivateKey {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return k
}

// Session 是 Hello 之后某个 Controller 的信令密钥。
type Session struct {
	C2H, H2C []byte
	// VerificationCode 是 4 位数字。
	VerificationCode string
}

// DeriveSession 由 portalKey 与双方临时公钥派生信令密钥。own 是本方私钥。
func DeriveSession(portalKey []byte, own *ecdh.PrivateKey, peerPublic []byte, ownIsHost bool) (*Session, error) {
	peer, err := ecdh.X25519().NewPublicKey(peerPublic)
	if err != nil {
		return nil, ErrBadPublicKey
	}
	s, err := own.ECDH(peer)
	if err != nil || subtle.ConstantTimeCompare(s, make([]byte, len(s))) == 1 {
		return nil, ErrBadPublicKey
	}
	ownPub := own.PublicKey().Bytes()
	cPub, hPub := ownPub, peerPublic
	if ownIsHost {
		cPub, hPub = peerPublic, ownPub
	}
	salt := sha256.Sum256(append(append([]byte(nil), cPub...), hPub...))
	ikm := append(append([]byte(nil), portalKey...), s...)
	vc := derive(ikm, salt[:], "portal/vc", 4)
	return &Session{
		C2H:              derive(ikm, salt[:], "portal/signal/c2h", KeySize),
		H2C:              derive(ikm, salt[:], "portal/signal/h2c", KeySize),
		VerificationCode: fmt.Sprintf("%04d", binary.BigEndian.Uint32(vc)%10000),
	}, nil
}

// JoinParams 返回 Portal 的 CPace 参数（docs/protocol.md §5）。
func JoinParams(password, portalID, nameplate, controllerID string) cpace.Params {
	return cpace.Params{
		PRS: []byte(password),
		CI:  cpace.LvCat([]byte("portal/v1/join"), []byte(portalID), []byte(nameplate)),
		Sid: []byte(controllerID),
	}
}

// JoinKey 由 CPace 的 ISK 派生 K_join。
func JoinKey(isk []byte) []byte { return derive(isk, nil, "portal/join", KeySize) }

// JoinGrantAAD 是 sealed_grant 的附加认证数据。
func JoinGrantAAD(controllerID string) []byte {
	return AAD(portalv1.EnvelopeKind_ENVELOPE_KIND_JOIN, HostID, controllerID)
}
