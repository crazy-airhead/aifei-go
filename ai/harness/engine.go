// engine.go 容器主类（对标 solon-ai 4.2.0 HarnessEngine 重构态）：统一入口
// Handle（受理门禁 → assemble 管线 → RunRequest 驱动），取代旧 prompt()/Call
// 直调形态。受理裁决六形态：TASK/REPLY/IGNORED/DEFERRED/REJECTED/HITL。
package harness

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/crazy-airhead/aifei-go/ai"
	"github.com/crazy-airhead/aifei-go/log"
)

// Engine 编码代理容器（4.2.0 形态：会话注册表 + 运行句柄 + 命令面 + 扩展面）。
type Engine struct {
	mu sync.Mutex

	models           map[string]*ai.ChatModel
	defaultModel     *ai.ChatModel
	defaultModelName string

	toolPool        []ai.FunctionTool // 工具池（ToolMapper 按名解析的源）
	toolMapper      ToolMapper
	defaultTools    []string // 主代理工具集
	disallowedTools []string

	agentManager           *AgentManager
	commandRegistry        *CommandRegistry
	permissionInterceptor  *PermissionInterceptor
	compressionInterceptor *CompressionInterceptor
	taskTalent             *TaskTalent
	extensions             []Extension

	sessions map[string]*Session
	warned   map[string]bool
	closed   bool

	workspace           string
	systemPrompt        string
	maxTurns            int
	autoRethink         bool
	sessionWindowSize   int
	hitlEnabled         bool
	subagentConcurrency int
	commandPrefix       string
	agentPrefix         string
}

// Option 引擎选项。
type Option func(*Engine)

// WithWorkspace 工作目录（工具上下文 AttrCWD 注入；会话 cwd 选择优先）。
func WithWorkspace(dir string) Option { return func(e *Engine) { e.workspace = dir } }

// WithSystemPrompt 主代理系统提示追加段。
func WithSystemPrompt(sp string) Option { return func(e *Engine) { e.systemPrompt = sp } }

// WithDefaultTools 主代理工具集。
func WithDefaultTools(tools ...string) Option {
	return func(e *Engine) { e.defaultTools = append(e.defaultTools, tools...) }
}

// WithDisallowedTools 全局禁用工具。
func WithDisallowedTools(tools ...string) Option {
	return func(e *Engine) { e.disallowedTools = append(e.disallowedTools, tools...) }
}

// WithModel 模型注册（首个为缺省）。
func WithModel(m *ai.ChatModel, names ...string) Option {
	return func(e *Engine) {
		name := ""
		if len(names) > 0 {
			name = names[0]
		} else if m != nil {
			name = m.Config().Name
		}
		if name == "" {
			name = "default"
		}
		e.models[name] = m
		if e.defaultModel == nil {
			e.defaultModel = m
			e.defaultModelName = name
		}
	}
}

// WithDefaultModel 缺省模型名。
func WithDefaultModel(name string) Option {
	return func(e *Engine) {
		e.defaultModelName = name
		if m, ok := e.models[name]; ok {
			e.defaultModel = m
		}
	}
}

// WithTools 工具池追加（ToolMapper 按名解析的源）。
func WithTools(tools ...ai.FunctionTool) Option {
	return func(e *Engine) { e.toolPool = append(e.toolPool, tools...) }
}

// WithTalent 能力包的工具并入工具池。
func WithTalent(t ai.Talent) Option {
	return func(e *Engine) {
		if t == nil || !t.IsEnabled() {
			return
		}
		e.toolPool = append(e.toolPool, t.Tools(nil)...)
	}
}

// WithAgentCatalogDir 自定义代理目录（AgentManager 回源）。
func WithAgentCatalogDir(dir string) Option {
	return func(e *Engine) {
		if m, err := NewAgentManager(dir); err == nil {
			e.agentManager = m
		}
	}
}

// WithPermissionRule 全局权限规则（并入拦截器记忆上下文）。
func WithPermissionRule(rules ...PermissionRule) Option {
	return func(e *Engine) {
		e.permissionInterceptor.memory = e.permissionInterceptor.memory.AddRule(rules...)
	}
}

