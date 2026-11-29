package crypto

import (
	"bytes"
	"crypto/ecdh"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"testing"

	"github.com/gtank/ristretto255"
	"google.golang.org/protobuf/proto"

	"portal.vuiki.com/host/internal/crypto/cpace"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

var update = flag.Bool("update", false, "重新生成 testdata/vectors/portal-v1.json")

const vectorsPath = "../../../testdata/vectors/portal-v1.json"

func seq(start byte, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = start + byte(i)
	}
	return b
}

func x25519(t *testing.T, b []byte) *ecdh.PrivateKey {
	t.Helper()
	k, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func scalar(t *testing.T, b []byte) *ristretto255.Scalar {
	t.Helper()
	b = append([]byte(nil), b...)
	b[31] &= 0x0f // 小于群阶
	s, err := ristretto255.NewScalar().SetCanonicalBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// buildVectors 以固定输入计算 Portal 自有的派生结果，供 Go 与 TS 两端共用。
func buildVectors(t *testing.T) map[string]map[string]string {
	h := hex.EncodeToString
	portalKey := seq(0x00, 32)

	cPriv, hPriv := x25519(t, seq(0x40, 32)), x25519(t, seq(0x60, 32))
	hs, err := DeriveSession(portalKey, hPriv, cPriv.PublicKey().Bytes(), true)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := DeriveSession(portalKey, cPriv, hPriv.PublicKey().Bytes(), false)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(hs.C2H, cs.C2H) || !bytes.Equal(hs.H2C, cs.H2C) || hs.VerificationCode != cs.VerificationCode {
		t.Fatal("两端派生的信令密钥不一致")
	}

	controllerID := "c0123456789ab"
	helloPlain, _ := proto.Marshal(&portalv1.Hello{
		Protocol:    &portalv1.ProtocolVersion{Major: 1},
		DisplayName: "Alice",
		PublicKey:   cPriv.PublicKey().Bytes(),
	})
	helloNonce := seq(0xa0, NonceSize)
	helloAAD := AAD(portalv1.EnvelopeKind_ENVELOPE_KIND_HELLO, controllerID, HostID)

	signalPlain, _ := proto.Marshal(&portalv1.SignalMessage{Message: &portalv1.SignalMessage_Kicked{Kicked: &portalv1.Kicked{}}})
	signalNonce := seq(0xb0, NonceSize)
	signalAAD := AAD(portalv1.EnvelopeKind_ENVELOPE_KIND_SIGNAL, HostID, controllerID)

	password, portalID, nameplate := "718305", "0123456789", "42"
	params := JoinParams(password, portalID, nameplate, controllerID)
	ya, yb := seq(0x10, 32), seq(0x30, 32)
	a := cpace.StartWithScalar(params, scalar(t, ya))
	ybShare, isk, err := cpace.RespondWithScalar(params, a.Share, scalar(t, yb))
	if err != nil {
		t.Fatal(err)
	}
	grantPlain, _ := proto.Marshal(&portalv1.JoinGrant{PortalId: portalID, PortalKey: portalKey})
	grantNonce := seq(0xc0, NonceSize)
	kJoin := JoinKey(isk)

	return map[string]map[string]string{
		"keys": {
			"portalKey":         h(portalKey),
			"kHello":            h(HelloKey(portalKey)),
			"controllerPrivate": h(cPriv.Bytes()),
			"controllerPublic":  h(cPriv.PublicKey().Bytes()),
			"hostPrivate":       h(hPriv.Bytes()),
			"hostPublic":        h(hPriv.PublicKey().Bytes()),
			"kC2H":              h(hs.C2H),
			"kH2C":              h(hs.H2C),
			"verificationCode":  hs.VerificationCode,
		},
		"helloEnvelope": {
			"from":      controllerID,
			"to":        HostID,
			"aad":       h(helloAAD),
			"nonce":     h(helloNonce),
			"plaintext": h(helloPlain),
			"payload":   h(SealWithNonce(HelloKey(portalKey), helloNonce, helloPlain, helloAAD)),
		},
		"signalEnvelope": {
			"from":      HostID,
			"to":        controllerID,
			"aad":       h(signalAAD),
			"nonce":     h(signalNonce),
			"plaintext": h(signalPlain),
			"payload":   h(SealWithNonce(hs.H2C, signalNonce, signalPlain, signalAAD)),
		},
		"join": {
			"password":     password,
			"portalId":     portalID,
			"nameplate":    nameplate,
			"controllerId": controllerID,
			"ci":           h(params.CI),
			"sid":          h(params.Sid),
			"ya":           h(scalar(t, ya).Bytes()),
			"yb":           h(scalar(t, yb).Bytes()),
			"Ya":           h(a.Share),
			"Yb":           h(ybShare),
			"isk":          h(isk),
			"kJoin":        h(kJoin),
			"grantAad":     h(JoinGrantAAD(controllerID)),
			"grantNonce":   h(grantNonce),
			"grant":        h(grantPlain),
			"sealedGrant":  h(SealWithNonce(kJoin, grantNonce, grantPlain, JoinGrantAAD(controllerID))),
		},
	}
}

func TestSharedVectors(t *testing.T) {
	got := buildVectors(t)
	if *update {
		out, _ := json.MarshalIndent(got, "", "  ")
		if err := os.WriteFile(vectorsPath, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(vectorsPath)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]map[string]string
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for group, fields := range want {
		for k, v := range fields {
			if got[group][k] != v {
				t.Errorf("%s.%s:\n got %s\nwant %s", group, k, got[group][k], v)
			}
		}
	}
}

func TestEnvelopeRoundTrip(t *testing.T) {
	key := NewPortalKey()
	aad := AAD(portalv1.EnvelopeKind_ENVELOPE_KIND_SIGNAL, "a", "b")
	sealed := Seal(key, []byte("hi"), aad)
	if pt, err := Open(key, sealed, aad); err != nil || string(pt) != "hi" {
		t.Fatalf("Open: %q %v", pt, err)
	}
	// 篡改密文、换 AAD、换密钥、截断都必须失败。
	tampered := append([]byte(nil), sealed...)
	tampered[len(tampered)-1] ^= 1
	cases := map[string]func() ([]byte, error){
		"篡改": func() ([]byte, error) { return Open(key, tampered, aad) },
		"AAD": func() ([]byte, error) {
			return Open(key, sealed, AAD(portalv1.EnvelopeKind_ENVELOPE_KIND_SIGNAL, "x", "b"))
		},
		"密钥": func() ([]byte, error) { return Open(NewPortalKey(), sealed, aad) },
		"截断": func() ([]byte, error) { return Open(key, sealed[:10], aad) },
	}
	for name, f := range cases {
		if _, err := f(); !errors.Is(err, ErrDecrypt) {
			t.Errorf("%s: want ErrDecrypt, got %v", name, err)
		}
	}
}

func TestDeriveSessionRejectsLowOrder(t *testing.T) {
	// 全零公钥得到全零共享秘密。
	if _, err := DeriveSession(NewPortalKey(), NewEphemeral(), make([]byte, 32), true); !errors.Is(err, ErrBadPublicKey) {
		t.Fatalf("want ErrBadPublicKey, got %v", err)
	}
	if _, err := DeriveSession(NewPortalKey(), NewEphemeral(), []byte{1, 2}, true); !errors.Is(err, ErrBadPublicKey) {
		t.Fatalf("want ErrBadPublicKey, got %v", err)
	}
}

func TestVerificationCodeDiffersPerSession(t *testing.T) {
	key := NewPortalKey()
	seen := map[string]bool{}
	for range 20 {
		c, h := NewEphemeral(), NewEphemeral()
		s, err := DeriveSession(key, h, c.PublicKey().Bytes(), true)
		if err != nil {
			t.Fatal(err)
		}
		if len(s.VerificationCode) != 4 {
			t.Fatalf("VC %q", s.VerificationCode)
		}
		seen[s.VerificationCode] = true
	}
	if len(seen) < 15 {
		t.Fatalf("Verification Code 重复过多：%v", seen)
	}
}
