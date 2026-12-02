// pipeline.go 受理后的装配管线（对标 4.2.0 assembleRequest 管线 + AgentSelector）：
// 决策回流 → 续跑 → 空输入 → 命令分发 → 目标解析（@点名/会话驻留）→ runPlan →
// RunRequest。与上游的差异（已在契约注明）：HITL 续跑走「决策反馈消息 + 模型
// 重提议」而非原生 pending tool_calls 重执行——Go react 尚无会话级 pending
// tool_calls 存储。
package harness

import (
	"context"
	"strings"

	"github.com/crazy-airhead/aifei-go/ai/agent/react"
	"github.com/crazy-airhead/aifei-go/log"
)

// assemble 受理后的管线（调用方已持 admit 保持——各出口负责释放或移交运行）。
func (e *Engine) assemble(ctx context.Context, session *Session, input *HarnessInput) *InputOutcome {
	text := strings.TrimSpace(input.Text)

	// 1. HITL 决策回流（卡片已豁免门禁）
	if input.Hitl != "" {
		return e.applyHitlDecision(ctx, session, input)
	}

	// 2. 续跑（空文本恢复：清挂起 → OriginalPrompt 重放）
	if input.Resume && text == "" {
		session.History().Pending(false, "")
		session.clearHitls()
		return e.newRunOutcome(session, &runPlan{
			resume: true,
			origin: input.Origin,
			cwd:    e.sessionCWD(session),
		})
	}

	// 3. 空输入
	if text == "" && len(input.Attachments) == 0 {
		return &InputOutcome{Kind: OutcomeIgnored}
	}

	// 4. 命令分发（"/" 前缀；不可识别命令按普通文本处理——上游同语义）
	if strings.HasPrefix(text, e.commandPrefix) {
		if out := e.dispatchCommand(session, input, text); out != nil {
			return out
		}
	}

	// 5. 驻留选择更新（会话选模随本次输入生效并驻留）
	if input.Model != "" {
		session.SetSelection(selModel, input.Model)
	}

	// 6. 目标解析：@点名（瞬时） → 会话驻留代理 → 主代理
	target := input.Target
	if target == "" && strings.HasPrefix(text, e.agentPrefix) {
		rest := text[len(e.agentPrefix):]
		if i := strings.IndexAny(rest, " \t\n"); i > 0 {
			target = rest[:i]
			text = strings.TrimSpace(rest[i+1:])
		} else if rest != "" {
			target = rest
			text = ""
		}
		if target != "" && text == "" {
			session.admitRelease()
			return &InputOutcome{Kind: OutcomeReply, Text: "请提供需要 " + target + " 处理的内容"}
		}
	}
	if name := session.SelectionAgent(); target == "" && name != "" {
		target = name
	}
	if target != "" && target != AgentMain {
		if def := e.agentManager.Get(target); def == nil {
			session.admitRelease()
			return &InputOutcome{Kind: OutcomeReply, Text: "未知代理：" + target + "（/help 查看可用代理）"}
		}
	}

	// 7. 提示组装（附件注记并入；per-input 系统段降级为首行【系统指令】块——
	// Go react 无请求级 system 通道，契约已注明）
	promptText := text
	if len(input.Attachments) > 0 {
		promptText = text + "\n\n[附件] " + strings.Join(input.Attachments, ", ")
	}
	if input.SystemPrompt != "" {
		promptText = "【系统指令】" + input.SystemPrompt + "\n\n" + promptText
	}

	return e.newRunOutcome(session, &runPlan{
		promptText: promptText,
		target:     target,
		origin:     input.Origin,
		cwd:        e.sessionCWD(session),
	})
}

// sessionCWD 会话工作目录（会话选择回落引擎 workspace）。
func (e *Engine) sessionCWD(s *Session) string {
	if cwd := s.SelectionCWD(); cwd != "" {
		return cwd
	}
	return e.workspace
}

// newRunOutcome 构建运行句柄裁决（onRequestAssemble 惰性钩子在运行体触发）。
func (e *Engine) newRunOutcome(s *Session, plan *runPlan) *InputOutcome {
	return &InputOutcome{
		Kind:    OutcomeTask,
		Request: &RunRequest{e: e, session: s, plan: plan, done: make(chan struct{})},
	}
}

// applyHitlDecision 审批决策回流（对标 decision 分支）：卡片决策 → 策略面
// 副作用（approve 记忆精确放行）→ 会话解挂 → 反馈消息驱动续跑。
func (e *Engine) applyHitlDecision(ctx context.Context, session *Session, input *HarnessInput) *InputOutcome {
	card := session.takeHitlCard(input.HitlCallID)
	if card == nil {
		return &InputOutcome{Kind: OutcomeReply, Text: "审批已失效：卡片不存在或已决策"}
	}

	note := strings.TrimSpace(input.HitlOutput)
	var reply string
	switch input.Hitl {
	case HitlApprove:
		e.permissionInterceptor.rememberApproval(card)
		reply = "已批准 " + card.ToolName + " 的执行"
	case HitlReject:
		reply = "已拒绝 " + card.ToolName + " 的执行"
	case HitlSkip:
		reply = "已跳过 " + card.ToolName
	default:
		return &InputOutcome{Kind: OutcomeReply, Text: "未知审批动作：" + string(input.Hitl)}
	}
	if note != "" {
		reply += "（备注：" + note + "）"
	}

	if len(session.PendingHitlCards()) == 0 {
		session.clearHitls()
	}

	// 会话忙（异常态）：决策已记录，续跑排队。admitting 是本次受理自身的
	// 保持（Handle 门禁后置位）——不视作忙；真忙 = 有活跃运行。
	resume := &HarnessInput{SessionID: session.ID, Text: "", Resume: true}
	if session.currentRun() != nil {
		session.addBacklog(resume)
		return &InputOutcome{Kind: OutcomeReply, Text: reply + "；当前运行结束后将自动续跑"}
	}

	// 解挂 + 决策反馈消息驱动续跑（模型重提议 → 已批准规则命中放行）
	session.History().Pending(false, "")
	log.Info("harness: hitl decision %s on session %s tool=%s", input.Hitl, session.ID, card.ToolName)
	return e.newRunOutcome(session, &runPlan{
		promptText: "（人工审批结果）" + reply + "。请继续处理。",
		origin:     input.Origin,
		cwd:        e.sessionCWD(session),
	})
}

