# third_party

## pion-interceptor

`github.com/pion/interceptor` v0.1.51（MIT，见其中的 LICENSE），由 `host/go.mod` 的 `replace` 指向这里。改了两处：

- `internal/cc/feedback_adapter.go`：TWCC 发送记录从 250 个包加大到 16384 个（`feedbackHistorySize`）。原来 16 Mbps 时只够约 0.2 秒，拥塞链路上 feedback 晚到几百毫秒，对应的包已经被挤出记录，GCC 拿不到任何确认、估计冻住几十秒（3 Mbps 限速下复现，见 docs/roadmap.md 实验 §5）。测试里依赖旧大小的用例改用这个常量，另加 `TestFeedbackAdapterTWCCLateFeedback`。
- `pkg/gcc`：app-limited 处理。`rate_calculator.go` 按发送时间另算发送速率（同一 500 ms 窗口，丢了的包也算），`rate_controller.go` 在发送不到目标一半时（`appLimited`）增长保持不变、拥塞时按 0.85 × 目标下调，而不是 0.85 × 接收速率。原来静止画面只发 40–80 kbps，一次 overuse 估计就从 7.4 Mbps 掉到 68 kbps；而乘性增长只在接收速率高于目标时才封顶，静止时估计每秒涨 8%，3 Mbps 的链路上涨到 4–7 Mbps（见 docs/roadmap.md 实验 §5）。用发送速率而不是接收速率判断，因为拥塞时接收速率同样远低于目标。测试：`TestRateControllerDecreaseWhenSending`（不是 app-limited 时行为不变）、`TestRateControllerAppLimitedDecrease`、`TestRateControllerAppLimitedHold`、`TestRateCalculatorSentRate`、`TestRateCalculatorSparseBursts`。发送速率按整个窗口算：每 530 ms 一次的突发（光标闪烁）只跨几十微秒，按首尾间隔算会得出几百 Mbps，绕过 app-limited 判断。

升级 pion/interceptor 时：上游合入同类修改后删掉 `replace` 和这个目录；否则把新版复制过来、重新打上这些修改。
