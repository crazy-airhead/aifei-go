// input.go 统一输入面（对标 solon-ai 4.2.0 harness-core 的 HarnessInput /
// InputOrigin / BusyPolicy / RejectReason / InputOutcome / HITLAction）：
// 引擎唯一入口 Handle 的请求与裁决载体——受理（TASK）、直达回复（REPLY）、
// 忽略（IGNORED）、排队（DEFERRED）、拒绝（REJECTED）、待审批（HITL）。
package harness

import (
	"errors"
	"fmt"
	"strings"
)

// InputOrigin 输入来源（渠道/发送者/回复目标/消息 id——IM 域的定位面）。
type InputOrigin struct {
	Channel     string // im/web/api/cli/…
	SenderID    string
	ReplyTarget string
	MessageID   string
}

// String 渠道:发送者 摘要（日志面）。
func (o InputOrigin) String() string {
	if o.Channel == "" {
		return "-"
	}
	return o.Channel + ":" + o.SenderID
}

// BusyPolicy 忙碌策略（会话忙时的处置；对标 BusyPolicy）。
type BusyPolicy int

const (
	// BusyQueue 排队（缺省）：进入会话 backlog，空位释放后依序处理。
	BusyQueue BusyPolicy = iota
	// BusySteer 转向：并入当前运行（4.2.0 STEER 语义的占位——Go 侧暂以
	// 排队兜底，真正注入当前运行的 steer 通道随扩展域落地）。
	BusySteer
	// BusyReject 拒绝。
	BusyReject
)

// String 策略名。
func (p BusyPolicy) String() string {
	switch p {
	case BusySteer:
		return "steer"
	case BusyReject:
		return "reject"
	}
	return "queue"
}

// RejectReason 拒绝原因码（对标 RejectReason 的 code 面）。
type RejectReason string

const (
	RejectHitlPending        RejectReason = "hitl_pending"               // 有待审批卡片未决
	RejectBusy               RejectReason = "busy"                       // 会话忙且不可排队
	RejectAttachments        RejectReason = "attachments_not_deferrable" // 带附件不可排队
	RejectBacklogUnavailable RejectReason = "backlog_unavailable"        // 排队面不可用
	RejectNotOwner           RejectReason = "not_owner"                  // 非会话属主
	RejectEngineClosed       RejectReason = "engine_closed"              // 引擎已关闭
	RejectSessionNotFound    RejectReason = "session_not_found"          // 目标会话不存在
)

// HitlAction HITL 审批动作（approve/reject/skip）。
type HitlAction string

const (
	HitlApprove HitlAction = "approve"
	HitlReject  HitlAction = "reject"
	HitlSkip    HitlAction = "skip"
)

// ParseHitlAction 解析审批动作（大小写不敏感；空串返回 ok=false）。
func ParseHitlAction(s string) (HitlAction, bool) {
	switch HitlAction(strings.ToLower(strings.TrimSpace(s))) {
	case HitlApprove:
		return HitlApprove, true
	case HitlReject:
		return HitlReject, true
	case HitlSkip:
		return HitlSkip, true
	}
	return "", false
}

// HitlCard 待审批卡片快照（对标 HitlCard）：挂起期间驻留会话，审批决策
// 经 Handle(HitlAction) 回流。与上游的差异：callId 由 Go 生成（react
// ToolRequest 无模型侧 tool-call uuid 可取）。
type HitlCard struct {
	CallID   string         `json:"callId"`
	ToolName string         `json:"toolName"`
	Args     map[string]any `json:"args,omitempty"`
	Comment  string         `json:"comment,omitempty"` // 摘要（如 bash 命令原文）
	Decided  bool           `json:"decided"`
}

// OutcomeKind 输入裁决类型。
type OutcomeKind int

const (
	// OutcomeTask 已受理：Request 承载运行（Await/Stream/Cancel 三选二）。
	OutcomeTask OutcomeKind = iota
	// OutcomeReply 直达文本回复（命令执行/审批决策回执）。
	OutcomeReply
	// OutcomeIgnored 空输入忽略。
	OutcomeIgnored
	// OutcomeDeferred 排队受理（Position 为队列位）。
	OutcomeDeferred
	// OutcomeRejected 拒绝。
	OutcomeRejected
	// OutcomeHitl 待审批（Run 结束挂起后由 RunResult 呈现，Handle 不直接
	// 产出此形态——保留常量位对齐上游 Kind 枚举）。
	OutcomeHitl
)

// String 裁决名。
func (k OutcomeKind) String() string {
	switch k {
	case OutcomeTask:
		return "task"
	case OutcomeReply:
		return "reply"
	case OutcomeIgnored:
		return "ignored"
	case OutcomeDeferred:
		return "deferred"
	case OutcomeRejected:
		return "rejected"
	case OutcomeHitl:
		return "hitl"
	}
	return "unknown"
}

