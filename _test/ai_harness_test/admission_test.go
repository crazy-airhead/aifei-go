// admission_test.go 受理门禁回归（对标 SessionControl.admit 口径）：挂起态
// 豁免忙碌命令、beside-running 任务轮（引擎标记 + 宿主不开流按 busy 拒绝）。
package ai_harness_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/crazy-airhead/aifei-go/ai/harness"
	"github.com/crazy-airhead/aifei-go/ai/harness/host"
)

// peekCommand 忙碌可执行命令（RunnableWhenBusy 门禁豁免）；askTask=true 时
// 命令请求代理任务（beside-running 面）。
type peekCommand struct {
	harness.CommandBase
	askTask bool
}

func (c *peekCommand) Name() string           { return "peek" }
func (c *peekCommand) Description() string    { return "忙时可用的查看命令" }
func (c *peekCommand) RunnableWhenBusy() bool { return true }

func (c *peekCommand) Execute(e *harness.Engine, in *harness.CommandInput, out harness.CommandOutput) error {
	if c.askTask {
		out.RequestAgentTask("命令触发的任务", "")
		return nil
	}
	out.Println("peek-ok")
	return nil
}

// TestHarnessHitlPendingAdmitsBusyCommand 挂起态：普通输入拒绝 HITL_PENDING，
// 忙碌命令在旁放行（上游 exempt = hitlDecision ∥ resume ∥ busyCommand）。
func TestHarnessHitlPendingAdmitsBusyCommand(t *testing.T) {
	f := newFakeOpenAI(t, toolCallJSON("shell", `{"command":"sudo rm x"}`))
	e := newTestEngine(t, f, harness.WithHitlEnabled(true))
	e.CommandRegistry().Register(&peekCommand{})

	res := e.Handle(context.Background(), harness.NewInput("s", "清理 x")).Request.Await()
	if !res.Suspended() || len(res.HitlCards) != 1 {
		t.Fatalf("应挂起：%+v", res)
	}

	if out := e.Handle(context.Background(), harness.NewInput("s", "别的事")); out.Kind != harness.OutcomeRejected ||
		out.Reject != harness.RejectHitlPending {
		t.Fatalf("挂起态普通输入应拒绝：%v %v", out.Kind, out.Reject)
	}
	if out := e.Handle(context.Background(), harness.NewInput("s", "/peek")); out.Kind != harness.OutcomeReply ||
		!strings.Contains(out.Text, "peek-ok") {
		t.Fatalf("挂起态忙碌命令应放行：%v %q", out.Kind, out.Text)
	}
}

// TestHarnessBesideRunningTaskRejected 忙碌命令触发任务轮：引擎面标记
// beside-running（直用者取消收口）；宿主面不开流按 busy 拒绝 409。
func TestHarnessBesideRunningTaskRejected(t *testing.T) {
	f := newFakeOpenAI(t, finalJSON("主任务完成"))
	f.delay = 300 * time.Millisecond
	e := newTestEngine(t, f)
	e.CommandRegistry().Register(&peekCommand{askTask: true})

	out := e.Handle(context.Background(), harness.NewInput("s", "慢任务"))
	if !out.IsTask() {
		t.Fatalf("主任务应受理：%v", out.Kind)
	}
	done := make(chan *harness.RunResult, 1)
	go func() { done <- out.Request.Await() }()
	waitFor(t, 2*time.Second, func() bool { return e.Status("s").Busy })

	// 引擎面：TASK + beside-running 标记；直用 Await 得取消收口
	ask := e.Handle(context.Background(), harness.NewInput("s", "/peek"))
	if !ask.IsTask() || !ask.BesideRunning {
		t.Fatalf("忙碌命令任务应标记 beside-running：%v %+v", ask.Kind, ask)
	}
	if res := ask.Request.Await(); !res.Cancelled {
		t.Fatalf("旁路任务直用应取消收口：%+v", res)
	}

	// 宿主面：不开流按 busy 拒绝（409）
	h := host.New(host.SingleEngines(e), nil)
	sub, err := h.Submit(context.Background(), "t1", harness.NewInput("s", "/peek"))
	if err != nil {
		t.Fatal(err)
	}
	if sub.Disposition != host.DispRejected || sub.HTTPStatus != 409 {
		t.Fatalf("宿主应按 busy 拒绝：%v %d", sub.Disposition, sub.HTTPStatus)
	}

	// 受理保持已收口：主轮结束后会话可继续受理
	<-done
	waitFor(t, 2*time.Second, func() bool { return !e.Status("s").Busy })
	if next := e.Handle(context.Background(), harness.NewInput("s", "后续输入")); !next.IsTask() {
		t.Fatalf("受理窗口应已恢复：%v %q", next.Kind, next.Text)
	}
}
