// factory.go 代理工厂（对标 harness.agent.AgentFactory 4.2.0 形态）：
// definition → react.Builder。要点——工具组展开（task → task_* 四件）；
// generate 已在上游 4.2.0 移除（列出即告警忽略）；非主代理挂
// AgentPermissionGuard（DENY⇒拒绝，ASK⇒同样拒绝——无人值守的子代理面）；
// 扩展 onAgentBuild 全量触发（hot path）。工具名映射按 Go 已有 talents 收窄
// （Java 的 terminal/code/memory/skill/lsp 族经 ToolMapper 缝对接）。
package harness

import (
	"strings"

	"github.com/crazy-airhead/aifei-go/ai"
	"github.com/crazy-airhead/aifei-go/ai/agent/react"
	"github.com/crazy-airhead/aifei-go/log"
)

// 工具组常量（Java TOOL_ALL_PUBLIC/TOOL_ALL_FULL/TOOL_PI 的 Go 收窄版）：
// * = 全部公开工具——不含 task/hitl 私有域（4.2.0 ToolName 语义：task 是
// 委派私器，`*`≠`**`）；** = 公开 + 私有（task 组 + hitl 挂载标记）；
// pi = 读/写/执行最小集。
var (
	toolAllPublic = []string{"read", "write", "glob", "zip", "unzip", "shell", "python", "nodejs",
		"clock", "apply-diff", "apply-patch", "webfetch", "websearch"}
	toolAllFull = append(append([]string{}, toolAllPublic...), "task", "hitl")
	toolPi      = []string{"read", "write", "shell"}
)

// taskToolGroup task 工具组展开（对标 ToolName.task → {task, task_start,
// task_wait, task_stop}）。
var taskToolGroup = []string{ToolTask, ToolTaskStart, ToolTaskWait, ToolTaskStop}

// ToolMapper 工具名 → 工具实例的解析缝（缺省 defaultToolMapper 按 Go talent
// 工具名直配；后续 terminal/code/memory talent 解锁后经此注入）。
type ToolMapper func(engine *Engine, name string) (ai.FunctionTool, bool)

// SetToolMapper 注入自定义解析器（引擎级）。
func (e *Engine) SetToolMapper(m ToolMapper) {
	e.mu.Lock()
	e.toolMapper = m
	e.mu.Unlock()
}

// defaultToolMapper 缺省映射：直接以工具名在引擎工具池按名匹配。
func defaultToolMapper(engine *Engine, name string) (ai.FunctionTool, bool) {
	for _, tool := range engine.toolPool {
		if tool != nil && tool.Name() == name {
			return tool, true
		}
	}
	return nil, false
}