// InputOutcome Handle 的裁决（对标 InputOutcome）。
type InputOutcome struct {
	Kind     OutcomeKind
	Text     string       // REPLY/DEFERRED/REJECTED 的面向用户文案
	Reject   RejectReason // REJECTED 的原因码
	Position int          // DEFERRED 的队列位（1 起）
	Cards    []HitlCard   // HITL 未决卡片
	Request  *RunRequest  // TASK 的运行句柄

	// BesideRunning 忙碌命令旁路开出的任务轮（对标 isBesideRunning——宿主
	// 不开流，按 busy 拒绝；引擎面直用者 Await 会得到取消收口）。
	BesideRunning bool
}

// IsTask 是否受理。
func (o *InputOutcome) IsTask() bool { return o != nil && o.Kind == OutcomeTask }

// Await 便捷收口：TASK 则等待运行结束，REPLY 则文本成result，其余报错。
func (o *InputOutcome) Await() (*RunResult, error) {
	if o == nil {
		return nil, errors.New("harness: nil outcome")
	}
	switch o.Kind {
	case OutcomeTask:
		return o.Request.Await(), nil
	case OutcomeReply:
		return &RunResult{Completed: true, Text: o.Text}, nil
	}
	return nil, fmt.Errorf("harness: outcome %s not awaitable", o.Kind)
}

// HarnessInput 统一输入（对标 HarnessInput）。链式方法返回自身；零值即
// 缺省（BusyQueue、非终端、非程序输入）。
type HarnessInput struct {
	SessionID   string
	Text        string
	Attachments []string

	// Owner 发起者（属主校验：会话已有属主且不一致 → not_owner）。
	Owner string
	// Origin 来源。
	Origin InputOrigin
	// Busy 忙碌策略（缺省 BusyQueue）。
	Busy BusyPolicy
	// Program 程序输入：忙时直接拒绝不排队（对标 programRuns/busyCommand 语义）。
	Program bool
	// Terminal 终端形态输入（TerminalOnly 命令的门禁依据）。
	Terminal bool

	// Resume 续跑：空文本恢复上次运行（审批决策回流等场景）。
	Resume bool
	// Hitl 审批决策（非空即决策回流；与 Resume 组合触发续跑）。
	Hitl HitlAction
	// HitlCallID 决策对应的卡片（空 = 首张未决卡片）。
	HitlCallID string
	// HitlOutput 决策备注（拒绝原因/批准说明，注入续跑提示）。
	HitlOutput string

	// Target 目标代理（@点名；空 = 会话驻留代理再主代理）。
	Target string
	// Model 会话选模（本次输入起生效并驻留会话选择）。
	Model string
	// SystemPrompt 附加系统段（拼在代理系统提示后）。
	SystemPrompt string

	// Attrs 附加属性（写入会话 attrs）。
	Attrs map[string]any
}

// NewInput 构造输入。
func NewInput(sessionID, text string) *HarnessInput {
	return &HarnessInput{SessionID: sessionID, Text: text}
}

// Of 属主。
func (i *HarnessInput) Of(owner string) *HarnessInput { i.Owner = owner; return i }

// From 来源。
func (i *HarnessInput) From(origin InputOrigin) *HarnessInput { i.Origin = origin; return i }

// WhenBusy 忙碌策略。
func (i *HarnessInput) WhenBusy(p BusyPolicy) *HarnessInput { i.Busy = p; return i }

// AsProgram 程序输入。
func (i *HarnessInput) AsProgram(on bool) *HarnessInput { i.Program = on; return i }

// WithTerminal 终端形态。
func (i *HarnessInput) WithTerminal(on bool) *HarnessInput { i.Terminal = on; return i }

// WithResume 续跑标记。
func (i *HarnessInput) WithResume(on bool) *HarnessInput { i.Resume = on; return i }

// WithHitl 审批决策。
func (i *HarnessInput) WithHitl(action HitlAction, callID, output string) *HarnessInput {
	i.Hitl = action
	i.HitlCallID = callID
	i.HitlOutput = output
	return i
}

// WithTarget 目标代理。
func (i *HarnessInput) WithTarget(name string) *HarnessInput { i.Target = name; return i }

// WithModel 会话选模。
func (i *HarnessInput) WithModel(name string) *HarnessInput { i.Model = name; return i }

// WithSystemPrompt 附加系统段。
func (i *HarnessInput) WithSystemPrompt(s string) *HarnessInput { i.SystemPrompt = s; return i }

// WithAttachments 附件。
func (i *HarnessInput) WithAttachments(paths ...string) *HarnessInput {
	i.Attachments = append(i.Attachments, paths...)
	return i
}

// Attr 附加属性。
func (i *HarnessInput) Attr(k string, v any) *HarnessInput {
	if i.Attrs == nil {
		i.Attrs = map[string]any{}
	}
	i.Attrs[k] = v
	return i
}

// isDecisionFlow 审批决策回流（豁免 busy/hitl-pending 门）。
func (i *HarnessInput) isDecisionFlow() bool { return i.Hitl != "" || i.Resume }
