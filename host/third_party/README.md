# third_party

## pion-interceptor

`github.com/pion/interceptor` v0.1.51（MIT，见其中的 LICENSE），由 `host/go.mod` 的 `replace` 指向这里。只改了一处：

- `internal/cc/feedback_adapter.go`：TWCC 发送记录从 250 个包加大到 16384 个（`feedbackHistorySize`）。原来 16 Mbps 时只够约 0.2 秒，拥塞链路上 feedback 晚到几百毫秒，对应的包已经被挤出记录，GCC 拿不到任何确认、估计冻住几十秒（3 Mbps 限速下复现，见 docs/roadmap.md 实验 §5）。测试里依赖旧大小的用例改用这个常量，另加 `TestFeedbackAdapterTWCCLateFeedback`。

升级 pion/interceptor 时：上游合入同类修改后删掉 `replace` 和这个目录；否则把新版复制过来、重新打上这处修改。