// GetAgentBuilder definition → react.Builder（对标 AgentFactory.create）。
// sessionModel 为会话选中模型名（definition.model 优先）。
func (e *Engine) GetAgentBuilder(def *AgentDefinition, sessionModel string) *react.Builder {
	model := e.model(sessionModel)
	if def.Metadata.Model != "" {
		if m := e.ModelOrNil(def.Metadata.Model); m != nil {
			model = m
		}
	}
	isMain := def.Name() == AgentMain
	builder := react.NewBuilder(model).
		Name(def.Name()).
		MaxTurns(e.maxTurns).
		AutoRethink(e.autoRethink).
		SessionWindow(e.sessionWindowSize)

	if def.Metadata.Description != "" {
		builder.Role(def.Metadata.Description)
	}
	if def.SystemPrompt != "" {
		builder.Instruction(def.SystemPrompt)
	}

	// 工具接线（tools 空 = 不接任何工具——上游同语义）
	disallowed := map[string]bool{}
	for _, t := range def.Metadata.DisallowedTools {
		disallowed[t] = true
	}
	for _, t := range e.disallowedTools {
		disallowed[t] = true
	}
	names := expandToolNames(def.Metadata.Tools)
	clockAdded := false
	taskWanted := false
	for _, name := range names {
		if disallowed[name] {
			continue
		}
		if name == "generate" {
			// 4.2.0 已移除动态生成：告警一次后忽略（上游 warn+skip 同款）
			e.warnOnce("generate", "harness: 'generate' tool was removed in solon-ai 4.2.0; ignoring")
			continue
		}
		if isTaskTool(name) {
			taskWanted = true
			continue // 组展开工具统一由 talent 承载
		}
		if tool, ok := e.toolMapper(e, name); ok {
			builder.ToolAdd(tool)
			if !clockAdded {
				// 有任何工具时补 clock（上游同款收尾）
				if c, ok := e.toolMapper(e, "clock"); ok {
					builder.ToolAdd(c)
					clockAdded = true
				}
			}
		} else if !isReservedToolName(name) {
			log.Warn("harness: tool '%s' not available (talent not migrated?)", name)
		}
	}

	// 子任务调度 talent（task 组任一出现即挂——四工具一体）
	if taskWanted && !disallowed[ToolTask] {
		builder.TalentAdd(e.taskTalent)
	}

	// 拦截器：权限/HITL（hitl 显式列出或引擎启用）+ 上下文压缩 + StopLoop
	if containsTool(names, "hitl") || e.hitlEnabled {
		builder.InterceptorAdd(e.permissionInterceptor)
	}
	if e.compressionInterceptor != nil {
		builder.InterceptorAdd(e.compressionInterceptor)
	}
	// StopLoop 默认豁免 task_wait：无参逐个收结果参数恒 {}，指纹恒定，入窗会对
	// 正常后台收集流造成确定性误报（等待/收集类调用不构成动作身份）
	builder.InterceptorAdd(react.NewStopLoopInterceptorOf(3, 8).ExcludeTools(ToolTaskWait))

	// 子代理权限守卫（非主代理：DENY⇒拒绝，ASK⇒同样拒绝——无人值守面；
	// 主代理依赖 HITL 挂起链）
	if !isMain {
		builder.InterceptorAdd(newAgentPermissionGuard(def))
	}

	// 权限规则（agent 级 delta 经 attr 携带，策略侧合并）
	if len(def.Metadata.PermissionRules) > 0 {
		builder.Attr(AttrPermissionContext, &PermissionContext{Rules: def.Metadata.PermissionRules})
	}

	// 工作目录注入（工具上下文；运行体按会话 cwd 覆盖）
	if e.workspace != "" {
		builder.ToolContextPut(AttrCWD, e.workspace)
	}

	// 扩展 onAgentBuild（每次构建全量触发——上游无 isEnabled 过滤，
	// Go 统一过滤面）
	e.forEachExtension(func(ext Extension) {
		ext.OnAgentBuild(e, def.Name(), builder)
	})
	return builder
}

// AttrCWD 工具上下文键。
const AttrCWD = "__cwd"

// AttrPermissionContext agent 级权限规则 attr 键。
const AttrPermissionContext = "__permissionContext"

// newAgentPermissionGuard 子代理权限守卫（对标 AgentPermissionGuard）：
// 只看自身 def 规则（绝不回全局表）；DENY/ASK 一律拒绝并以结果文案回模型
// （Go 链终点标错误——错误类别随 ToolResult.IsError）。
func newAgentPermissionGuard(def *AgentDefinition) react.Interceptor {
	rules := &PermissionContext{Rules: def.Metadata.PermissionRules}
	engine := NewPermissionEngine()
	return &agentPermissionGuard{def: def, rules: rules, engine: engine}
}

type agentPermissionGuard struct {
	react.InterceptorBase
	def    *AgentDefinition
	rules  *PermissionContext
	engine *PermissionEngine
}

