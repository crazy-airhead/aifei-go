// Package host 引擎宿主面（对标 solon-ai 4.2.0 solon-ai-harness-host 的 Go
// 收口）：多租户引擎解析缝 + Submit 六形态处置（HTTP 状态映射）+ 事件流
// 订阅桥 + 审批决策/中断转发 + 按键引擎池。上游的 ActiveRun exactly-once、
// RunPrep、STEER 通道与 goal/queue/steer/loop 扩展域随分期落地。
//
// 契约（docs/arch/upstream-sync/2026-12-02.md）：host 是部署面而非新引擎——
// 全部语义以 harness.Engine 为准，此处只做租户路由与宿主回调桥。
package host

import (
	"context"
	"sync"
	"time"

	"github.com/crazy-airhead/aifei-go/ai/agent"
	"github.com/crazy-airhead/aifei-go/ai/harness"
)

// Engines 多租户引擎解析缝：单租户返回常量引擎；多租户接引擎池。
type Engines func(tenant string) (*harness.Engine, error)

// SingleEngines 单租户缝（引擎常量）。
func SingleEngines(e *harness.Engine) Engines {
	return func(string) (*harness.Engine, error) { return e, nil }
}

// PoolEngines 引擎池缝（按租户键取用）。
func PoolEngines(p *EnginePool) Engines {
	return func(tenant string) (*harness.Engine, error) { return p.Get(tenant) }
}

// Sink 宿主回调（IM/HTTP 桥的挂点；nil 字段跳过）。
type Sink struct {
	OnAdmitted func(tenant, sessionID string, origin harness.InputOrigin)
	OnReply    func(tenant, sessionID, text string)
	OnDeferred func(tenant, sessionID string, position int)
	OnRejected func(tenant, sessionID, reason, text string)
	OnHitl     func(tenant, sessionID string, cards []harness.HitlCard)
	OnFinished func(tenant, sessionID string, res *harness.RunResult)
}

// Host 引擎宿主门面。
type Host struct {
	engines Engines
	sink    *Sink
}

// New 构造（sink 可 nil）。
func New(engines Engines, sink *Sink) *Host {
	return &Host{engines: engines, sink: sink}
}

// Disposition 提交处置（对标 Disposition）。
type Disposition string

const (
	DispStarted  Disposition = "started"
	DispReply    Disposition = "reply"
	DispHitl     Disposition = "hitl"
	DispIgnored  Disposition = "ignored"
	DispDeferred Disposition = "deferred"
	DispRejected Disposition = "rejected"
)

// SubmitResult 提交回执（HTTPStatus 对标 httpStatus：DEFERRED→202、
// NOT_OWNER→307、ENGINE_CLOSED→503、REJECTED→409、其余 200）。
type SubmitResult struct {
	Disposition Disposition
	HTTPStatus  int
	Outcome     *harness.InputOutcome
}

// Submit 受理输入（TASK 时后台驱动运行——host 面：受理即执行，终态经
// Sink.OnFinished/OnHitl 回调）。
func (h *Host) Submit(ctx context.Context, tenant string, input *harness.HarnessInput) (*SubmitResult, error) {
	e, err := h.engine(tenant)
	if err != nil {
		return &SubmitResult{Disposition: DispRejected, HTTPStatus: 503}, err
	}
	out := e.Handle(ctx, input)
	return h.route(tenant, e, out), nil
}

// Decide 审批决策回流（受理即续跑）。
func (h *Host) Decide(ctx context.Context, tenant, sessionID, callID string,
	action harness.HitlAction, note string) (*SubmitResult, error) {
	input := harness.NewInput(sessionID, "").WithHitl(action, callID, note)
	return h.Submit(ctx, tenant, input)
}

// Interrupt 中断会话（转发引擎两阶段 claim；用户停止语义）。
func (h *Host) Interrupt(tenant, sessionID string) *harness.InterruptResult {
	e, err := h.engine(tenant)
	if err != nil {
		return &harness.InterruptResult{}
	}
	return e.Interrupt(sessionID, harness.InterruptAll)
}

