// portal 命令：在本机开放一个 Portal。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"syscall"
	"time"

	"golang.org/x/term"

	"portal.vuiki.com/host/internal/audio"
	"portal.vuiki.com/host/internal/beacon"
	"portal.vuiki.com/host/internal/desktop"
	"portal.vuiki.com/host/internal/files"
	"portal.vuiki.com/host/internal/i18n"
	"portal.vuiki.com/host/internal/portal"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
	"portal.vuiki.com/host/internal/shell"
	"portal.vuiki.com/host/internal/tui"
)

// version 由发布构建通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

// defaultBeacon 是官方 Beacon。
const defaultBeacon = "https://portal.vuiki.com"

type options struct {
	noDesktop, noShell, noFiles, noJoinCode bool
	noOpenH264, noAudio                     bool
	root, access, beacon, lang              string
	approve, oneTime, version, licenses     bool
}

func main() {
	os.Exit(run())
}

// langFromArgs 在解析 flag 之前取出 --lang，使用法说明也能本地化。
func langFromArgs(args []string) string {
	for i, a := range args {
		for _, p := range []string{"--lang=", "-lang="} {
			if len(a) > len(p) && a[:len(p)] == p {
				return a[len(p):]
			}
		}
		if (a == "--lang" || a == "-lang") && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// usageError 是 flag 解析之后的校验错误：flag 包不会替它打印，由 run 打印。
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func parseFlags(args []string) (*options, error) {
	if l := langFromArgs(args); i18n.Valid(l) {
		i18n.Set(l)
	}
	o := &options{}
	fs := flag.NewFlagSet("portal", flag.ContinueOnError)
	fs.BoolVar(&o.noDesktop, "no-desktop", false, i18n.T("flag.noDesktop"))
	fs.BoolVar(&o.noOpenH264, "no-openh264", false, i18n.T("flag.noOpenH264"))
	fs.BoolVar(&o.noAudio, "no-audio", false, i18n.T("flag.noAudio"))
	fs.BoolVar(&o.noShell, "no-shell", false, i18n.T("flag.noShell"))
	fs.BoolVar(&o.noFiles, "no-files", false, i18n.T("flag.noFiles"))
	fs.BoolVar(&o.noJoinCode, "no-join-code", false, i18n.T("flag.noJoinCode"))
	fs.StringVar(&o.root, "root", "", i18n.T("flag.root"))
	fs.StringVar(&o.access, "access", "full", i18n.T("flag.access"))
	fs.BoolVar(&o.approve, "approve", false, i18n.T("flag.approve"))
	fs.BoolVar(&o.oneTime, "one-time", false, i18n.T("flag.oneTime"))
	fs.StringVar(&o.beacon, "beacon", envOr("PORTAL_BEACON", defaultBeacon), i18n.T("flag.beacon"))
	fs.StringVar(&o.lang, "lang", "", i18n.T("flag.lang"))
	fs.BoolVar(&o.version, "version", false, i18n.T("flag.version"))
	fs.BoolVar(&o.licenses, "licenses", false, i18n.T("flag.licenses"))
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), i18n.T("usage"))
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	// flag 在第一个非 flag 参数处停止解析：不拒绝的话 `portal ./dir --root ./dir` 会静默丢掉后面的 --root、--approve 等。
	if fs.NArg() > 0 {
		return nil, &usageError{i18n.T("err.args", "Arg", fs.Arg(0))}
	}
	if o.lang != "" && !i18n.Valid(o.lang) {
		return nil, &usageError{i18n.T("err.lang")}
	}
	if o.access != "full" && o.access != "view" {
		return nil, &usageError{i18n.T("err.access")}
	}
	return o, nil
}

