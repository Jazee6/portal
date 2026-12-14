// Package openh264 是没有硬件编码器时的 H.264 软件编码：运行时从 Cisco 官方地址下载预编译的 OpenH264（Cisco 承担 H.264 专利费），
// 校验哈希后加载。
//
// Cisco 的二进制许可（http://www.openh264.org/BINARY_LICENSE.txt）要求：二进制单独下载到用户设备上、用户可以启用和停用
// （--no-openh264）、在用户能控制的地方显示 Notice（--no-openh264 的说明与 TUI 提示），并在许可信息处转载许可全文（portal --licenses）。
package openh264

import (
	"bytes"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// Notice 是许可要求在用户能控制 OpenH264 的地方显示的文字。
const Notice = "OpenH264 Video Codec provided by Cisco Systems, Inc."

// Version 是使用的 OpenH264 版本，与 abi.go 的结构体布局对应。
const Version = "2.7.0"

// ErrUnsupported 表示本平台没有 Cisco 提供的二进制。
var ErrUnsupported = errors.New("openh264: no Cisco binary for this platform")

// binary 是一个平台的二进制：name 是解压后的文件名（下载地址为 name + ".bz2"），bz2 与 lib 分别是压缩包与解压后的 SHA-256
// （lib 与 Cisco 发布的 .signed.sha256.txt 一致）。
type binary struct {
	name, bz2, lib string
}

var binaries = map[string]binary{
	"darwin/arm64":  {"libopenh264-2.7.0-mac-arm64.dylib", "c9f2338359093a3e0628e01717be373c6948994a6070a706d303f052013e2b5f", "2e1ae3cd10c08328ca03a1f304fd2a1a2a7e5658c6d5a8582101a963f7995ef0"},
	"darwin/amd64":  {"libopenh264-2.7.0-mac-x64.dylib", "ad0da308841f532c14eaf6aee7c2284761862c834561ad2b7af1bfaae13b9130", "31d38bcbe9348e9b44ca38dd08fa1e2af79ffce6521276449ef05e3cd39136f4"},
	"linux/amd64":   {"libopenh264-2.7.0-linux64.8.so", "44ad0dd2c5af2bac84d26f89f2eb4e268708b8739323d15d33837f7221ce4980", "1522f873a482923c5ec018a4415e1866898197528828c50f90fd300c94620df3"},
	"linux/arm64":   {"libopenh264-2.7.0-linux-arm64.8.so", "74c7a1d02003d80daf2b4bc7bbb02f73e5548debd4c158b495e1f83d80ebd136", "9ac664b0154fd0868491c2a904397b8a05779874c0603b8b1f16ad15de1ffd82"},
	"windows/amd64": {"openh264-2.7.0-win64.dll", "7073fda55e904ac515f787d9728c4bcf9965ec7c91c9f84eae3f260ef9b9b37c", "0ef5e7f3b38753b15c13afa0418d4d7805fa228e6adfd3e425bbf758cff1c288"},
	"windows/arm64": {"openh264-2.7.0-win-arm64.dll", "ec1b54b99089654cc58e0065ca6c65fc2f422f7956e2aec802c271704fa10e36", "2f8f11a40d1450fd5c7afc1c5e38b9f6ba6c95c47582845b16c0bfe154ed75a4"},
}

// baseURL 是 Cisco 的下载地址（可在测试中替换）。
var baseURL = "https://ciscobinary.openh264.org/"

const (
	// 压缩包与解压后的大小上限（实际约 0.4–0.6 MiB 与 0.8–1.7 MiB）。
	maxBz2 = 8 << 20
	maxLib = 16 << 20
	// fetchTimeout 是一次下载的最长时间。
	fetchTimeout = 2 * time.Minute
)

// CacheDir 返回缓存目录，与 /run 脚本放 Host 的目录相同（脚本只清理名字像版本号的子目录）：
// Windows 为 %LOCALAPPDATA%\portal\openh264，其他平台为 ${XDG_CACHE_HOME:-~/.cache}/portal/openh264。
func CacheDir() (string, error) {
	if runtime.GOOS == "windows" {
		d := os.Getenv("LOCALAPPDATA")
		if d == "" {
			return "", errors.New("openh264: LOCALAPPDATA is not set")
		}
		return filepath.Join(d, "portal", "openh264"), nil
	}
	d := os.Getenv("XDG_CACHE_HOME")
	if d == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		d = filepath.Join(home, ".cache")
	}
	return filepath.Join(d, "portal", "openh264"), nil
}

