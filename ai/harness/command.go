// command.go 斜杠命令体系（对标 solon-ai 4.2.0 harness command 重构态）：
// Execute(engine, CommandInput, CommandOutput) 三参形态（引擎注入——命令可
// 受理任务/中断会话/查状态），CommandInput 只读面 + CommandOutput 缓冲输出
// + RequestAgentTask 面向引擎的受理出口；terminalOnly 取代 cliOnly（终端
// 门禁随输入 Terminal 位走）；MarkdownCommand 模板替换保留。
package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/crazy-airhead/aifei-go/log"
)

// Command 斜杠命令接口（name 不含前缀；对标 Command 4.2.0 形态）。
type Command interface {
	Name() string
	Description() string
	Examples() []string
	// Model 命令请求代理任务时的建议模型（空 = 会话/缺省模型）。
	Model() string
	// TerminalOnly 仅终端可执行（非 Terminal 输入被拒——对标 terminalOnly）。
	TerminalOnly() bool
	// RunnableWhenBusy 会话忙时可执行（门禁豁免——如 /interrupt、/model）。
	RunnableWhenBusy() bool
	// RequiresSession 需要既有会话（Go 侧会话恒可惰建——保留语义位）。
	RequiresSession() bool
	// Execute 执行（引擎/输入/输出三参注入；对标 execute(HarnessEngine,
	// CommandInput, CommandOutput)）。
	Execute(e *Engine, in *CommandInput, out CommandOutput) error
}

// CommandBase 默认实现（嵌入按需覆写）。
type CommandBase struct{}

func (CommandBase) Description() string                                 { return "" }
func (CommandBase) Examples() []string                                  { return nil }
func (CommandBase) Model() string                                       { return "" }
func (CommandBase) TerminalOnly() bool                                  { return false }
func (CommandBase) RunnableWhenBusy() bool                              { return false }
func (CommandBase) RequiresSession() bool                               { return false }
func (CommandBase) Execute(*Engine, *CommandInput, CommandOutput) error { return nil }

// CommandInput 命令输入（只读面；对标 CommandInput）。
type CommandInput struct {
	Session     *Session
	RawInput    string
	CommandName string
	Args        []string
	Origin      InputOrigin
	Terminal    bool
}

// ArgAt 第 n 个参数（越界空串）。
func (c *CommandInput) ArgAt(n int) string {
	if n < 0 || n >= len(c.Args) {
		return ""
	}
	return c.Args[n]
}

// ArgCount 参数个数。
func (c *CommandInput) ArgCount() int { return len(c.Args) }

// ArgsJoined 参数拼接（空格连接）。
func (c *CommandInput) ArgsJoined() string { return strings.Join(c.Args, " ") }

// CommandOutput 命令输出（缓冲 + 请求代理任务双面）。
type CommandOutput interface {
	// Println 追加一行文本输出。
	Println(s string)
	// RequestAgentTask 请求引擎受理一次代理运行（markdown 命令的任务面）。
	RequestAgentTask(prompt, model string)
	// GetText 缓冲全文（REPLY 出口取用）。
	GetText() string
}

// BufferedCommandOutput 缓冲实现（引擎 dispatchCommand 与测试共用）。
type BufferedCommandOutput struct {
	sb         strings.Builder
	agentTask  string
	agentModel string
}

// NewBufferedCommandOutput 构造。
func NewBufferedCommandOutput() *BufferedCommandOutput { return &BufferedCommandOutput{} }

// Println 追加一行。
func (o *BufferedCommandOutput) Println(s string) { o.sb.WriteString(s + "\n") }

// RequestAgentTask 记录代理任务请求（首个生效）。
func (o *BufferedCommandOutput) RequestAgentTask(prompt, model string) {
	if o.agentTask == "" {
		o.agentTask = prompt
		o.agentModel = model
	}
}

// GetText 缓冲全文。
func (o *BufferedCommandOutput) GetText() string { return o.sb.String() }

// CommandRegistry 命令表（putIfAbsent 防覆盖，重名告警跳过）。
type CommandRegistry struct {
	commands map[string]Command
}