// dispatchCommand 命令分发（execute(e, CommandInput, CommandOutput) 新形态）。
// 返回 nil = 非命令（按普通文本继续管线）。
func (e *Engine) dispatchCommand(s *Session, input *HarnessInput, text string) *InputOutcome {
	name, args := parseCommand(text, e.commandPrefix)
	if name == "" {
		return nil
	}
	cmd := e.commandRegistry.Get(name)
	if cmd == nil {
		return &InputOutcome{Kind: OutcomeReply, Text: "未知命令：" + name + "（/help 查看命令列表）"}
	}
	if cmd.TerminalOnly() && !input.Terminal {
		return &InputOutcome{Kind: OutcomeReply, Text: "命令 " + name + " 仅限终端使用"}
	}

	cin := &CommandInput{
		Session:     s,
		RawInput:    text,
		CommandName: name,
		Args:        args,
		Origin:      input.Origin,
		Terminal:    input.Terminal,
	}
	out := NewBufferedCommandOutput()
	if err := cmd.Execute(e, cin, out); err != nil {
		return &InputOutcome{Kind: OutcomeReply, Text: "命令执行失败：" + err.Error()}
	}

	// 命令请求代理任务（markdown 命令的 requestAgentTask 面）→ 受理运行
	if out.agentTask != "" {
		return e.newRunOutcome(s, &runPlan{
			promptText:    out.agentTask,
			modelOverride: out.agentModel,
			origin:        input.Origin,
			cwd:           e.sessionCWD(s),
		})
	}
	if t := strings.TrimSpace(out.GetText()); t != "" {
		return &InputOutcome{Kind: OutcomeReply, Text: t}
	}
	return nil
}

// commandRunnableWhenBusy 门禁豁免判定：忙碌命令（RunnableWhenBusy）直通。
func (e *Engine) commandRunnableWhenBusy(text string) bool {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, e.commandPrefix) {
		return false
	}
	name, _ := parseCommand(text, e.commandPrefix)
	if name == "" {
		return false
	}
	if cmd := e.commandRegistry.Get(name); cmd != nil {
		return cmd.RunnableWhenBusy()
	}
	return false
}

// parseCommand 命令名与参数拆分（"/name a b c"）。
func parseCommand(text, prefix string) (string, []string) {
	rest := strings.TrimPrefix(strings.TrimSpace(text), prefix)
	if rest == "" {
		return "", nil
	}
	fields := strings.Fields(rest)
	return fields[0], fields[1:]
}

// buildAgentFor 运行体构建代理（@目标/驻留代理 → 主代理；命令指定模型优先，
// 会话选模次之）。
func (e *Engine) buildAgentFor(s *Session, plan *runPlan) (*react.Agent, error) {
	name := plan.target
	if name == "" {
		name = s.SelectionAgent()
	}
	var def *AgentDefinition
	if name != "" && name != AgentMain {
		def = e.agentManager.Get(name)
	}
	if def == nil {
		def = e.mainDefinition()
	}
	sessionModel := s.SelectionModel()
	if plan.modelOverride != "" {
		sessionModel = plan.modelOverride
	}
	return e.GetAgentBuilder(def, sessionModel).Build()
}

// applyRunOptions 运行请求级选项（重试缺省 + cwd 注入 + 会话窗口 +
// onRequestAssemble 惰性钩子——adjustor 在运行体 init 时统一应用）。
func applyRunOptions(req *react.Request, e *Engine, plan *runPlan, s *Session) {
	req.Options(func(o *react.Options) {
		o.MaxRetries = 3
		o.SetSessionWindowSize(e.sessionWindowSize)
		if plan.cwd != "" {
			if o.ToolContext == nil {
				o.ToolContext = map[string]any{}
			}
			o.ToolContext[AttrCWD] = plan.cwd
		}
	})
	e.forEachExtension(func(ext Extension) {
		amend := RequestAmend{add: func(fn func(*react.Options)) {
			if fn != nil {
				req.Options(fn)
			}
		}}
		ext.OnRequestAssemble(e, reqTargetName(s), plan.isDelegated, amend)
	})
}

// reqTargetName 目标代理名（状态贡献/钩子面用）。
func reqTargetName(s *Session) string {
	if n := s.SelectionAgent(); n != "" {
		return n
	}
	return AgentMain
}