// Status 会话状态转发。
func (h *Host) Status(tenant, sessionID string) harness.SessionStatus {
	e, err := h.engine(tenant)
	if err != nil {
		return harness.SessionStatus{SessionID: sessionID}
	}
	return e.Status(sessionID)
}

// Stream 事件流订阅（RunRequest 事件的 channel 桥——上游 Flux<HostSignal>
// 的 Go 形态）：事件 chan 在终态后关闭；终态经 resCh 投递一次。非 TASK 处置
// 时两 chan 为 nil（以 SubmitResult 为准）。
func (h *Host) Stream(ctx context.Context, tenant string, input *harness.HarnessInput) (
	<-chan *agent.Event, <-chan *harness.RunResult, *SubmitResult, error) {
	e, err := h.engine(tenant)
	if err != nil {
		return nil, nil, &SubmitResult{Disposition: DispRejected, HTTPStatus: 503}, err
	}
	out := e.Handle(ctx, input)
	if !out.IsTask() {
		return nil, nil, h.route(tenant, e, out), nil
	}

	evCh := make(chan *agent.Event, 64)
	resCh := make(chan *harness.RunResult, 1)
	sessionID := out.Request.SessionID()
	go func() {
		res := out.Request.Stream(agent.EventSinkFunc(func(ev *agent.Event) error {
			select {
			case evCh <- ev:
			case <-ctx.Done():
			}
			return nil
		}))
		close(evCh)
		resCh <- res
		h.fireFinish(tenant, sessionID, res)
	}()
	return evCh, resCh, &SubmitResult{Disposition: DispStarted, HTTPStatus: 200, Outcome: out}, nil
}

// ---- 内部 ----

// engine 引擎解析（closed 容错）。
func (h *Host) engine(tenant string) (*harness.Engine, error) {
	return h.engines(tenant)
}

// route 裁决路由：宿主回调 + HTTP 状态映射（host.route by InputOutcome.Kind
// 的 Go 对应）。
func (h *Host) route(tenant string, e *harness.Engine, out *harness.InputOutcome) *SubmitResult {
	if out == nil {
		return &SubmitResult{Disposition: DispIgnored, HTTPStatus: 200}
	}
	sessionID := ""
	if out.IsTask() && out.Request != nil {
		sessionID = out.Request.SessionID()
	}
	switch out.Kind {
	case harness.OutcomeTask:
		if out.BesideRunning {
			// 忙碌命令旁路开出的任务轮：不开流，按 busy 拒绝（上游
			// dispositionOf 同款）
			if h.sink != nil && h.sink.OnRejected != nil {
				h.sink.OnRejected(tenant, sessionID, string(harness.RejectBusy), "会话正忙，忙碌命令不能触发新任务")
			}
			return &SubmitResult{Disposition: DispRejected, HTTPStatus: 409, Outcome: out}
		}
		if h.sink != nil && h.sink.OnAdmitted != nil {
			h.sink.OnAdmitted(tenant, sessionID, harness.InputOrigin{})
		}
		go func() {
			res := out.Request.Await()
			h.fireFinish(tenant, sessionID, res)
		}()
		return &SubmitResult{Disposition: DispStarted, HTTPStatus: 200, Outcome: out}
	case harness.OutcomeReply:
		if h.sink != nil && h.sink.OnReply != nil {
			h.sink.OnReply(tenant, sessionID, out.Text)
		}
		return &SubmitResult{Disposition: DispReply, HTTPStatus: 200, Outcome: out}
	case harness.OutcomeDeferred:
		if h.sink != nil && h.sink.OnDeferred != nil {
			h.sink.OnDeferred(tenant, sessionID, out.Position)
		}
		return &SubmitResult{Disposition: DispDeferred, HTTPStatus: 202, Outcome: out}
	case harness.OutcomeRejected:
		status := 409
		switch out.Reject {
		case harness.RejectNotOwner:
			status = 307
		case harness.RejectEngineClosed:
			status = 503
		}
		if h.sink != nil && h.sink.OnRejected != nil {
			h.sink.OnRejected(tenant, sessionID, string(out.Reject), out.Text)
		}
		return &SubmitResult{Disposition: DispRejected, HTTPStatus: status, Outcome: out}
	case harness.OutcomeHitl:
		if h.sink != nil && h.sink.OnHitl != nil {
			h.sink.OnHitl(tenant, sessionID, out.Cards)
		}
		return &SubmitResult{Disposition: DispHitl, HTTPStatus: 200, Outcome: out}
	}
	return &SubmitResult{Disposition: DispIgnored, HTTPStatus: 200, Outcome: out}
}