// Available 报告本平台是否有 Cisco 提供的二进制。
func Available() bool {
	_, ok := binaries[runtime.GOOS+"/"+runtime.GOARCH]
	return ok
}

// Cached 报告本平台的库是否已经下载过（只看文件是否存在，加载时再校验）。
func Cached() bool {
	b, ok := binaries[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return false
	}
	dir, err := CacheDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, b.name))
	return err == nil
}

var (
	loadMu sync.Mutex
	loaded *Lib
)

// Load 返回已加载的库：缓存里没有或校验不过时先下载（只在第一次调用时可能耗时数秒）。失败不缓存，下次调用重试。
func Load(ctx context.Context) (*Lib, error) {
	loadMu.Lock()
	defer loadMu.Unlock()
	if loaded != nil {
		return loaded, nil
	}
	b, ok := binaries[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return nil, ErrUnsupported
	}
	dir, err := CacheDir()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	path, err := ensure(ctx, httpClient, baseURL, dir, b)
	if err != nil {
		return nil, err
	}
	l, err := open(path)
	if err != nil {
		return nil, err
	}
	loaded = l
	return l, nil
}

// httpClient 下载时不接受降级到非 HTTPS 的重定向（内容另有哈希校验，这里只是不给中间人插话的机会）。
var httpClient = &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return fmt.Errorf("openh264: redirect to %s", req.URL.Scheme)
	}
	if len(via) >= 10 {
		return errors.New("openh264: too many redirects")
	}
	return nil
}}

// ensure 返回 dir 下校验过的库，没有或校验不过时从 base 下载。
//
// 校验与加载之间文件可能被换掉，所以 dir 必须只有当前用户能写：不是符号链接、属于当前用户、权限 0700。
func ensure(ctx context.Context, client *http.Client, base, dir string, b binary) (string, error) {
	if err := prepareDir(dir); err != nil {
		return "", err
	}
	path := filepath.Join(dir, b.name)
	if data, err := readLib(path); err == nil && sum(data) == b.lib {
		return path, nil
	}
	data, err := fetch(ctx, client, base+b.name+".bz2", b)
	if err != nil {
		return "", err
	}
	// 新建的临时文件权限为 0600。
	tmp, err := os.CreateTemp(dir, ".openh264-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}

// prepareDir 创建缓存目录并确认只有当前用户能写（旧版本以 0755 创建，这里收紧）。
func prepareDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("openh264: cache %s is not a directory", dir)
	}
	if err := checkOwner(fi); err != nil {
		return fmt.Errorf("openh264: cache %s: %w", dir, err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

// readLib 读取缓存的库：只接受不超过 maxLib 的普通文件（符号链接、FIFO 等一律当作没有缓存）。
func readLib(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxLib {
		return nil, errors.New("openh264: cached library is not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, maxLib+1))
}

// fetch 下载压缩包，校验后解压并校验解压结果。
func fetch(ctx context.Context, client *http.Client, url string, b binary) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("openh264: download: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("openh264: download %s: %s", url, resp.Status)
	}
	z, err := io.ReadAll(io.LimitReader(resp.Body, maxBz2+1))
	if err != nil {
		return nil, fmt.Errorf("openh264: download: %w", err)
	}
	if len(z) > maxBz2 {
		return nil, errors.New("openh264: download too large")
	}
	if got := sum(z); got != b.bz2 {
		return nil, fmt.Errorf("openh264: checksum mismatch for %s.bz2 (got %s)", b.name, got)
	}
	data, err := io.ReadAll(io.LimitReader(bzip2.NewReader(bytes.NewReader(z)), maxLib+1))
	if err != nil {
		return nil, fmt.Errorf("openh264: decompress: %w", err)
	}
	if len(data) > maxLib {
		return nil, errors.New("openh264: library too large")
	}
	if got := sum(data); got != b.lib {
		return nil, fmt.Errorf("openh264: checksum mismatch for %s (got %s)", b.name, got)
	}
	return data, nil
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