// NewCommandRegistry 构造。
func NewCommandRegistry() *CommandRegistry {
	return &CommandRegistry{commands: map[string]Command{}}
}

// Register 注册（重名告警跳过）。
func (r *CommandRegistry) Register(c Command) {
	if c == nil || c.Name() == "" {
		return
	}
	if _, exists := r.commands[c.Name()]; exists {
		log.Warn("harness: command '%s' already registered, skip", c.Name())
		return
	}
	r.commands[c.Name()] = c
}

// Get 查找。
func (r *CommandRegistry) Get(name string) Command { return r.commands[name] }

// Find 查找（Get 的旧别名）。
func (r *CommandRegistry) Find(name string) Command { return r.Get(name) }

// All 全部（按名排序）。
func (r *CommandRegistry) All() []Command {
	out := make([]Command, 0, len(r.commands))
	for _, c := range r.commands {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// Names 名称集（Tab 补全）。
func (r *CommandRegistry) Names() []string {
	out := make([]string, 0, len(r.commands))
	for name := range r.commands {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// LoadDir 目录加载（递归扫描 .md；deploy/staging.md → deploy:staging）。
func (r *CommandRegistry) LoadDir(baseDir string) error {
	return filepath.Walk(baseDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // 缺目录/权限等静默跳过
		}
		if info.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(baseDir, path)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(rel, ".md")
		name = strings.ReplaceAll(filepath.ToSlash(name), "/", ":")
		cmd, err := ParseMarkdownCommand(name, string(data))
		if err != nil {
			return err
		}
		r.Register(cmd)
		return nil
	})
}

// markdownCommandMeta frontmatter 字段（Claude Code 自定义命令形态）。
type markdownCommandMeta struct {
	Description  string `yaml:"description"`
	ArgumentHint any    `yaml:"argument-hint"`
	AllowedTools string `yaml:"allowed-tools"`
	Model        string `yaml:"model"`
}

// MarkdownCommand markdown 自定义命令（模板 + $ARGUMENTS/$1..$N 替换）。
type MarkdownCommand struct {
	CommandBase
	name            string
	DescriptionText string
	ModelName       string
	Template        string
}

// ParseMarkdownCommand 解析（frontmatter + 正文模板）。
func ParseMarkdownCommand(name, content string) (*MarkdownCommand, error) {
	meta := markdownCommandMeta{}
	body := content
	if strings.HasPrefix(content, "---\n") {
		rest := content[4:]
		if end := strings.Index(rest, "\n---"); end >= 0 {
			if err := yaml.Unmarshal([]byte(rest[:end]), &meta); err != nil {
				return nil, fmt.Errorf("harness: command frontmatter parse: %w", err)
			}
			body = strings.TrimLeft(rest[end+4:], "\r\n")
		}
	}
	desc := meta.Description
	if desc == "" {
		desc = "Custom command: " + name
	}
	return &MarkdownCommand{name: name, DescriptionText: desc, ModelName: meta.Model, Template: body}, nil
}

// Name 名称。
func (c *MarkdownCommand) Name() string { return c.name }

// Description 描述。
func (c *MarkdownCommand) Description() string { return c.DescriptionText }

// Model 模型。
func (c *MarkdownCommand) Model() string { return c.ModelName }

// ResolvedPrompt 模板解析（先 $1..$N 后 $ARGUMENTS）。
func (c *MarkdownCommand) ResolvedPrompt(args []string) string {
	out := c.Template
	for i, a := range args {
		out = strings.ReplaceAll(out, fmt.Sprintf("$%d", i+1), a)
	}
	out = strings.ReplaceAll(out, "$ARGUMENTS", strings.Join(args, " "))
	return out
}

// Execute 执行（requestAgentTask 交给引擎受理）。
func (c *MarkdownCommand) Execute(e *Engine, in *CommandInput, out CommandOutput) error {
	out.RequestAgentTask(c.ResolvedPrompt(in.Args), c.ModelName)
	return nil
}