// capabilities 按 flag 与本机环境确定开放的 Capability，并给出被禁用的原因。
// shellPath 是检测到的默认 shell，为空表示没有可用的 shell；Desktop 开放时返回本机的采集编码实现。
func capabilities(o *options, shellPath string) (caps []portalv1.Capability, src desktop.Source, disabled []string) {
	off := func(c portalv1.Capability, reason string) {
		disabled = append(disabled, i18n.T("log.disabled", "Capability", tui.CapabilityName(c), "Reason", reason))
	}
	byFlag := func(f string) string { return i18n.T("reason.flag", "Flag", f) }

	switch {
	case o.noDesktop:
		off(portalv1.Capability_CAPABILITY_DESKTOP, byFlag("--no-desktop"))
	case o.root != "":
		off(portalv1.Capability_CAPABILITY_DESKTOP, byFlag("--root"))
	default:
		desktop.SetOpenH264(!o.noOpenH264)
		s, err := desktop.NewSource()
		switch {
		case errors.Is(err, desktop.ErrScreenPermission):
			off(portalv1.Capability_CAPABILITY_DESKTOP, i18n.T("reason.screenPermission"))
		case err != nil:
			off(portalv1.Capability_CAPABILITY_DESKTOP, i18n.T("reason.desktopUnsupported"))
		default:
			caps, src = append(caps, portalv1.Capability_CAPABILITY_DESKTOP), s
		}
	}
	switch {
	case o.noShell:
		off(portalv1.Capability_CAPABILITY_SHELL, byFlag("--no-shell"))
	case o.root != "":
		off(portalv1.Capability_CAPABILITY_SHELL, byFlag("--root"))
	case shellPath == "":
		off(portalv1.Capability_CAPABILITY_SHELL, i18n.T("reason.noShell"))
	default:
		caps = append(caps, portalv1.Capability_CAPABILITY_SHELL)
	}
	if o.noFiles {
		off(portalv1.Capability_CAPABILITY_FILES, byFlag("--no-files"))
	} else {
		caps = append(caps, portalv1.Capability_CAPABILITY_FILES)
	}
	return caps, src, disabled
}

// audioSource 返回本机的系统音频采集；不转发时 src 为 nil，off 是原因（Desktop 没有开放时为空，TUI 不显示声音这一行）。
func audioSource(o *options, hasDesktop bool) (src audio.Source, off string) {
	switch {
	case !hasDesktop:
		return nil, ""
	case o.noAudio:
		return nil, i18n.T("reason.flag", "Flag", "--no-audio")
	}
	s, err := audio.NewSource()
	if err != nil {
		return nil, i18n.T("reason.audioUnsupported")
	}
	return s, ""
}

func fail(err error) int {
	_, _ = fmt.Fprintln(os.Stderr, "portal:", err)
	return 1
}

