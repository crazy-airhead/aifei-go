// session.go 会话运行时（对标 4.2.0 SessionEngine 聚合面 + SessionRegistry）：
// 引擎侧每会话的属性/驻留选择/backlog/待审批卡片/运行句柄（cancel 代际），
// 以及代理历史会话（agent.Session）的持有。上游的属性键族（principal/scope/
// skills/mcps）随对应域分期落地，此处先固化运行核心面。
package harness

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crazy-airhead/aifei-go/ai/agent"
)

// SessionStatus 会话状态快照（对标 SessionStatus；Facts 为扩展贡献面）。
type SessionStatus struct {
	SessionID           string   `json:"sessionId"`
	Busy                bool     `json:"busy"`
	ActiveRunCount      int      `json:"activeRunCount"`
	PendingHitl         int      `json:"pendingHitl"`
	CancelGeneration    int64    `json:"cancelGeneration"`
	Admitting           bool     `json:"admitting"`
	RunningSubtaskCount int      `json:"runningSubtaskCount"`
	Facts               []string `json:"facts,omitempty"`
}

// IsOccupied 是否占用（受理中/运行中/待审批）。
func (s SessionStatus) IsOccupied() bool {
	return s.Admitting || s.Busy || s.PendingHitl > 0
}

// IsRemovable 是否可移除（未占用且无子任务）。
func (s SessionStatus) IsRemovable() bool {
	return !s.IsOccupied() && s.RunningSubtaskCount <= 0
}

// runState 一次运行的运行态（cancel 代际 claim 的对象——中断两阶段摘除 +
// 推进代际，运行体观测 ctx.Done 收尾）。
type runState struct {
	ctx    context.Context
	cancel context.CancelFunc
	origin InputOrigin
	start  time.Time
}

// Session 引擎侧会话（对标 harness Session：admission/backlog/hitl/run 的
// 单点状态；sync 后字段一律经 mu 保护）。
type Session struct {
	ID       string
	ParentID string // 子任务会话指向父会话（taskId 即子会话 id）
	Owner    string

	mu         sync.Mutex
	attrs      map[string]any
	selections map[string]any // 会话驻留选择（model/cwd/agent）
	backlog    []*HarnessInput
	hitls      []*HitlCard // 未决审批卡片
	admitting  bool

	cancelGen atomic.Int64
	run       atomic.Pointer[runState] // 当前活跃运行（atomic claim）

	history agent.Session // 代理历史会话（react 轨迹宿主）
}

// Attrs 属性表（引擎包内使用；返回引用由调用方自律）。
func (s *Session) Attrs() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attrs == nil {
		s.attrs = map[string]any{}
	}
	return s.attrs
}

// Selection 读取会话驻留选择（model/cwd/agent）。
func (s *Session) Selection(key string) (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.selections[key]
	return v, ok
}

// SetSelection 写会话驻留选择。
func (s *Session) SetSelection(key string, v any) {
	s.mu.Lock()
	if s.selections == nil {
		s.selections = map[string]any{}
	}
	s.selections[key] = v
	s.mu.Unlock()
}

// SetSelections 批量写驻留选择（输入 Attrs 归并）。
func (s *Session) SetSelections(m map[string]any) {
	if len(m) == 0 {
		return
	}
	s.mu.Lock()
	if s.selections == nil {
		s.selections = map[string]any{}
	}
	for k, v := range m {
		s.selections[k] = v
	}
	s.mu.Unlock()
}

// SelectionModel 会话选中模型名。
func (s *Session) SelectionModel() string {
	if v, ok := s.Selection(selModel); ok {
		if str, ok := v.(string); ok {
			return str
		}
	}
	return ""
}

// SelectionAgent 会话驻留代理名。
func (s *Session) SelectionAgent() string {
	if v, ok := s.Selection(selAgent); ok {
		if str, ok := v.(string); ok {
			return str
		}
	}
	return ""
}

// SelectionCWD 会话工作目录（空回落引擎 workspace）。
func (s *Session) SelectionCWD() string {
	if v, ok := s.Selection(selCWD); ok {
		if str, ok := v.(string); ok {
			return str
		}
	}
	return ""
}

// History 代理历史会话。
func (s *Session) History() agent.Session { return s.history }

// admitHold 受理保持（assemble 窗口内占位——并发输入在门禁处让路）。
func (s *Session) admitHold() {
	s.mu.Lock()
	s.admitting = true
	s.mu.Unlock()
}

// admitRelease 释放受理保持。
func (s *Session) admitRelease() {
	s.mu.Lock()
	s.admitting = false
	s.mu.Unlock()
}

// attachRun 挂运行态（已有活跃运行返回 false——调用方应走忙路）。
func (s *Session) attachRun(rs *runState) bool {
	return s.run.CompareAndSwap(nil, rs)
}

// detachRun 摘运行态（不取消、不推进代际——正常收口用）。
func (s *Session) detachRun() { s.run.Store(nil) }

