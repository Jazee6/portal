package cpace

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/gtank/ristretto255"
)

type vectors struct {
	PRS, CI                     hexBytes
	Sid                         hexBytes `json:"sid"`
	GeneratorString, HashResult hexBytes
	G                           hexBytes `json:"g"`
	ADa, Ya, ADb, Yb, K         hexBytes
	LowerYa                     hexBytes `json:"ya"`
	LowerYb                     hexBytes `json:"yb"`
	TranscriptIR, IskIR         hexBytes
	TranscriptOC, IskOC         hexBytes
	ValidScalarMult             struct{ S, X, Result hexBytes }
	InvalidPoints               []hexBytes
	LvCat                       struct {
		Args   []hexBytes
		Result hexBytes
	}
	OCat []struct{ A, B, Result hexBytes }
}

type hexBytes []byte

func (h *hexBytes) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := hex.DecodeString(s)
	*h = v
	return err
}

func load(t *testing.T) vectors {
	t.Helper()
	raw, err := os.ReadFile("../../../../testdata/vectors/cpace-ristretto255.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func scalar(t *testing.T, b []byte) *ristretto255.Scalar {
	t.Helper()
	s, err := ristretto255.NewScalar().SetCanonicalBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func eq(t *testing.T, name string, got, want []byte) {
	t.Helper()
	if !bytes.Equal(got, want) {
		t.Errorf("%s:\n got %x\nwant %x", name, got, want)
	}
}

func TestStringUtils(t *testing.T) {
	v := load(t)
	eq(t, "prepend_len empty", PrependLen(nil), []byte{0})
	long := make([]byte, 128)
	eq(t, "prepend_len 128", PrependLen(long)[:2], []byte{0x80, 0x01})
	args := make([][]byte, len(v.LvCat.Args))
	for i, a := range v.LvCat.Args {
		args[i] = a
	}
	eq(t, "lv_cat", LvCat(args...), v.LvCat.Result)
	for _, c := range v.OCat {
		eq(t, "o_cat", OCat(c.A, c.B), c.Result)
	}
}

func TestDraftVectors(t *testing.T) {
	v := load(t)
	eq(t, "generator_string", GeneratorString(v.PRS, v.CI, v.Sid), v.GeneratorString)
	eq(t, "g", Generator(v.PRS, v.CI, v.Sid).Bytes(), v.G)

	p := Params{PRS: v.PRS, CI: v.CI, Sid: v.Sid, ADa: v.ADa, ADb: v.ADb}
	a := StartWithScalar(p, scalar(t, v.LowerYa))
	eq(t, "Ya", a.Share, v.Ya)

	yb, iskB, err := RespondWithScalar(p, a.Share, scalar(t, v.LowerYb))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "Yb", yb, v.Yb)
	eq(t, "transcript_ir", TranscriptIR(v.Ya, v.ADa, v.Yb, v.ADb), v.TranscriptIR)
	eq(t, "ISK (B)", iskB, v.IskIR)

	iskA, err := a.Finish(yb)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "ISK (A)", iskA, v.IskIR)

	k, err := ScalarMultVfy(scalar(t, v.LowerYa), v.Yb)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "K", k, v.K)
	eq(t, "transcript_oc", OCat(LvCat(v.Ya, v.ADa), LvCat(v.Yb, v.ADb)), v.TranscriptOC)
	eq(t, "ISK oc", ISK(v.Sid, v.K, v.TranscriptOC), v.IskOC)
}

func TestScalarMultVfy(t *testing.T) {
	v := load(t)
	s := scalar(t, v.ValidScalarMult.S)
	got, err := ScalarMultVfy(s, v.ValidScalarMult.X)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "valid", got, v.ValidScalarMult.Result)
	for _, bad := range v.InvalidPoints {
		if _, err := ScalarMultVfy(s, bad); !errors.Is(err, ErrInvalidShare) {
			t.Errorf("%x: want ErrInvalidShare, got %v", bad, err)
		}
		if _, _, err := Respond(Params{PRS: v.PRS}, bad); !errors.Is(err, ErrInvalidShare) {
			t.Errorf("Respond(%x) 应中止", bad)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	p := Params{PRS: []byte("718305"), CI: []byte("ci"), Sid: []byte("sid")}
	a := Start(p)
	yb, iskB, err := Respond(p, a.Share)
	if err != nil {
		t.Fatal(err)
	}
	iskA, err := a.Finish(yb)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "ISK", iskA, iskB)

	wrong := p
	wrong.PRS = []byte("718306")
	yb2, iskW, err := Respond(wrong, a.Share)
	if err != nil {
		t.Fatal(err)
	}
	iskA2, _ := a.Finish(yb2)
	if bytes.Equal(iskA2, iskW) {
		t.Fatal("密码不同却得到相同的 ISK")
	}
}