func run() int {
	o, err := parseFlags(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	var ue *usageError
	if errors.As(err, &ue) {
		_, _ = fmt.Fprintln(os.Stderr, "portal:", err)
	}
	if err != nil {
		return 2
	}
	if o.lang != "" {
		i18n.Set(o.lang)
	}
	if o.version {
		fmt.Printf("portal %s (protocol %d.%d)\n", version, portal.Protocol.GetMajor(), portal.Protocol.GetMinor())
		return 0
	}
	if o.licenses {
		fmt.Print(openh264License, thirdPartyLicenses)
		return 0
	}

	if o.root != "" {
		if st, err := os.Stat(o.root); err != nil || !st.IsDir() {
			return fail(errors.New(i18n.T("err.root", "Dir", o.root)))
		}
	}
	fsys, err := files.Open(o.root)
	if err != nil {
		return fail(errors.New(i18n.T("err.root", "Dir", o.root)))
	}
	shellPath, _ := shell.Detect()
	caps, desktopSrc, disabled := capabilities(o, shellPath)
	var input desktop.Input
	var clipboard desktop.Clipboard
	if desktopSrc != nil {
		// 没有辅助功能权限时触发系统授权提示；Desktop 仍可观看，授权后输入自动生效。
		input, _ = desktop.NewInput()
		clipboard, _ = desktop.NewClipboard()
	}
	audioSrc, audioOff := audioSource(o, desktopSrc != nil)
	access := portalv1.AccessLevel_ACCESS_LEVEL_FULL
	if o.access == "view" {
		access = portalv1.AccessLevel_ACCESS_LEVEL_VIEW
	}
	hasDesktop := false
	for _, c := range caps {
		hasDesktop = hasDesktop || c == portalv1.Capability_CAPABILITY_DESKTOP
	}
	switch {
	case len(caps) == 0:
		return fail(errors.New(i18n.T("err.nothingOpen")))
	case access == portalv1.AccessLevel_ACCESS_LEVEL_VIEW && !hasDesktop:
		return fail(errors.New(i18n.T("err.accessViewNoDesktop")))
	}
	tty := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	if o.approve && !tty {
		return fail(errors.New(i18n.T("err.approveNoTTY")))
	}

	primeFirewall()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// 收到第一次信号后恢复默认处理：收尾卡住时再按一次 Ctrl+C 就能强制退出。
	context.AfterFunc(ctx, stop)

	client, err := beacon.New(o.beacon)
	if err != nil {
		return fail(errors.New(i18n.T("err.beaconURL", "URL", o.beacon)))
	}
	created, err := client.CreatePortal(ctx)
	if err != nil {
		var apiErr *beacon.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusTooManyRequests {
			return fail(errors.New(i18n.T("err.rateLimited")))
		}
		return fail(errors.New(i18n.T("err.beacon", "URL", client.Base(), "Err", err)))
	}

	// Beacon 连接独立于信号：Portal 结束（已向 Beacon 发出 Close）之后才断开。
	sessionCtx, closeSession := context.WithCancel(context.Background())
	defer closeSession()
	session := client.Connect(sessionCtx, created.GetPortalId(), created.GetHostToken(), beacon.Options{})
	p := portal.New(portal.Config{
		Beacon:       session,
		PortalID:     created.GetPortalId(),
		Link:         client.PortalURL,
		HostVersion:  version,
		Capabilities: caps,
		Access:       access,
		Approve:      o.approve,
		OneTime:      o.oneTime,
		JoinCode:     !o.noJoinCode,
		Shell:        shellPath,
		FS:           fsys,
		Desktop:      desktopSrc,
		Input:        input,
		Clipboard:    clipboard,
		Audio:        audioSrc,
	})

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.Run(runCtx) }()

	if tty {
		if err := tui.Run(runCtx, p, tui.Options{User: currentUser(), Disabled: disabled, AudioOff: audioOff, Insecure: client.Insecure()}); err != nil {
			cancel()
			if runErr := <-done; !errors.Is(runErr, portal.ErrClosedByHost) {
				err = errors.Join(err, runErr)
			}
			return fail(err)
		}
		cancel()
		stop()
	} else {
		for _, d := range disabled {
			fmt.Println(d)
		}
		switch {
		case desktopSrc != nil && input == nil:
			fmt.Println(i18n.T("warn.inputUnsupported"))
		case input != nil && !input.Ready():
			fmt.Println(i18n.T("warn.inputPermission"))
		}
		if client.Insecure() {
			fmt.Println("! " + i18n.T("warn.insecureBeacon"))
		}
		logged := make(chan struct{})
		go func() {
			defer close(logged)
			tui.RunLog(os.Stdout, p.Updates(), currentUser())
		}()
		err := <-done
		// 最后几行日志写完再退出；输出端堵住时不一直等。
		select {
		case <-logged:
		case <-time.After(2 * time.Second):
		}
		return exitMessage(err)
	}
	return exitMessage(<-done)
}

func exitMessage(err error) int {
	var closed *portal.ClosedError
	switch {
	case errors.Is(err, portal.ErrClosedByHost):
		fmt.Println(i18n.T("closed.byHost"))
		return 0
	case errors.As(err, &closed):
		switch closed.Reason {
		case portalv1.DisconnectReason_DISCONNECT_REASON_REPLACED:
			return fail(errors.New(i18n.T("closed.replaced")))
		case portalv1.DisconnectReason_DISCONNECT_REASON_HOST_LOST:
			return fail(errors.New(i18n.T("closed.hostLost")))
		}
		if errors.Is(closed.Err, beacon.ErrPortalGone) {
			return fail(errors.New(i18n.T("closed.hostLost")))
		}
		return fail(errors.New(i18n.T("closed.other", "Reason", closed)))
	}
	return fail(err)
}

func currentUser() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return "?"
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