// claimRun 中断两阶段一：原子摘除当前运行 + 推进 cancel 代际（对标
// SessionRuns.claim——generation 递增使后续老代际操作失效）。Preempt 让位
// 语义不推进代际（上游 PREEMPT_STREAM 同款）。返回被摘运行（无活跃运行时
// rs 为 nil）。
func (s *Session) claimRun(advance bool) (*runState, int64) {
	rs := s.run.Swap(nil)
	if advance {
		return rs, s.cancelGen.Add(1)
	}
	return rs, s.cancelGen.Load()
}

// currentRun 只读取运行态。
func (s *Session) currentRun() *runState { return s.run.Load() }

// addBacklog 排队（返回队列位，1 起）。
func (s *Session) addBacklog(in *HarnessInput) int {
	s.mu.Lock()
	s.backlog = append(s.backlog, in)
	n := len(s.backlog)
	s.mu.Unlock()
	return n
}

// popBacklog 出队。
func (s *Session) popBacklog() *HarnessInput {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.backlog) == 0 {
		return nil
	}
	in := s.backlog[0]
	s.backlog = s.backlog[1:]
	return in
}

// clearBacklog 清队（InterruptAll 语义；返回被丢弃条数）。
func (s *Session) clearBacklog() int {
	s.mu.Lock()
	n := len(s.backlog)
	s.backlog = nil
	s.mu.Unlock()
	return n
}

// backlogLen 队长。
func (s *Session) backlogLen() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.backlog)
}

// addHitlCard 登记待审批卡片。
func (s *Session) addHitlCard(card *HitlCard) {
	s.mu.Lock()
	s.hitls = append(s.hitls, card)
	s.mu.Unlock()
}

// PendingHitlCards 未决卡片快照。
func (s *Session) PendingHitlCards() []HitlCard {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []HitlCard
	for _, c := range s.hitls {
		if c != nil && !c.Decided {
			out = append(out, *c)
		}
	}
	return out
}

// takeHitlCard 取待决卡片（callID 空 = 首张未决）；标 decided。
func (s *Session) takeHitlCard(callID string) *HitlCard {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.hitls {
		if c == nil || c.Decided {
			continue
		}
		if callID == "" || c.CallID == callID {
			c.Decided = true
			return c
		}
	}
	return nil
}

// resolveHitlCard 只读取卡片（不标 decided——Reject/Skip 时同步改存储规则用）。
func (s *Session) resolveHitlCard(callID string) *HitlCard {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.hitls {
		if c == nil || c.Decided {
			continue
		}
		if callID == "" || c.CallID == callID {
			return c
		}
	}
	return nil
}

// clearHitls 清空已决卡片（全部决策回流后收口）。
func (s *Session) clearHitls() {
	s.mu.Lock()
	var kept []*HitlCard
	for _, c := range s.hitls {
		if c != nil && !c.Decided {
			kept = append(kept, c)
		}
	}
	s.hitls = kept
	s.mu.Unlock()
}

// Status 状态快照（subtask 计数由 TaskTalent 注入）。
func (s *Session) Status(subtasks int) SessionStatus {
	rs := s.currentRun()
	s.mu.Lock()
	admitting := s.admitting
	pending := 0
	for _, c := range s.hitls {
		if c != nil && !c.Decided {
			pending++
		}
	}
	s.mu.Unlock()
	st := SessionStatus{
		SessionID:        s.ID,
		CancelGeneration: s.cancelGen.Load(),
		Admitting:        admitting,
		PendingHitl:      pending,
	}
	if rs != nil {
		st.Busy = true
		st.ActiveRunCount = 1
	}
	st.RunningSubtaskCount = subtasks
	return st
}

// 会话驻留选择键。
const (
	selModel = "model"
	selAgent = "agent"
	selCWD   = "cwd"
)

// ---- 会话注册表（Engine 侧）----

// GetSession 取会话（无则 nil——对标 getSession(id, false)）。
func (e *Engine) GetSession(id string) *Session {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sessions[id]
}

// GetOrNewSession 取/建会话（history 懒建——代理历史会话与引擎侧会话同 id）。
func (e *Engine) GetOrNewSession(id string) *Session {
	if id == "" {
		id = DefaultSessionID
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if s, ok := e.sessions[id]; ok {
		return s
	}
	s := &Session{
		ID:      id,
		attrs:   map[string]any{},
		history: agent.NewMemorySession(id),
	}
	e.sessions[id] = s
	return s
}

// RemoveSession 移除会话（扩展 onSessionRemove 先行；运行中拒绝）。
func (e *Engine) RemoveSession(id string) bool {
	e.mu.Lock()
	s := e.sessions[id]
	e.mu.Unlock()
	if s == nil {
		return false
	}
	if !s.Status(e.taskTalent.runningCount(s.ID)).IsRemovable() {
		return false
	}
	e.forEachExtension(func(ext Extension) {
		ext.OnSessionRemove(e, s)
	})
	e.mu.Lock()
	delete(e.sessions, id)
	e.mu.Unlock()
	return true
}

// SessionIDs 会话 id 列表。
func (e *Engine) SessionIDs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, 0, len(e.sessions))
	for id := range e.sessions {
		out = append(out, id)
	}
	return out
}

// DefaultSessionID 缺省会话 id。
const DefaultSessionID = "main"
