// extension.go 扩展 SPI（对标 4.2.0 HarnessExtension 全钩子面）：生命周期
// 收敛为 attach/detach（构建期一次），hot path 的 onAgentBuild 每次建代理
// 触发；运行面 onInput / onRequestAssemble / onSessionInterrupt /
// contributeSessionStatus / onSessionRemove。全部钩子有缺省实现（内嵌
// ExtensionBase 按需覆写）。goal/queue/steer/loop 四扩展域随分期落地。
package harness

import (
	"strings"

	"github.com/crazy-airhead/aifei-go/ai/agent/react"
	"github.com/crazy-airhead/aifei-go/log"
)

// RequestAmend 请求组装修正（onRequestAssemble 的修改面）：Add 追加运行
// 选项调整器（运行体 init 时统一应用——react Request 的惰性 options）。
type RequestAmend struct {
	add func(fn func(o *react.Options))
}

// Add 追加选项调整器。
func (a RequestAmend) Add(fn func(o *react.Options)) {
	if a.add != nil {
		a.add(fn)
	}
}

// Extension 引擎扩展（对标 HarnessExtension；interface extends AiSwitchable
// → IsEnabled 恒在）。
type Extension interface {
	IsEnabled() bool

	// OnAttach 挂载（引擎构建期一次 / AddExtension 运行时补触发）：在此
	// 完成自身资源构建并按需登记（对标 onAttach 的 build+addExtension）。
	OnAttach(e *Engine) error
	// OnDetach 卸载：移除登记 + 关停自身资源（对标 onDetach）。
	OnDetach(e *Engine)

	// OnAgentBuild 每次代理构建触发（hot path——只做轻量接线）。
	OnAgentBuild(e *Engine, agentName string, builder *react.Builder)
	// OnInput 输入受理后触发（准入门禁之后、assemble 之前）。
	OnInput(e *Engine, session *Session, input *HarnessInput)
	// OnRequestAssemble 请求组装时触发（运行体惰性点；isDelegated=子任务）。
	OnRequestAssemble(e *Engine, agentName string, isDelegated bool, amend RequestAmend)
	// OnSessionInterrupt 会话中断准备阶段触发（claim 之前——可登记收尾）。
	OnSessionInterrupt(e *Engine, session *Session, mode InterruptMode)
	// ContributeSessionStatus 状态快照贡献（廉价信息拼追加；会话锁外调用）。
	ContributeSessionStatus(e *Engine, session *Session, sb *strings.Builder)
	// OnSessionRemove 会话移除前触发（存储删除之前）。
	OnSessionRemove(e *Engine, session *Session)

	// IsQuiescent 是否静默（引擎池 idle 判定；缺省恒忙=不可回收）。
	IsQuiescent() bool
	// ToolNames 域外工具放行清单（权限 scope bypass 位；缺省空）。
	ToolNames() []string
}

// ExtensionBase 缺省实现（恒启用、全部无操作、静默=否）。
type ExtensionBase struct{}

func (ExtensionBase) IsEnabled() bool                                             { return true }
func (ExtensionBase) OnAttach(*Engine) error                                      { return nil }
func (ExtensionBase) OnDetach(*Engine)                                            {}
func (ExtensionBase) OnAgentBuild(*Engine, string, *react.Builder)                {}
func (ExtensionBase) OnInput(*Engine, *Session, *HarnessInput)                    {}
func (ExtensionBase) OnRequestAssemble(*Engine, string, bool, RequestAmend)       {}
func (ExtensionBase) OnSessionInterrupt(*Engine, *Session, InterruptMode)         {}
func (ExtensionBase) ContributeSessionStatus(*Engine, *Session, *strings.Builder) {}
func (ExtensionBase) OnSessionRemove(*Engine, *Session)                           {}
func (ExtensionBase) IsQuiescent() bool                                           { return false }
func (ExtensionBase) ToolNames() []string                                         { return nil }

// AddExtension 运行时补注册（attach 失败 fail-fast 不入列——上游同语义）。
func (e *Engine) AddExtension(ext Extension) error {
	if ext == nil {
		return nil
	}
	if ext.IsEnabled() {
		if err := ext.OnAttach(e); err != nil {
			return err
		}
	}
	e.mu.Lock()
	e.extensions = append(e.extensions, ext)
	e.mu.Unlock()
	return nil
}

// RemoveExtension 卸载扩展（detach 后出列）。
func (e *Engine) RemoveExtension(ext Extension) {
	e.mu.Lock()
	var kept []Extension
	for _, x := range e.extensions {
		if x == ext {
			continue
		}
		kept = append(kept, x)
	}
	e.extensions = kept
	e.mu.Unlock()
	if ext.IsEnabled() {
		ext.OnDetach(e)
	}
}

// forEachExtension 遍历启用扩展（ panicked 钩子吞掉——单扩展故障不拖垮引擎）。
func (e *Engine) forEachExtension(fn func(Extension)) {
	e.mu.Lock()
	list := append([]Extension(nil), e.extensions...)
	e.mu.Unlock()
	for _, ext := range list {
		if ext == nil || !ext.IsEnabled() {
			continue
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Warn("harness: extension hook panic: %v", r)
				}
			}()
			fn(ext)
		}()
	}
}

// isQuiescent 全部扩展静默才静默（引擎池回收门）。
func (e *Engine) isQuiescent() bool {
	q := true
	e.forEachExtension(func(ext Extension) {
		if !ext.IsQuiescent() {
			q = false
		}
	})
	return q
}