// WithHitlEnabled HITL 启用（缺省 false——上游同款）。
func WithHitlEnabled(on bool) Option { return func(e *Engine) { e.hitlEnabled = on } }

// WithMaxTurns 回合上限（缺省 20）。
func WithMaxTurns(n int) Option {
	return func(e *Engine) {
		if n > 0 {
			e.maxTurns = n
		}
	}
}

// WithSessionWindowSize 会话窗口（缺省 12）。
func WithSessionWindowSize(n int) Option { return func(e *Engine) { e.sessionWindowSize = n } }

// WithSubagentDefaultConcurrency 子任务并行缺省上限（缺省 5，钳制 [1,10]
// ——上游 subagentDefaultConcurrency 0→5 / >10→10 的归一口径）。
func WithSubagentDefaultConcurrency(n int) Option {
	return func(e *Engine) { e.subagentConcurrency = normalizeConcurrency(n) }
}

// WithCommandPrefix 命令前缀（缺省 "/"）。
func WithCommandPrefix(p string) Option { return func(e *Engine) { e.commandPrefix = p } }

// WithAgentPrefix 代理点名前缀（缺省 "@"）。
func WithAgentPrefix(p string) Option { return func(e *Engine) { e.agentPrefix = p } }

// WithExtension 扩展注册（构建期 OnAttach；失败 fail-fast）。
func WithExtension(ext Extension) Option {
	return func(e *Engine) { e.extensions = append(e.extensions, ext) }
}

// WithCommandDir 命令目录加载（markdown 自定义命令）。
func WithCommandDir(dir string) Option {
	return func(e *Engine) {
		if err := e.commandRegistry.LoadDir(dir); err != nil {
			log.Warn("harness: command dir load: %v", err)
		}
	}
}

