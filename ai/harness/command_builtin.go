// command_builtin.go 内置命令（对标 4.2.0 内置 clear/continue/help/interrupt/
// model/rerun/rewind 的 Go 可落地面）：help/interrupt/model/clear 四件；
// rerun/rewind/continue 依赖上游运行历史回溯存储，随运行历史域分期落地。
package harness

import (
	"fmt"
	"strings"
)

// registerBuiltinCommands 内置命令注册（NewEngine 装配）。
func registerBuiltinCommands(r *CommandRegistry) {
	r.Register(&helpCommand{})
	r.Register(&interruptCommand{})
	r.Register(&modelCommand{})
	r.Register(&clearCommand{})
}

// helpCommand 命令清单。
type helpCommand struct{ CommandBase }

func (c *helpCommand) Name() string        { return "help" }
func (c *helpCommand) Description() string { return "查看可用命令与代理" }

func (c *helpCommand) Execute(e *Engine, in *CommandInput, out CommandOutput) error {
	out.Println("可用命令：")
	for _, cmd := range e.CommandRegistry().All() {
		line := "/" + cmd.Name()
		if cmd.Description() != "" {
			line += " — " + cmd.Description()
		}
		out.Println("  " + line)
	}
	if agents := e.AgentManager().Agents(); len(agents) > 0 {
		out.Println("")
		out.Println("可用代理（@点名）：")
		for _, def := range agents {
			out.Println("  @" + def.Name() + " — " + def.Metadata.Description)
		}
	}
	return nil
}

// interruptCommand 中断当前运行（用户停止语义；忙时可执行）。
type interruptCommand struct{ CommandBase }

func (c *interruptCommand) Name() string           { return "interrupt" }
func (c *interruptCommand) Description() string    { return "停止当前会话的运行与排队输入" }
func (c *interruptCommand) RunnableWhenBusy() bool { return true }

func (c *interruptCommand) Execute(e *Engine, in *CommandInput, out CommandOutput) error {
	res := e.Interrupt(in.Session.ID, InterruptAll)
	if res.Stopped {
		msg := "已停止当前运行"
		if res.Dropped > 0 {
			msg += fmt.Sprintf("，并丢弃 %d 条排队输入", res.Dropped)
		}
		out.Println(msg)
	} else {
		out.Println("当前没有运行中的任务")
	}
	return nil
}

// modelCommand 会话选模（无参查看）。
type modelCommand struct{ CommandBase }

func (c *modelCommand) Name() string { return "model" }
func (c *modelCommand) Description() string {
	return "查看或切换会话模型（/model [名称]）"
}
func (c *modelCommand) RunnableWhenBusy() bool { return true }

func (c *modelCommand) Execute(e *Engine, in *CommandInput, out CommandOutput) error {
	if in.ArgCount() == 0 {
		if cur := in.Session.SelectionModel(); cur != "" {
			out.Println("当前模型：" + cur)
		} else {
			out.Println("当前模型：（缺省）")
		}
		var names []string
		e.mu.Lock()
		for name := range e.models {
			names = append(names, name)
		}
		e.mu.Unlock()
		if len(names) > 0 {
			out.Println("可用模型：" + strings.Join(names, ", "))
		}
		return nil
	}
	name := in.ArgAt(0)
	if e.ModelOrNil(name) == nil {
		out.Println("未知模型：" + name)
		return nil
	}
	e.SetSessionModel(in.Session.ID, name)
	out.Println("会话模型已切换：" + name)
	return nil
}

// clearCommand 清空会话历史。
type clearCommand struct{ CommandBase }

func (c *clearCommand) Name() string        { return "clear" }
func (c *clearCommand) Description() string { return "清空会话历史" }

func (c *clearCommand) Execute(e *Engine, in *CommandInput, out CommandOutput) error {
	in.Session.History().Clear()
	e.Interrupt(in.Session.ID, InterruptAll)
	out.Println("会话历史已清空")
	return nil
}