// fireFinish 终态回调（挂起 → OnHitl；其余 → OnFinished）。
func (h *Host) fireFinish(tenant, sessionID string, res *harness.RunResult) {
	if h.sink == nil || res == nil {
		return
	}
	if res.Suspended() && h.sink.OnHitl != nil {
		h.sink.OnHitl(tenant, sessionID, res.HitlCards)
	}
	if h.sink.OnFinished != nil {
		h.sink.OnFinished(tenant, sessionID, res)
	}
}

// EnginePool 按键引擎缓存 + 静默回收（对标 HarnessEnginePool 的 Go 简面：
// Get 惰建；CloseIdle 回收静默引擎——isQuiescent 门禁）。
type EnginePool struct {
	mu      sync.Mutex
	engines map[string]*harness.Engine
	lastUse map[string]time.Time
	factory func(key string) (*harness.Engine, error)
}

// NewEnginePool 构造。
func NewEnginePool(factory func(key string) (*harness.Engine, error)) *EnginePool {
	return &EnginePool{
		engines: map[string]*harness.Engine{},
		lastUse: map[string]time.Time{},
		factory: factory,
	}
}

// Get 取引擎（惰建；失败透传）。
func (p *EnginePool) Get(key string) (*harness.Engine, error) {
	p.mu.Lock()
	if e, ok := p.engines[key]; ok {
		p.lastUse[key] = time.Now()
		p.mu.Unlock()
		return e, nil
	}
	p.mu.Unlock()

	e, err := p.factory(key)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.engines[key] = e
	p.lastUse[key] = time.Now()
	p.mu.Unlock()
	return e, nil
}

// Warmup 预热（按 key 预建引擎，首输入免惰建延迟；返回失败数——对标
// HarnessHost.warmup）。
func (p *EnginePool) Warmup(keys ...string) int {
	failed := 0
	for _, key := range keys {
		if _, err := p.Get(key); err != nil {
			failed++
		}
	}
	return failed
}

// CloseIdle 回收静默引擎（空闲超过 olderThan 且 IsQuiescent；返回关闭数）。
func (p *EnginePool) CloseIdle(olderThan time.Duration) int {
	p.mu.Lock()
	var victims []*harness.Engine
	for key, e := range p.engines {
		if time.Since(p.lastUse[key]) >= olderThan && e.IsQuiescent() {
			victims = append(victims, e)
			delete(p.engines, key)
			delete(p.lastUse, key)
		}
	}
	p.mu.Unlock()
	for _, e := range victims {
		e.Shutdown()
	}
	return len(victims)
}

// ShutdownAll 全量关停（进程退出面）。
func (p *EnginePool) ShutdownAll() {
	p.mu.Lock()
	list := make([]*harness.Engine, 0, len(p.engines))
	for _, e := range p.engines {
		list = append(list, e)
	}
	p.engines = map[string]*harness.Engine{}
	p.lastUse = map[string]time.Time{}
	p.mu.Unlock()
	for _, e := range list {
		e.Shutdown()
	}
}