// NewEngine 构造（对标 Builder.build：装配 → 扩展 attach 逐个触发）。
func NewEngine(opts ...Option) (*Engine, error) {
	e := &Engine{
		models:              map[string]*ai.ChatModel{},
		sessions:            map[string]*Session{},
		maxTurns:            20,
		autoRethink:         true,
		sessionWindowSize:   12,
		subagentConcurrency: DefaultSubagentConcurrency,
		commandPrefix:       "/",
		agentPrefix:         "@",
		toolMapper:          defaultToolMapper,
	}
	e.agentManager, _ = NewAgentManager("")
	e.commandRegistry = NewCommandRegistry()
	registerBuiltinCommands(e.commandRegistry)
	e.permissionInterceptor = NewPermissionInterceptor()

	for _, o := range opts {
		o(e)
	}

	// 会话级解析缝（权限拦截器 → 引擎会话：卡片登记/挂起）
	e.permissionInterceptor.sessionResolver = func(id string) *Session {
		return e.GetSession(id)
	}

	// 内置能力包（子任务 task_* 四件）
	e.taskTalent = NewTaskTalent(e, e.subagentConcurrency)

	// 上下文压缩拦截器（Composite[KeyInfo, Hierarchical]，100/0.75——装配同款）
	e.compressionInterceptor = NewCompressionInterceptor(CompositeStrategy{
		Strategies: []CompressionStrategy{KeyInfoExtractionStrategy{}, HierarchicalCompressionStrategy{}},
	})
	e.compressionInterceptor.SetConfig(func(c *CompressionInterceptorConfig) {
		c.MaxMessages = 100
		c.MaxContextRatio = 0.75
	})

	// 缺省工具集（* 公开组不含 task——4.2.0 语义；主代理便捷缺省显式补
	// task 保住委派能力。上游 options.tools 缺省为空、由宿主配置决定）
	if len(e.defaultTools) == 0 {
		e.defaultTools = []string{"*", "task"}
	}

	// 扩展 attach（构建期一次性；失败 fail-fast——上游 onAttach 同语义）
	for _, ext := range e.extensions {
		if !ext.IsEnabled() {
			continue
		}
		if err := ext.OnAttach(e); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// ---- 构件访问器 ----

// AgentManager 代理管理器。
func (e *Engine) AgentManager() *AgentManager { return e.agentManager }

// CommandRegistry 命令注册表。
func (e *Engine) CommandRegistry() *CommandRegistry { return e.commandRegistry }

// PermissionInterceptor 权限拦截器。
func (e *Engine) PermissionInterceptor() *PermissionInterceptor { return e.permissionInterceptor }

// CompressionInterceptor 上下文压缩拦截器。
func (e *Engine) CompressionInterceptor() *CompressionInterceptor { return e.compressionInterceptor }

// TaskTalent 子任务能力包。
func (e *Engine) TaskTalent() *TaskTalent { return e.taskTalent }

// Workspace 工作目录。
func (e *Engine) Workspace() string { return e.workspace }

// CommandPrefix 命令前缀。
func (e *Engine) CommandPrefix() string { return e.commandPrefix }

// IsClosed 引擎是否已关闭。
func (e *Engine) IsClosed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closed
}

// ---- 模型管理 ----

// ModelOrNil 按名取模型（缺 nil）。
func (e *Engine) ModelOrNil(name string) *ai.ChatModel {
	e.mu.Lock()
	defer e.mu.Unlock()
	if name == "" {
		return e.defaultModel
	}
	return e.models[name]
}

// AddModel 模型注册。
func (e *Engine) AddModel(name string, m *ai.ChatModel) {
	e.mu.Lock()
	e.models[name] = m
	if e.defaultModelName == "" || e.defaultModelName == name {
		e.defaultModel = m
		if e.defaultModelName == "" {
			e.defaultModelName = name
		}
	}
	e.mu.Unlock()
}

// SetDefaultModel 缺省模型切换。
func (e *Engine) SetDefaultModel(name string) {
	e.mu.Lock()
	e.defaultModelName = name
	e.defaultModel = e.models[name]
	e.mu.Unlock()
}

// AllowTool 工具级放行（规则记忆）。
func (e *Engine) AllowTool(name string) {
	e.mu.Lock()
	e.permissionInterceptor.memory = e.permissionInterceptor.memory.AddRule(AllowRule(name))
	e.mu.Unlock()
}

// DisallowTool 工具级禁用。
func (e *Engine) DisallowTool(name string) {
	e.mu.Lock()
	e.disallowedTools = append(e.disallowedTools, name)
	e.mu.Unlock()
}

// ---- 会话驻留选择 ----

// SetSessionModel 会话选模。
func (e *Engine) SetSessionModel(sessionID, model string) {
	e.GetOrNewSession(sessionID).SetSelection(selModel, model)
}

// SetSessionAgent 会话驻留代理。
func (e *Engine) SetSessionAgent(sessionID, name string) {
	e.GetOrNewSession(sessionID).SetSelection(selAgent, name)
}

// SetSessionCWD 会话工作目录（工具上下文 AttrCWD 覆盖引擎 workspace）。
func (e *Engine) SetSessionCWD(sessionID, dir string) {
	e.GetOrNewSession(sessionID).SetSelection(selCWD, dir)
}

// ---- 统一入口 ----

// Handle 统一输入入口（对标 handle(HarnessInput) → InputOutcome）：门禁
// （closed/owner/hitl-pending/busy）→ assemble 管线。ctx 仅约束受理过程
// （运行体独立 ctx——上游 engine 自持 executor 的 Go 对应）。
func (e *Engine) Handle(ctx context.Context, input *HarnessInput) *InputOutcome {
	return e.handle(ctx, input, false)
}

// handle 受理实现。fromDrain 标记 afterRun 补位循环的内部旁路：弹出的队首
// 本身就是队列顺序，「积压未清不许插队」子句只拦外部新输入——否则多积压
// 时弹出后余量仍非空、busyNow 恒真，弹出的输入被反复塞回（排水活锁）。
// 其余门禁（closed/owner/hitl-pending/活跃运行/受理在途）全量适用。
func (e *Engine) handle(ctx context.Context, input *HarnessInput, fromDrain bool) *InputOutcome {
	if input == nil {
		return &InputOutcome{Kind: OutcomeIgnored}
	}
	if e.IsClosed() {
		return e.rejected(RejectEngineClosed, "引擎已关闭，不再受理输入")
	}
	session := e.GetOrNewSession(input.SessionID)

	// 属主：首输入确立，其后不一致拒绝（SessionOwnership LOCAL 的最小面）
	session.mu.Lock()
	if session.Owner == "" && input.Owner != "" {
		session.Owner = input.Owner
	} else if session.Owner != "" && input.Owner != "" && input.Owner != session.Owner {
		session.mu.Unlock()
		return e.rejected(RejectNotOwner, "会话由 "+session.Owner+" 发起，输入者无权操作")
	}
	session.mu.Unlock()

	if len(input.Attrs) > 0 {
		session.SetSelections(input.Attrs)
	}

	e.forEachExtension(func(ext Extension) {
		ext.OnInput(e, session, input)
	})

	// 门禁：hitl-pending / busy（豁免口径对标 SessionControl.admit——决策回流
	// 与忙碌命令在挂起/忙态旁放行）
	decisionFlow := input.isDecisionFlow()
	busyCommand := e.commandRunnableWhenBusy(input.Text)
	st := session.Status(e.taskTalent.runningCount(session.ID))
	if st.PendingHitl > 0 && !decisionFlow && !busyCommand {
		return e.rejected(RejectHitlPending, fmt.Sprintf(
			"有 %d 项工具调用等待审批，请先通过审批决策（approve/reject/skip）继续", st.PendingHitl))
	}
	// 忙态含积压未清（对标 hasPendingBacklog——补位窗口的新输入不许插队，先进先出；
	// 补位循环自身的弹出走 fromDrain 旁路，见 handle 注释）
	busyNow := st.Busy || st.Admitting || (!fromDrain && session.backlogLen() > 0)
	if busyNow && !decisionFlow && !busyCommand {
		switch {
		case input.Program || input.Busy == BusyReject:
			return e.rejected(RejectBusy, "会话正忙，本次为程序输入/拒绝策略，未受理")
		case len(input.Attachments) > 0:
			return e.rejected(RejectAttachments, "会话正忙，带附件输入不可排队")
		case strings.TrimSpace(input.Text) == "":
			return &InputOutcome{Kind: OutcomeIgnored}
		default: // BusyQueue / BusySteer（steer 通道未落地，排队兜底）
			pos := session.addBacklog(input)
			return &InputOutcome{Kind: OutcomeDeferred, Position: pos,
				Text: fmt.Sprintf("会话正忙，已排队（第 %d 位）", pos)}
		}
	}

	session.admitHold()
	wasBusy := busyNow
	out := e.assemble(ctx, session, input)
	if !out.IsTask() {
		session.admitRelease()
	} else if wasBusy && busyCommand {
		// 忙碌命令旁路开出的任务轮：标记 beside-running 并当场收口受理保持
		// （宿主不开流按 busy 拒绝——上游 dispositionOf 同款；保持若不释放
		// 会堵住后续输入的受理窗口）
		out.BesideRunning = true
		session.admitRelease()
	}
	return out
}

// rejected 拒绝裁决。
func (e *Engine) rejected(reason RejectReason, text string) *InputOutcome {
	return &InputOutcome{Kind: OutcomeRejected, Reject: reason, Text: text}
}

// HandleText 便捷一问一答（受理 → 阻塞等待终态）。排队/待审批态返回错误
// ——交互面请直接用 Handle 自行驱动。
func (e *Engine) HandleText(ctx context.Context, sessionID, text string) (string, error) {
	out := e.Handle(ctx, NewInput(sessionID, text))
	if out.IsTask() {
		res := out.Request.Await()
		if res.Failed {
			return "", res.Err
		}
		return res.Text, nil
	}
	switch out.Kind {
	case OutcomeReply:
		return out.Text, nil
	case OutcomeRejected:
		return "", fmt.Errorf("harness: %s: %s", out.Reject, out.Text)
	}
	return "", fmt.Errorf("harness: outcome %s", out.Kind)
}

// Call 最便捷入口（缺省会话；兼容旧一问一答习惯）。
func (e *Engine) Call(ctx context.Context, input string) (string, error) {
	return e.HandleText(ctx, DefaultSessionID, input)
}

// ---- 中断 ----

// InterruptMode 中断形态（对标 InterruptMode）。
type InterruptMode int

const (
	// InterruptAll 用户停止：取消当前运行 + 清 backlog + 推进代际。
	InterruptAll InterruptMode = iota
	// InterruptCancelStream 程序停止当前流：取消 + 推进代际（backlog 保留）。
	InterruptCancelStream
	// InterruptPreemptStream 仅停流：取消不推进代际（让位语义）。
	InterruptPreemptStream
)

// InterruptResult 中断结果（对标 InterruptPlan 收口面）。
type InterruptResult struct {
	Stopped          bool  // 是否有活跃运行被取消
	CancelGeneration int64 // 代际（claim 后值）
	Dropped          int   // InterruptAll 清掉的 backlog 条数
}

// Interrupt 中断会话（两阶段：扩展登记 → claim（摘运行态+推进代际）→ 取消
// ——对标 prepareInterrupt/commit；取消消息写入历史的上游细节暂缓，运行
// 以 ctx 取消收尾）。
func (e *Engine) Interrupt(sessionID string, mode InterruptMode) *InterruptResult {
	session := e.GetSession(sessionID)
	if session == nil {
		return &InterruptResult{}
	}
	e.forEachExtension(func(ext Extension) {
		ext.OnSessionInterrupt(e, session, mode)
	})
	rs, gen := session.claimRun(mode != InterruptPreemptStream)
	res := &InterruptResult{CancelGeneration: gen}
	if rs != nil {
		rs.cancel()
		res.Stopped = true
	}
	if mode == InterruptAll {
		res.Dropped = session.clearBacklog()
		res.Stopped = true
	}
	return res
}

// ---- 状态/生命周期 ----

// Status 会话状态快照（扩展状态贡献并入 Facts）。
func (e *Engine) Status(sessionID string) SessionStatus {
	s := e.GetSession(sessionID)
	if s == nil {
		return SessionStatus{SessionID: sessionID}
	}
	st := s.Status(e.taskTalent.runningCount(s.ID))
	var facts []string
	var sb strings.Builder
	e.forEachExtension(func(ext Extension) {
		sb.Reset()
		ext.ContributeSessionStatus(e, s, &sb)
		if sb.Len() > 0 {
			facts = append(facts, sb.String())
		}
	})
	st.Facts = facts
	return st
}

// Shutdown 关停：closed 置位 → 全会话 InterruptAll → 子任务停链 → 扩展 detach。
func (e *Engine) Shutdown() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	ids := make([]string, 0, len(e.sessions))
	for id := range e.sessions {
		ids = append(ids, id)
	}
	e.mu.Unlock()

	for _, id := range ids {
		e.Interrupt(id, InterruptAll)
	}
	e.taskTalent.stopAll()

	e.mu.Lock()
	list := append([]Extension(nil), e.extensions...)
	e.mu.Unlock()
	for _, ext := range list {
		if ext.IsEnabled() {
			ext.OnDetach(e)
		}
	}
}

// IsQuiescent 引擎是否静默（无活跃会话占用且扩展静默——引擎池回收门）。
func (e *Engine) IsQuiescent() bool {
	if e.IsClosed() {
		return true
	}
	e.mu.Lock()
	list := make([]*Session, 0, len(e.sessions))
	for _, s := range e.sessions {
		list = append(list, s)
	}
	e.mu.Unlock()
	for _, s := range list {
		// 积压未清视同占用（对标 isIdle 的 hasPendingBacklog——补位窗口不回收）
		if s.Status(e.taskTalent.runningCount(s.ID)).IsOccupied() || s.backlogLen() > 0 {
			return false
		}
	}
	return e.isQuiescent()
}
