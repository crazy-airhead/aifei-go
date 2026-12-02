// backlog_drain_test.go 多积压排水回归：afterRun 补位循环走 fromDrain 旁路
// （engine.handle 的「积压未清不许插队」子句只拦外部新输入）。回归钉：
// 会话忙期间排队 ≥2 条输入，首运行结束后应依序全部执行完——修复前弹出
// 队首后余量仍非空、busyNow 恒真，弹出的输入被反复塞回（排水活锁，
// Await 永挂、排水 goroutine 自旋）。另钉工具组语义：`*` 不含 task、
// `**` 含 task（4.2.0 ToolName：TOOL_ALL_PUBLIC ≠ TOOL_ALL_FULL）。
package ai_harness_test

import (
	"context"
	"testing"
	"time"

	"github.com/crazy-airhead/aifei-go/ai/harness"
)

func TestHarnessBusyQueueMultiDrain(t *testing.T) {
	f := newFakeOpenAI(t)
	f.delay = 300 * time.Millisecond
	e := newTestEngine(t, f)

	out := e.Handle(context.Background(), harness.NewInput("s", "慢任务"))
	if !out.IsTask() {
		t.Fatalf("首个输入应受理：%v", out.Kind)
	}
	driven := make(chan struct{})
	go func() { out.Request.Await(); close(driven) }() // 惰性运行体：Await 驱动
	waitFor(t, 2*time.Second, func() bool { return e.Status("s").Busy })

	// 忙碌窗口连排两条（修复前：≥2 条即触发排水活锁）
	for i, text := range []string{"排队一", "排队二"} {
		d := e.Handle(context.Background(), harness.NewInput("s", text))
		if d.Kind != harness.OutcomeDeferred || d.Position != i+1 {
			t.Fatalf("%s 应排队第 %d 位：%v pos=%d", text, i+1, d.Kind, d.Position)
		}
	}

	// 首运行结束 → 补位逐条执行（模型共命中 3 次）。done 在 afterRun（含
	// 排水链）收口后才关闭——Await 返回即排水完毕；限时看门狗令活锁快速
	// 失败而非撑满包超时
	select {
	case <-driven:
	case <-time.After(15 * time.Second):
		t.Fatal("排水活锁：首运行结束后多积压未依序补位（Await 永挂）")
	}
	if got := f.count(); got != 3 {
		t.Fatalf("应恰 3 次模型调用（1 慢 + 2 补位）：%d", got)
	}
	waitFor(t, 5*time.Second, func() bool { return !e.Status("s").Busy })
}

func TestHarnessToolGroupStarVsStarStar(t *testing.T) {
	f := newFakeOpenAI(t)

	// `*` 公开组：不含 task 四件
	eStar := newTestEngine(t, f, harness.WithDefaultTools("*"))
	if _, err := eStar.Call(context.Background(), "q"); err != nil {
		t.Fatal(err)
	}
	names := toolNamesOf(f.request(t, 0))
	for _, want := range []string{"task", "task_start", "task_wait", "task_stop"} {
		if names[want] {
			t.Fatalf("`*` 公开组不应含 %s：%v", want, names)
		}
	}
	if !names["read"] || !names["webfetch"] {
		t.Fatalf("`*` 应含公开工具：%v", names)
	}

	// `**` 完整组：含 task 四件（私有域）
	eFull := newTestEngine(t, f, harness.WithDefaultTools("**"))
	if _, err := eFull.Call(context.Background(), "q"); err != nil {
		t.Fatal(err)
	}
	names = toolNamesOf(f.request(t, 1))
	for _, want := range []string{"task", "task_start", "task_wait", "task_stop"} {
		if !names[want] {
			t.Fatalf("`**` 完整组应含 %s：%v", want, names)
		}
	}

	// 引擎便捷缺省（不配工具）= `*` + task：主代理保住委派能力（裸引擎无
	// 工具池，公开组仅剩名单无可挂实现——task 组经 talent 恒可挂）
	eDef, err := harness.NewEngine(harness.WithModel(f.model(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eDef.Shutdown)
	if _, err := eDef.Call(context.Background(), "q"); err != nil {
		t.Fatal(err)
	}
	names = toolNamesOf(f.request(t, 2))
	for _, want := range []string{"task", "task_start", "task_wait", "task_stop"} {
		if !names[want] {
			t.Fatalf("便捷缺省应含 task 组 %s：%v", want, names)
		}
	}
}
