// run.go 受理后的运行句柄（对标 host RunHandle + InputOutcome.request +
// RunOutcome 的 Go 收口）：惰性启动——Await/Stream 恰一次触发运行；运行体
// 挂 Session 运行态（cancel 代际），终态后驱动 backlog 依序补位。
package harness

import (
	"context"
	"runtime"
	"sync"
	"time"

	"github.com/crazy-airhead/aifei-go/ai/agent"
	"github.com/crazy-airhead/aifei-go/log"
)

// RunResult 一次运行的终态（对标 RunOutcome 核心面）。
type RunResult struct {
	// Completed 正常结束（有最终回答）。
	Completed bool
	// Cancelled 被取消/中断收尾（ctx 取消——react 映射空 assistant）。
	Cancelled bool
	// Failed 执行失败。
	Failed bool
	// Err 失败原因。
	Err error
	// Text 最终回答（取消时可能为空）。
	Text string
	// HitlCards 运行结束时的未决审批卡片（挂起运行的标志面）。
	HitlCards []HitlCard
	// SessionID 运行所属会话。
	SessionID string

	// ran 运行体确曾执行（attachRun 成功）——afterRun 只对真正运行过的
	// 请求收口（未运行即 Cancelled 的不摘运行态、不清场）。
	ran bool
}

// Suspended 是否以挂起收尾（有待审批卡片）。
func (r *RunResult) Suspended() bool { return r != nil && len(r.HitlCards) > 0 }

// RunRequest 受理句柄：装配产物（目标代理/提示/会话）+ 惰性运行体。
// 三入口互斥由 once 保证：Await（无事件）/ Stream（带事件）触发运行，
// Cancel 在运行前取消（运行后走 Session.Interrupt）。
type RunRequest struct {
	e       *Engine
	session *Session
	plan    *runPlan

	once   sync.Once
	done   chan struct{}
	result *RunResult
}

// runPlan 装配计划（pipeline 产出；运行时才解释——onRequestAssemble 的
// 惰性点）。
type runPlan struct {
	promptText    string
	resume        bool
	isDelegated   bool
	target        string // @点名目标代理（瞬时——不入会话驻留）
	modelOverride string
	cwd           string
	origin        InputOrigin
}

// SessionID 所属会话。
func (r *RunRequest) SessionID() string { return r.session.ID }

// Await 阻塞至运行结束（无事件流）。
func (r *RunRequest) Await() *RunResult {
	r.ensureRun(nil)
	<-r.done
	return r.result
}

// Stream 触发运行并转发过程事件（agent.Event 全族），阻塞至结束。
// sink 为 nil 等价 Await。
func (r *RunRequest) Stream(sink agent.EventSink) *RunResult {
	r.ensureRun(sink)
	<-r.done
	return r.result
}

// Cancel 运行前取消（已启动/已结束返回 false——走 Session.Interrupt）。
func (r *RunRequest) Cancel() bool {
	select {
	case <-r.done:
		return false
	default:
	}
	fired := false
	r.once.Do(func() {
		fired = true
		r.result = &RunResult{Cancelled: true, SessionID: r.session.ID}
		close(r.done)
	})
	return fired
}

// ensureRun 触发运行体（恰一次；sink 允许 nil）。
func (r *RunRequest) ensureRun(sink agent.EventSink) {
	r.once.Do(func() {
		r.done = make(chan struct{})
		go func() {
			defer close(r.done)
			r.result = r.execute(sink)
			// 终态收口：摘运行态 + 结束轮清场 + backlog 依序补位
			// （未运行的请求不收口——摘别人的运行态）
			if r.result.ran {
				r.e.afterRun(r.session, r.plan, r.result)
			}
		}()
	})
}

// execute 运行体：构建代理 → react 流式执行（run ctx 挂会话运行态）→ 终态。
func (r *RunRequest) execute(sink agent.EventSink) *RunResult {
	result := &RunResult{SessionID: r.session.ID}

	// 运行态挂载（受理窗口已过——此处必然空闲；失败即竞态，按取消收口）
	runCtx, cancel := context.WithCancel(context.Background())
	rs := &runState{ctx: runCtx, cancel: cancel, origin: r.plan.origin, start: time.Now()}
	if !r.session.attachRun(rs) {
		// 运行位被占（宿主降级轮/竞态）：受理保持一并收口；ran 不置位——
		// 收口循环跳过 afterRun（运行位属于在跑的那一轮，不能摘）
		r.session.admitRelease()
		return &RunResult{Cancelled: true, SessionID: r.session.ID}
	}
	r.session.admitRelease()
	result.ran = true

	ag, err := r.e.buildAgentFor(r.session, r.plan)
	if err != nil {
		result.Failed = true
		result.Err = err
		return result
	}

	req := ag.Prompt(r.plan.promptText).Session(r.session.History())
	applyRunOptions(req, r.e, r.plan, r.session)

	var text string
	streamSink := sink
	wrap := agent.EventSinkFunc(func(ev *agent.Event) error {
		if ev != nil && ev.Kind == agent.KindRunEnd {
			text = ev.Text
		}
		if streamSink != nil {
			return streamSink.OnEvent(ev)
		}
		return nil
	})

	if err := req.Stream(runCtx, wrap); err != nil {
		result.Failed = true
		result.Err = err
	} else if runCtx.Err() != nil {
		result.Cancelled = true
	} else {
		result.Completed = true
		result.Text = text
	}

	// 挂起收口：暴露未决审批卡片
	if cards := r.session.PendingHitlCards(); len(cards) > 0 {
		result.HitlCards = cards
	}
	return result
}

// afterRun 终态收口：摘运行态 → 扩展/任务清场（结束轮）→ backlog 补位循环。
func (e *Engine) afterRun(s *Session, plan *runPlan, result *RunResult) {
	s.detachRun()

	// 子任务队列：排队中任务按上游「每轮生命周期」清场（运行中不受影响）
	e.taskTalent.endRound(s)

	// 失败日志（上游由 sink.finished 承载；Go 面向日志）
	if result != nil && result.Failed && result.Err != nil {
		log.Warn("harness: session %s run failed: %v", s.ID, result.Err)
	}

	// backlog 依序补位：出队 → handle(fromDrain 旁路) → 运行（串行链，直到队空）
	for {
		next := s.popBacklog()
		if next == nil {
			return
		}
		out := e.handle(context.Background(), next, true)
		if out.IsTask() && out.Request != nil {
			out.Request.ensureRun(nil)
			<-out.Request.done
			// 循环继续：afterRun（该次运行的）再次进入本函数
			continue
		}
		if out.Kind == OutcomeDeferred {
			// 竞态退回（外部输入先占了运行位/受理在途）：有活跃运行时其
			// afterRun 会再次驱动补位，本轮让位；仅受理在途（微秒级、且
			// 不产生运行的可能）时让出时间片重试，避免积压滞留无人驱动
			if s.currentRun() != nil {
				return
			}
			runtime.Gosched()
		}
		// REPLY/REJECTED/IGNORED：输入已消费，继续下一条
	}
}
