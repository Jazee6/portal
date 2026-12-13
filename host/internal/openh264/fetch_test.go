package openh264

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func fakeBinary(t *testing.T) (binary, []byte, []byte) {
	t.Helper()
	lib, err := os.ReadFile("testdata/fake.lib")
	if err != nil {
		t.Fatal(err)
	}
	z, err := os.ReadFile("testdata/fake.lib.bz2")
	if err != nil {
		t.Fatal(err)
	}
	return binary{name: "fake.lib", bz2: sum(z), lib: sum(lib)}, lib, z
}

func serve(t *testing.T, body []byte, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/fake.lib.bz2" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestEnsureDownloadsAndCaches(t *testing.T) {
	b, lib, z := fakeBinary(t)
	var hits atomic.Int32
	srv := serve(t, z, &hits)
	dir := filepath.Join(t.TempDir(), "openh264")
	path, err := ensure(context.Background(), srv.Client(), srv.URL+"/", dir, b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(lib) {
		t.Fatalf("cached file = %q, %v", got, err)
	}
	// 第二次直接用缓存。
	if _, err := ensure(context.Background(), srv.Client(), srv.URL+"/", dir, b); err != nil || hits.Load() != 1 {
		t.Fatalf("second ensure: err=%v hits=%d", err, hits.Load())
	}
	// 缓存被改坏后重新下载。
	if err := os.WriteFile(path, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ensure(context.Background(), srv.Client(), srv.URL+"/", dir, b); err != nil || hits.Load() != 2 {
		t.Fatalf("after tamper: err=%v hits=%d", err, hits.Load())
	}
	if got, _ := os.ReadFile(path); string(got) != string(lib) {
		t.Fatalf("not restored: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("leftover temp files: %v", entries)
	}
}

func TestEnsureRejectsBadDownloads(t *testing.T) {
	b, _, z := fakeBinary(t)
	cases := map[string][]byte{
		"truncated": z[:len(z)/2],
		"modified":  append(append([]byte{}, z[:len(z)-1]...), z[len(z)-1]^1),
		"empty":     nil,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			var hits atomic.Int32
			srv := serve(t, body, &hits)
			dir := filepath.Join(t.TempDir(), "openh264")
			_, err := ensure(context.Background(), srv.Client(), srv.URL+"/", dir, b)
			if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
				t.Fatalf("err = %v, want checksum mismatch", err)
			}
			if _, err := os.Stat(filepath.Join(dir, b.name)); !os.IsNotExist(err) {
				t.Fatalf("library written despite bad download: %v", err)
			}
		})
	}
	t.Run("decompressed mismatch", func(t *testing.T) {
		var hits atomic.Int32
		srv := serve(t, z, &hits)
		bad := b
		bad.lib = strings.Repeat("0", 64)
		_, err := ensure(context.Background(), srv.Client(), srv.URL+"/", t.TempDir(), bad)
		if err == nil || !strings.Contains(err.Error(), "checksum mismatch for fake.lib ") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("http error", func(t *testing.T) {
		var hits atomic.Int32
		srv := serve(t, z, &hits)
		missing := b
		missing.name = "missing.lib"
		if _, err := ensure(context.Background(), srv.Client(), srv.URL+"/", t.TempDir(), missing); err == nil {
			t.Fatal("want error for 404")
		}
	})
}

func TestBinariesTable(t *testing.T) {
	for _, p := range []string{"darwin/arm64", "darwin/amd64", "linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64"} {
		b, ok := binaries[p]
		if !ok {
			t.Errorf("no binary for %s", p)
			continue
		}
		if len(b.bz2) != 64 || len(b.lib) != 64 || !strings.Contains(b.name, Version) {
			t.Errorf("%s: bad entry %+v", p, b)
		}
	}
}