func (g *agentPermissionGuard) InterceptTool(req *ai.ToolRequest, chain *ai.ToolChain) *ai.ToolResult {
	d := g.engine.Evaluate(req.Name(), req.Args(), g.rules, BehaviorAllow)
	switch d {
	case BehaviorDeny:
		return &ai.ToolResult{IsError: true,
			Text: "工具 " + req.Name() + " 已被子代理权限策略拒绝（" + g.def.Name() + "）"}
	case BehaviorAsk:
		return &ai.ToolResult{IsError: true,
			Text: "工具 " + req.Name() + " 需要人工确认，而子代理无人值守——已拒绝（" + g.def.Name() + "）。请改用主代理可放行的方式完成任务。"}
	}
	return chain.DoIntercept(req)
}

// isTaskTool 是否 task 组工具。
func isTaskTool(name string) bool {
	for _, n := range taskToolGroup {
		if n == name {
			return true
		}
	}
	return false
}

// isReservedToolName 保留工具名（无实现也不告警——hitl 是拦截器挂载标记，
// task 组由 talent 承载）。
func isReservedToolName(name string) bool {
	return name == "hitl" || isTaskTool(name)
}

// expandToolNames 通配展开（** 完整组含私有 / * 公开组不含 task / pi 最小集 /
// task 组展开；其余原样）。
func expandToolNames(tools []string) []string {
	var out []string
	for _, t := range tools {
		switch t {
		case "**":
			out = append(out, toolAllFull...)
		case "*":
			out = append(out, toolAllPublic...)
		case "pi":
			out = append(out, toolPi...)
		default:
			out = append(out, t)
		}
	}
	return out
}

func containsTool(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

// GetAgentOrMain 按名构建代理（空/未知名 → 主代理；不可用定义回主代理并告警
// ——上游 getAgentOrMain 同语义）。
func (e *Engine) GetAgentOrMain(name string) (*react.Agent, error) {
	if name == "" || name == AgentMain {
		return e.buildMainAgent()
	}
	if !e.agentManager.IsAvailable(name) {
		log.Warn("harness: agent '%s' unavailable, falling back to main", name)
		return e.buildMainAgent()
	}
	return e.GetAgentBuilder(e.agentManager.Get(name), "").Build()
}

// mainDefinition 主代理定义（每次构建——会话选模/扩展热插拔即时生效）。
func (e *Engine) mainDefinition() *AgentDefinition {
	return NewDefinitionBuilder(AgentMain).
		Primary(true).
		Description("主代理").
		ToolsAdd(e.defaultTools...).
		SystemPrompt(e.systemPrompt).
		Build()
}

// buildMainAgent 构建主代理。
func (e *Engine) buildMainAgent() (*react.Agent, error) {
	return e.GetAgentBuilder(e.mainDefinition(), "").Build()
}

// MainAgent 主代理（构建返回；兼容面——运行体经 buildAgentFor 按会话装配）。
func (e *Engine) MainAgent() *react.Agent {
	ag, err := e.buildMainAgent()
	if err != nil {
		log.Error("harness: main agent build failed: %v", err)
		return nil
	}
	return ag
}

// model 缺省/回退模型。
func (e *Engine) model(sessionModel string) *ai.ChatModel {
	if sessionModel != "" {
		if m := e.ModelOrNil(sessionModel); m != nil {
			return m
		}
	}
	if e.defaultModel != nil {
		return e.defaultModel
	}
	for _, m := range e.models {
		return m
	}
	return nil
}

// warnOnce 引擎级一次性告警（generate 移除提示等）。
func (e *Engine) warnOnce(key, format string) {
	e.mu.Lock()
	if e.warned == nil {
		e.warned = map[string]bool{}
	}
	first := !e.warned[key]
	e.warned[key] = true
	e.mu.Unlock()
	if first {
		log.Warn("%s", format)
	}
}

// normalizeToolName 工具名归一（list → read 域；edit → apply-diff）。
func normalizeToolName(name string) string {
	switch name {
	case "ls", "list":
		return "read"
	case "edit":
		return "apply-diff"
	case "bash", "sh":
		return "shell"
	}
	return strings.TrimSpace(name)
}
