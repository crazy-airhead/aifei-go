// harness_test.go ai/harness 黑盒测试（solon-ai 4.2.0 重构态）：frontmatter
// 解析/序列化与内置代理、权限引擎矩阵（搬译 Java PermissionEngineTest）、
// bash/write/web 策略矩阵、命令注册表与 markdown 命令（Execute 三参形态 +
// RequestAgentTask 受理）、代理工厂工具映射（task 组展开/clock 收尾/generate
// 移除）、扩展生命周期（attach/agentBuild/input/interrupt/remove/quiescent
// 全钩子）、权限拦截器卡片挂起与审批记忆、Handle 统一入口六形态（TASK/
// REPLY/IGNORED/DEFERRED/REJECTED/HITL）、busy 排队/程序拒绝、中断两阶段、
// 会话状态与移除、@点名路由。
package ai_harness_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	ai "github.com/crazy-airhead/aifei-go/ai"
	"github.com/crazy-airhead/aifei-go/ai/agent/react"
	_ "github.com/crazy-airhead/aifei-go/ai/dialect/openai"
	"github.com/crazy-airhead/aifei-go/ai/harness"
)

// ---- 假 OpenAI 夹具（_test/ai_agent_test 同款小份副本）----

type fakeOpenAI struct {
	mu        sync.Mutex
	requests  []map[string]any
	srv       *httptest.Server
	responses []string // 循环回放（越界取最后一条）
	delay     time.Duration
}

func newFakeOpenAI(t *testing.T, responses ...string) *fakeOpenAI {
	if t != nil {
		t.Helper()
	}
	f := &fakeOpenAI{responses: responses}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		i := len(f.requests)
		f.requests = append(f.requests, body)
		d := f.delay
		f.mu.Unlock()
		if d > 0 {
			time.Sleep(d)
		}
		resp := `{"id":"c1","model":"m","choices":[{"message":{"role":"assistant","content":"完成"},"finish_reason":"stop"}]}`
		if i < len(f.responses) {
			resp = f.responses[i]
		} else if len(f.responses) > 0 {
			resp = f.responses[len(f.responses)-1]
		}
		// 流式请求（stream:true）按 OpenAI chunk 帧回放；非流式回整体 JSON
		if v, _ := body["stream"].(bool); v {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, sseFramesFromResponse(resp))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, resp)
	}))
	if t != nil {
		t.Cleanup(f.srv.Close)
	}
	return f
}

func (f *fakeOpenAI) model(t *testing.T) *ai.ChatModel {
	t.Helper()
	m, err := ai.NewChatModel(ai.Config{APIURL: f.srv.URL, Model: "gpt-test", APIKey: "sk"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *fakeOpenAI) request(t *testing.T, i int) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.requests) {
		t.Fatalf("请求 %d 未捕获（共 %d）", i, len(f.requests))
	}
	return f.requests[i]
}

func (f *fakeOpenAI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func toolCallJSON(name, args string) string {
	return fmt.Sprintf(`{"id":"c1","model":"m","choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":%q,"arguments":%s}}]},"finish_reason":"tool_calls"}]}`, name, args)
}

// sseFramesFromResponse 整体响应 JSON → OpenAI 流式 chunk 帧串（delta 形态 +
// finish 帧 + [DONE]）。假服务的脚本按整体形态书写，流式请求时经此转换回放；
// arguments 统一转字符串形态（OpenAI 流式分片约定）。
func sseFramesFromResponse(resp string) string {
	var sb strings.Builder
	writeFrame := func(v any) {
		b, _ := json.Marshal(v)
		sb.WriteString("data: " + string(b) + "\n\n")
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(resp), &root); err != nil || root == nil {
		// 非标形态：原样单帧交付（方言侧自行判别）
		writeFrame(resp)
		sb.WriteString("data: [DONE]\n\n")
		return sb.String()
	}

	delta := map[string]any{}
	finish := ""
	if choices, _ := root["choices"].([]any); len(choices) > 0 {
		if c, _ := choices[0].(map[string]any); c != nil {
			if msg, _ := c["message"].(map[string]any); msg != nil {
				if s, _ := msg["content"].(string); s != "" {
					delta["role"] = "assistant"
					delta["content"] = s
				}
				if tcs, _ := msg["tool_calls"].([]any); len(tcs) > 0 {
					delta["role"] = "assistant"
					out := make([]any, 0, len(tcs))
					for i, tc := range tcs {
						m, _ := tc.(map[string]any)
						if m == nil {
							continue
						}
						fn, _ := m["function"].(map[string]any)
						args := fn["arguments"]
						if _, ok := args.(string); !ok {
							if b, err := json.Marshal(args); err == nil {
								args = string(b)
							}
						}
						out = append(out, map[string]any{
							"index": i, "id": m["id"], "type": m["type"],
							"function": map[string]any{"name": fn["name"], "arguments": args},
						})
					}
					delta["tool_calls"] = out
				}
			}
			if fr, _ := c["finish_reason"].(string); fr != "" {
				finish = fr
			}
		}
	}
	writeFrame(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta}}})
	writeFrame(map[string]any{"choices": []any{map[string]any{
		"index": 0, "delta": map[string]any{}, "finish_reason": finish,
	}}})
	sb.WriteString("data: [DONE]\n\n")
	return sb.String()
}

// ---- frontmatter ----

func TestHarnessDefinitionRoundtrip(t *testing.T) {
	md := `---
name: demo
description: 演示代理
hidden: false
tools:
  - read
  - shell
disallowedTools:
  - webfetch
permissionRules:
  - toolName: "bash"
    behavior: deny
    pattern: "rm -rf *"
    priority: 10
---
你是演示代理。`
	def, err := harness.ParseAgentMarkdown(md)
	if err != nil {
		t.Fatal(err)
	}
	if def.Name() != "demo" || def.Metadata.Description != "演示代理" {
		t.Fatalf("元数据：%+v", def.Metadata)
	}
	if len(def.Metadata.Tools) != 2 || def.Metadata.Tools[0] != "read" {
		t.Fatalf("tools：%v", def.Metadata.Tools)
	}
	if len(def.Metadata.DisallowedTools) != 1 || def.Metadata.DisallowedTools[0] != "webfetch" {
		t.Fatalf("disallowedTools：%v", def.Metadata.DisallowedTools)
	}
	if !strings.HasPrefix(def.SystemPrompt, "你是演示代理") {
		t.Fatalf("正文：%q", def.SystemPrompt)
	}
	if r := def.Metadata.PermissionRules; len(r) != 1 || r[0].ToolName != "bash" ||
		r[0].Behavior != harness.BehaviorDeny || r[0].Pattern != "rm -rf *" || r[0].Priority != 10 {
		t.Fatalf("permissionRules：%v", r)
	}

	// 序列化 → 再解析往返
	round, err := harness.ParseAgentMarkdown(def.ToMarkdown())
	if err != nil {
		t.Fatal(err)
	}
	if round.Name() != def.Name() || round.SystemPrompt != def.SystemPrompt ||
		len(round.Metadata.Tools) != 2 || len(round.Metadata.PermissionRules) != 1 {
		t.Fatalf("往返失真：%+v", round.Metadata)
	}

	// 无 frontmatter 容忍
	plain, err := harness.ParseAgentMarkdown("只有正文")
	if err != nil || plain.SystemPrompt != "只有正文" {
		t.Fatalf("无 frontmatter：%v %q", err, plain.SystemPrompt)
	}
}

func TestHarnessBuiltinAgents(t *testing.T) {
	defs, err := harness.BuiltinAgents()
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*harness.AgentDefinition{}
	for _, d := range defs {
		byName[d.Name()] = d
	}
	for _, name := range []string{"explore", "general", "plan", "bash", "git-summary"} {
		if byName[name] == nil {
			t.Fatalf("内置代理 %s 缺失", name)
		}
	}
	if !byName["git-summary"].IsHidden() {
		t.Fatal("git-summary 应 hidden")
	}
	if len(byName["git-summary"].Metadata.Tools) != 0 {
		t.Fatal("git-summary 无工具")
	}
	for _, name := range []string{"explore", "plan"} {
		for _, tool := range byName[name].Metadata.Tools {
			if tool == "write" || tool == "*" {
				t.Fatalf("%s 不应有写权限工具：%v", name, byName[name].Metadata.Tools)
			}
		}
	}
	if byName["general"].MountAlias != harness.BuiltinAgentMount {
		t.Fatalf("内置挂载别名：%q", byName["general"].MountAlias)
	}
}

// ---- 权限引擎矩阵（搬译 PermissionEngineTest）----

func engineEval(ctx *harness.PermissionContext, tool string, args map[string]any, def harness.PermissionBehavior) harness.PermissionBehavior {
	return harness.NewPermissionEngine().Evaluate(tool, args, ctx, def)
}

func TestHarnessPermissionEngineMatrix(t *testing.T) {
	// 同 priority：DENY > ALLOW > ASK
	ctx := harness.NewPermissionContext().AddRule(harness.AllowRule("bash"), harness.DenyRule("bash"), harness.AskRule("bash"))
	if got := engineEval(ctx, "bash", nil, harness.BehaviorAsk); got != harness.BehaviorDeny {
		t.Fatalf("DENY 应压过其余：%v", got)
	}
	ctx = harness.NewPermissionContext().AddRule(harness.AllowRule("bash"), harness.AskRule("bash"))
	if got := engineEval(ctx, "bash", nil, harness.BehaviorDeny); got != harness.BehaviorAllow {
		t.Fatalf("ALLOW 应压过 ASK：%v", got)
	}
	// * 通配匹配任意工具
	ctx = harness.NewPermissionContext().AddRule(harness.AllowRule("*"))
	if got := engineEval(ctx, "anything", nil, harness.BehaviorDeny); got != harness.BehaviorAllow {
		t.Fatalf("* 通配：%v", got)
	}
	// glob：git * allow → git log ALLOW；rm -rf ASK（不匹配回落默认）
	ctx = harness.NewPermissionContext().AddRule(harness.AllowPattern("bash", "git *"))
	if got := engineEval(ctx, "bash", map[string]any{"command": "git log --oneline"}, harness.BehaviorAsk); got != harness.BehaviorAllow {
		t.Fatalf("git * allow：%v", got)
	}
	if got := engineEval(ctx, "bash", map[string]any{"command": "rm -rf /"}, harness.BehaviorAsk); got != harness.BehaviorAsk {
		t.Fatalf("不匹配回退默认：%v", got)
	}
	// rm -rf * deny 精确域；rm 单文件不匹配
	ctx = harness.NewPermissionContext().AddRule(harness.DenyPattern("bash", "rm -rf *"))
	if got := engineEval(ctx, "bash", map[string]any{"command": "rm -rf /tmp/x"}, harness.BehaviorAsk); got != harness.BehaviorDeny {
		t.Fatalf("rm -rf * deny：%v", got)
	}
	if got := engineEval(ctx, "bash", map[string]any{"command": "rm /tmp/test"}, harness.BehaviorAsk); got != harness.BehaviorAsk {
		t.Fatalf("rm 单文件不匹配：%v", got)
	}
	// AllowExact 精确匹配（审批记忆形态）：值全等命中，变体不命中
	ctx = harness.NewPermissionContext().AddRule(harness.AllowExact("shell", "command", "sudo rm x"))
	if got := engineEval(ctx, "shell", map[string]any{"command": "sudo rm x"}, harness.BehaviorAsk); got != harness.BehaviorAllow {
		t.Fatalf("AllowExact 全等命中：%v", got)
	}
	if got := engineEval(ctx, "shell", map[string]any{"command": "sudo rm y"}, harness.BehaviorAsk); got != harness.BehaviorAsk {
		t.Fatalf("AllowExact 变体不命中：%v", got)
	}
	// priority 覆盖：默认放行 + 高优 deny
	ctx = harness.NewPermissionContext().AddRule(
		harness.AllowRule("*").WithPriority(-100),
		harness.DenyPattern("bash", "rm -rf *").WithPriority(10),
	)
	if got := engineEval(ctx, "bash", map[string]any{"command": "rm -rf /"}, harness.BehaviorAsk); got != harness.BehaviorDeny {
		t.Fatalf("高优 deny：%v", got)
	}
	if got := engineEval(ctx, "other", nil, harness.BehaviorAsk); got != harness.BehaviorAllow {
		t.Fatalf("低优默认放行：%v", got)
	}
	// 无规则 → 默认
	if got := engineEval(harness.NewPermissionContext(), "x", nil, harness.BehaviorAsk); got != harness.BehaviorAsk {
		t.Fatalf("无规则默认：%v", got)
	}
}

// ---- bash 策略矩阵（搬译 BashToolStrategyTest / BashCommandClassifierTest）----

func bashEval(s *harness.BashToolStrategy, command string) string {
	return s.Evaluate(nil, map[string]any{"command": command})
}

func TestHarnessBashStrategy(t *testing.T) {
	s := harness.NewBashToolStrategy(func() *harness.PermissionContext { return harness.NewPermissionContext() })

	denied := []string{
		"echo `whoami`", "echo $(whoami)", "cat /dev/urandom",
		"sudo rm x", "su root", "chmod 777 /x", "passwd",
		"cat ../../etc/passwd", `cat ..\..\config`,
		"cat /etc/passwd", "cat /var/log/x", "cat /root/.bashrc", "cat ~/.ssh/id_rsa", "cat ~/.bashrc", "cat ~/.zshrc",
		"cat foo |", "cat foo &&", "cat foo ||", "cat foo;",
	}
	for _, cmd := range denied {
		if got := bashEval(s, cmd); got == "" {
			t.Errorf("命令 %q 应被拦截", cmd)
		}
	}
	allowed := []string{
		"ls -la", "cat README.md", "grep -r pattern .", "pwd", "git log --oneline",
		"cat f | grep p", "echo hi", "git branch", "git status", "df -h",
	}
	for _, cmd := range allowed {
		if got := bashEval(s, cmd); got != "" {
			t.Errorf("命令 %q 应放行，得 %q", cmd, got)
		}
	}
	// ASK 分支（默认 ASK 下非只读命令返回拦截文案）
	ask := &harness.BashToolStrategy{InternalRulesEnabled: true, DefaultDecision: harness.BehaviorAsk,
		PermissionContext: func() *harness.PermissionContext { return harness.NewPermissionContext() }}
	if got := bashEval(ask, "rm x"); got == "" {
		t.Error("默认 ASK 下非只读命令应返回拦截文案")
	}
	// 分类器：sed -i 不算只读；awk > 重定向不算；git branch -d 不算；2> 除外
	if harness.IsSearchOrReadCommand("sed -i 's/a/b/' f") {
		t.Error("sed -i 不应判只读")
	}
	if harness.IsSearchOrReadCommand("awk '{print}' f > out") {
		t.Error("awk 输出重定向不应判只读")
	}
	if harness.IsSearchOrReadCommand("git branch -d foo") {
		t.Error("git branch -d 不应判只读")
	}
	if !harness.IsSearchOrReadCommand("cat f 2>/dev/null") {
		t.Error("2> stderr 重定向应保持只读")
	}
}

func TestHarnessWriteStrategy(t *testing.T) {
	s := harness.NewWriteToolStrategy("write", func() *harness.PermissionContext { return harness.NewPermissionContext() })
	denied := []string{
		"../../etc/passwd", `..\..\config`, "src/../../../etc/shadow",
		"/etc/passwd", "/var/log/test.log", "/root/.bashrc", "~/.ssh/authorized_keys", "~/.bashrc",
	}
	for _, p := range denied {
		if got := s.Evaluate(nil, map[string]any{"file_path": p}); got == "" {
			t.Errorf("路径 %q 应被拦截", p)
		}
	}
	if got := s.Evaluate(nil, map[string]any{"file_path": "src/main/App.java"}); got != "" {
		t.Fatalf("正常路径应放行：%q", got)
	}
	// 规则引擎委托
	s2 := harness.NewWriteToolStrategy("write", func() *harness.PermissionContext {
		return harness.NewPermissionContext().AddRule(harness.DenyPattern("write", "src/*"))
	})
	if got := s2.Evaluate(nil, map[string]any{"file_path": "src/a.go"}); got == "" {
		t.Fatal("deny 规则应生效")
	}
}

func TestHarnessWebStrategy(t *testing.T) {
	s := harness.NewWebToolStrategy("webfetch", func() *harness.PermissionContext { return harness.NewPermissionContext() })
	for _, host := range []string{
		"https://facebook.com/x", "https://www.twitter.com/", "https://x.com/post",
		"https://www.tiktok.com/v/1", "https://www.reddit.com/r/go", "https://api.twitter.com/1/x",
		"https://linkedin.com/in/x",
	} {
		if got := s.Evaluate(nil, map[string]any{"url": host}); got == "" {
			t.Errorf("高风险域名 %q 应拦截", host)
		}
	}
	if got := s.Evaluate(nil, map[string]any{"url": "https://example.com/a"}); got != "" {
		t.Fatalf("正常域名应放行：%q", got)
	}
}

// ---- 命令体系（4.2.0 Execute 三参形态）----

// recordingOutput 命令输出记录（CommandOutput 测试实现）。
type recordingOutput struct {
	lines       []string
	task, model string
}

func (r *recordingOutput) Println(s string) { r.lines = append(r.lines, s) }
func (r *recordingOutput) RequestAgentTask(prompt, model string) {
	if r.task == "" {
		r.task, r.model = prompt, model
	}
}
func (r *recordingOutput) GetText() string { return strings.Join(r.lines, "\n") }

func TestHarnessCommandRegistry(t *testing.T) {
	r := harness.NewCommandRegistry()
	r.Register(&upperCommand{})
	r.Register(&upperCommand{}) // 重名跳过
	if len(r.All()) != 1 {
		t.Fatalf("重名应跳过：%d", len(r.All()))
	}
	if r.Get("upper") == nil || r.Get("nope") != nil {
		t.Fatal("Get 语义错误")
	}

	// markdown 命令：$1..$N 与 $ARGUMENTS
	cmd, err := harness.ParseMarkdownCommand("deploy", `---
description: 部署
argument-hint: [env]
model: gpt-deploy
---
部署到 $1 环境，参数：$ARGUMENTS`)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Description() != "部署" || cmd.Model() != "gpt-deploy" {
		t.Fatalf("frontmatter：%v %v", cmd.Description(), cmd.Model())
	}
	got := cmd.ResolvedPrompt([]string{"staging", "v2"})
	if !strings.Contains(got, "部署到 staging 环境") || !strings.Contains(got, "参数：staging v2") {
		t.Fatalf("模板解析：%q", got)
	}

	// 目录加载：deploy/staging.md → deploy:staging
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "deploy"), 0o755)
	os.WriteFile(filepath.Join(dir, "deploy", "staging.md"), []byte("---\ndescription: s\n---\n部署 $ARGUMENTS"), 0o644)
	os.WriteFile(filepath.Join(dir, "top.md"), []byte("顶层命令"), 0o644)
	r2 := harness.NewCommandRegistry()
	if err := r2.LoadDir(dir); err != nil {
		t.Fatal(err)
	}
	if r2.Get("deploy:staging") == nil || r2.Get("top") == nil {
		t.Fatalf("目录加载：names=%v", r2.Names())
	}

	// Execute 三参形态：RequestAgentTask 进记录面
	rec := &recordingOutput{}
	if err := cmd.Execute(nil, &harness.CommandInput{Args: []string{"prod"}, RawInput: "/deploy prod"}, rec); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.task, "部署到 prod") || rec.model != "gpt-deploy" {
		t.Fatalf("RequestAgentTask：%q %q", rec.task, rec.model)
	}
	if rec.GetText() != "" {
		t.Fatalf("任务面不应有文本输出：%q", rec.GetText())
	}

	// 引擎分发：markdown 命令 → 受理运行（model 未知回落缺省——fake 回"完成"）
	e := newTestEngine(t, newFakeOpenAI(t))
	e.CommandRegistry().Register(cmd)
	out := e.Handle(context.Background(), harness.NewInput("s", "/deploy prod"))
	if !out.IsTask() {
		t.Fatalf("命令任务应受理：%v %q", out.Kind, out.Text)
	}
	if res := out.Request.Await(); !res.Completed || res.Text != "完成" {
		t.Fatalf("命令任务终态：%+v", res)
	}
}

type upperCommand struct {
	harness.CommandBase
}

func (u *upperCommand) Name() string { return "upper" }
func (u *upperCommand) Execute(e *harness.Engine, in *harness.CommandInput, out harness.CommandOutput) error {
	out.Println(strings.ToUpper(in.ArgsJoined()))
	return nil
}

// ---- 代理工厂与引擎 ----

func testTools() []ai.FunctionTool {
	mk := func(name string) ai.FunctionTool {
		return ai.NewTool(name).Desc(name + " 工具").
			Handler(func(ctx context.Context, args map[string]any) (any, error) {
				return name + "-ok", nil
			}).Build()
	}
	return []ai.FunctionTool{mk("read"), mk("write"), mk("shell"), mk("clock"), mk("webfetch")}
}

func newTestEngine(t *testing.T, f *fakeOpenAI, opts ...harness.Option) *harness.Engine {
	t.Helper()
	base := []harness.Option{harness.WithModel(f.model(t)), harness.WithTools(testTools()...)}
	e, err := harness.NewEngine(append(base, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Shutdown)
	return e
}

// toolNamesOf 请求体 tools 名集。
func toolNamesOf(req map[string]any) map[string]bool {
	out := map[string]bool{}
	if tools, ok := req["tools"].([]any); ok {
		for _, v := range tools {
			if m, ok := v.(map[string]any); ok {
				if n, _ := m["function"].(map[string]any); n != nil {
					if name, _ := n["name"].(string); name != "" {
						out[name] = true
					}
				}
			}
		}
	}
	return out
}

func TestHarnessEngineFactoryTools(t *testing.T) {
	f := newFakeOpenAI(t)
	e := newTestEngine(t, f, harness.WithDefaultTools("read", "shell"))
	// 主代理：只接 read/shell + clock 收尾
	if _, err := e.Call(context.Background(), "q"); err != nil {
		t.Fatal(err)
	}
	names := toolNamesOf(f.request(t, 0))
	if len(names) != 3 || !names["read"] || !names["shell"] || !names["clock"] {
		t.Fatalf("工具集（含 clock 收尾）：%v", names)
	}

	// 引擎级 disallowed 剔除（新会话验证——同会话续跑沿用上一轮 trace 的
	// options，上游 ReActRequest.init 同款语义；热更新对新一轮会话生效）
	e.DisallowTool("shell")
	if _, err := e.HandleText(context.Background(), "s2", "q"); err != nil {
		t.Fatal(err)
	}
	names = toolNamesOf(f.request(t, 1))
	if names["shell"] {
		t.Fatalf("引擎级 disallow 应剔除 shell：%v", names)
	}

	// task 组展开：task → task_* 四件（talent 承载）
	e2 := newTestEngine(t, f, harness.WithDefaultTools("task"))
	if _, err := e2.Call(context.Background(), "q"); err != nil {
		t.Fatal(err)
	}
	names = toolNamesOf(f.request(t, 2))
	for _, want := range []string{"task", "task_start", "task_wait", "task_stop"} {
		if !names[want] {
			t.Fatalf("task 组应展开 %s：%v", want, names)
		}
	}

	// generate 移除：列出即忽略（不进请求面）
	e3 := newTestEngine(t, f, harness.WithDefaultTools("read", "generate"))
	if _, err := e3.Call(context.Background(), "q"); err != nil {
		t.Fatal(err)
	}
	names = toolNamesOf(f.request(t, 3))
	if names["generate"] {
		t.Fatalf("generate 应被移除：%v", names)
	}
}

func TestHarnessEngineEndToEnd(t *testing.T) {
	f := newFakeOpenAI(t)
	e := newTestEngine(t, f, harness.WithSystemPrompt("引擎级附加提示"))

	out := e.Handle(context.Background(), harness.NewInput("s1", "你好"))
	if !out.IsTask() {
		t.Fatalf("应受理：%v", out.Kind)
	}
	res := out.Request.Await()
	if !res.Completed || res.Text != "完成" {
		t.Fatalf("终态：%+v", res)
	}
	// 请求体断言：工具集（* 展开）与 system 首条
	req := f.request(t, 0)
	tools, _ := req["tools"].([]any)
	if len(tools) == 0 {
		t.Fatal("主代理应部署工具（* 展开）")
	}
	msgs, _ := req["messages"].([]any)
	if len(msgs) == 0 {
		t.Fatal("应有消息")
	}
	first := msgs[0].(map[string]any)
	if first["role"] != "system" {
		t.Fatalf("首条应 system：%v", first)
	}

	// HandleText 便捷面（同会话续问——窗口/历史走通）
	text, err := e.HandleText(context.Background(), "s1", "再见")
	if err != nil || text != "完成" {
		t.Fatalf("HandleText：%q %v", text, err)
	}
}

// ---- Handle 六形态 ----

func TestHarnessOutcomeForms(t *testing.T) {
	f := newFakeOpenAI(t)
	e := newTestEngine(t, f)

	// 空输入 → IGNORED
	out := e.Handle(context.Background(), harness.NewInput("s", "  "))
	if out.Kind != harness.OutcomeIgnored {
		t.Fatalf("空输入应 IGNORED：%v", out.Kind)
	}

	// 未知命令 → REPLY
	out = e.Handle(context.Background(), harness.NewInput("s", "/nope x"))
	if out.Kind != harness.OutcomeReply || !strings.Contains(out.Text, "未知命令") {
		t.Fatalf("未知命令应 REPLY：%v %q", out.Kind, out.Text)
	}

	// /help → REPLY 列表（内置命令注册）
	out = e.Handle(context.Background(), harness.NewInput("s", "/help"))
	if out.Kind != harness.OutcomeReply || !strings.Contains(out.Text, "/interrupt") {
		t.Fatalf("/help 应列出内置命令：%v %q", out.Kind, out.Text)
	}

	// 未知代理点名 → REPLY
	out = e.Handle(context.Background(), harness.NewInput("s", "@ghost 做事"))
	if out.Kind != harness.OutcomeReply || !strings.Contains(out.Text, "未知代理") {
		t.Fatalf("未知代理应 REPLY：%v %q", out.Kind, out.Text)
	}
}

func TestHarnessBusyQueueAndProgram(t *testing.T) {
	f := newFakeOpenAI(t)
	f.delay = 300 * time.Millisecond
	e := newTestEngine(t, f)

	out := e.Handle(context.Background(), harness.NewInput("s", "慢任务"))
	if !out.IsTask() {
		t.Fatalf("首个输入应受理：%v", out.Kind)
	}
	go out.Request.Await() // 惰性运行体：Await 驱动
	waitFor(t, 2*time.Second, func() bool { return e.Status("s").Busy })

	// 排队 → DEFERRED
	d := e.Handle(context.Background(), harness.NewInput("s", "排队输入"))
	if d.Kind != harness.OutcomeDeferred || d.Position != 1 {
		t.Fatalf("应排队第 1 位：%v pos=%d", d.Kind, d.Position)
	}

	// 程序输入忙时拒绝
	p := e.Handle(context.Background(), harness.NewInput("s", "程序").AsProgram(true))
	if p.Kind != harness.OutcomeRejected || p.Reject != harness.RejectBusy {
		t.Fatalf("程序输入应拒绝 busy：%v %v", p.Kind, p.Reject)
	}

	// 首运行结束 → backlog 补位（模型命中 2 次）→ 归于空闲
	out.Request.Await()
	waitFor(t, 5*time.Second, func() bool { return f.count() >= 2 })
	waitFor(t, 2*time.Second, func() bool { return !e.Status("s").Busy })
}

// waitFor 条件轮询（超时 fatal）。
func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("条件等待超时")
}

func TestHarnessInterrupt(t *testing.T) {
	f := newFakeOpenAI(t)
	f.delay = 2 * time.Second
	e := newTestEngine(t, f)

	out := e.Handle(context.Background(), harness.NewInput("s", "长任务"))
	if !out.IsTask() {
		t.Fatalf("应受理：%v", out.Kind)
	}
	done := make(chan *harness.RunResult, 1)
	go func() { done <- out.Request.Await() }()
	waitFor(t, 2*time.Second, func() bool { return e.Status("s").Busy })

	// 排队一条（InterruptAll 应丢弃）
	if d := e.Handle(context.Background(), harness.NewInput("s", "排队")); d.Kind != harness.OutcomeDeferred {
		t.Fatalf("排队应 DEFERRED：%v", d.Kind)
	}

	res := e.Interrupt("s", harness.InterruptAll)
	if !res.Stopped {
		t.Fatal("应取消活跃运行")
	}
	if res.Dropped != 1 {
		t.Fatalf("应丢弃 1 条排队：%d", res.Dropped)
	}
	if res.CancelGeneration < 1 {
		t.Fatalf("代际应推进：%d", res.CancelGeneration)
	}

	r := <-done
	if !r.Cancelled {
		t.Fatalf("运行应取消收尾：%+v", r)
	}
	waitFor(t, 2*time.Second, func() bool { return !e.Status("s").Busy })
	if e.Status("s").PendingHitl != 0 {
		t.Fatal("无待审批")
	}
}

// ---- 扩展生命周期（对标 4.2.0 全钩子面）----

type countingExtension struct {
	harness.ExtensionBase
	attach, detach, agentBuild, inputs, interrupts, removes, quiesce int
	fail, disabled                                                   bool
}

func (c *countingExtension) IsEnabled() bool { return !c.disabled }
func (c *countingExtension) OnAttach(e *harness.Engine) error {
	if c.fail {
		return fmt.Errorf("attach 失败")
	}
	c.attach++
	// attach 期引擎方法可用（含代理装配）
	e.AgentManager().AddAgentIfAbsent(
		harness.NewDefinitionBuilder("from-ext").ToolsAdd("read").Build())
	return nil
}
func (c *countingExtension) OnDetach(e *harness.Engine) { c.detach++ }
func (c *countingExtension) OnAgentBuild(e *harness.Engine, name string, b *react.Builder) {
	c.agentBuild++
}
func (c *countingExtension) OnInput(e *harness.Engine, s *harness.Session, in *harness.HarnessInput) {
	c.inputs++
}
func (c *countingExtension) OnSessionInterrupt(e *harness.Engine, s *harness.Session, m harness.InterruptMode) {
	c.interrupts++
}
func (c *countingExtension) OnSessionRemove(e *harness.Engine, s *harness.Session) {
	c.removes++
}
func (c *countingExtension) IsQuiescent() bool { return c.quiesce > 0 }

func TestHarnessExtensionLifecycle(t *testing.T) {
	f := newFakeOpenAI(t)
	ext := &countingExtension{}
	e := newTestEngine(t, f, harness.WithExtension(ext))
	if ext.attach != 1 {
		t.Fatalf("构建期 attach 恰一次：%d", ext.attach)
	}
	if e.AgentManager().Get("from-ext") == nil {
		t.Fatal("attach 期引擎应可装配代理")
	}

	// 建代理触发 OnAgentBuild；Handle 触发 OnInput
	if _, err := e.Call(context.Background(), "q"); err != nil {
		t.Fatal(err)
	}
	if ext.agentBuild < 1 {
		t.Fatalf("建代理应触发 OnAgentBuild：%d", ext.agentBuild)
	}
	e.Handle(context.Background(), harness.NewInput("s", "你好")).Request.Await()
	if ext.inputs != 2 { // Call（main 会话）+ Handle（s 会话）各触发一次
		t.Fatalf("Handle 应触发 OnInput：%d", ext.inputs)
	}

	// 中断/移除钩子
	e.Interrupt("s", harness.InterruptAll)
	if ext.interrupts != 1 {
		t.Fatalf("中断应触发 OnSessionInterrupt：%d", ext.interrupts)
	}
	if !e.RemoveSession("s") || ext.removes != 1 {
		t.Fatalf("移除应触发 OnSessionRemove：%v %d", e.RemoveSession("s"), ext.removes)
	}

	// 运行时 AddExtension 补触发 attach；RemoveExtension 触发 detach
	ext2 := &countingExtension{}
	if err := e.AddExtension(ext2); err != nil {
		t.Fatal(err)
	}
	if ext2.attach != 1 {
		t.Fatalf("运行时注册补触发 attach：%d", ext2.attach)
	}
	e.RemoveExtension(ext2)
	if ext2.detach != 1 {
		t.Fatalf("卸载应触发 OnDetach：%d", ext2.detach)
	}

	// 静默判定双向：忙扩展挡静默；静默扩展放行（会话均空闲）
	if e.IsQuiescent() {
		t.Fatal("忙扩展应挡住引擎静默")
	}
	ext.quiesce = 1
	if !e.IsQuiescent() {
		t.Fatal("无占用会话 + 扩展静默 → 引擎静默")
	}

	// attach 失败 fail-fast
	f2 := newFakeOpenAI(t)
	if _, err := harness.NewEngine(harness.WithModel(f2.model(t)),
		harness.WithExtension(&countingExtension{fail: true})); err == nil {
		t.Fatal("attach 失败应构建失败")
	}

	// 禁用的扩展不 attach
	f3 := newFakeOpenAI(t)
	e3, err := harness.NewEngine(harness.WithModel(f3.model(t)),
		harness.WithExtension(&countingExtension{disabled: true}))
	if err != nil {
		t.Fatal(err)
	}
	if e3.AgentManager().Get("from-ext") != nil {
		t.Fatal("禁用扩展不应装配")
	}
	e3.Shutdown()
}

// ---- 权限拦截器（卡片挂起 + 审批记忆）----

func TestHarnessPermissionInterceptor(t *testing.T) {
	called := false
	chain := ai.NewToolChain(nil, func(req *ai.ToolRequest) *ai.ToolResult {
		called = true
		return &ai.ToolResult{Text: "ok"}
	})

	// ① 独立拦截器（无会话解析缝）：只读放行；违例 fail-closed 拒绝
	p := harness.NewPermissionInterceptor()
	ro := ai.NewToolRequest(nil, map[string]any{"command": "ls -la"})
	result := p.InterceptTool(reqWithTool(ro, "shell"), chain)
	if !called || result.IsError {
		t.Fatalf("只读命令应放行：called=%v result=%+v", called, result)
	}
	called = false
	bad := ai.NewToolRequest(nil, map[string]any{"command": "sudo rm -rf /"})
	result = p.InterceptTool(reqWithTool(bad, "shell"), chain)
	if called || !result.IsError {
		t.Fatalf("无通道违例应拒绝：called=%v result=%+v", called, result)
	}

	// ② 引擎面：会话解析缝 → 违例挂卡片 + 挂起（普通结果收口，不进工具链）
	f := newFakeOpenAI(t)
	e := newTestEngine(t, f)
	sess := e.GetOrNewSession("hitl-s")
	ep := e.PermissionInterceptor()
	called = false
	// ToolContext 携带会话 id（react 运行期由 agent.call 注入——此处同形态）
	withSess := ai.NewToolRequest(map[string]any{ai.AttrSessionID: "hitl-s"},
		map[string]any{"command": "sudo rm -rf /"})
	result = ep.InterceptTool(reqWithTool(withSess, "shell"), chain)
	if called || result.IsError {
		t.Fatalf("挂起应为普通结果：called=%v %+v", called, result)
	}
	cards := sess.PendingHitlCards()
	if len(cards) != 1 || cards[0].ToolName != "shell" || cards[0].Decided {
		t.Fatalf("应挂一张未决卡片：%+v", cards)
	}
	if !sess.History().IsPending() {
		t.Fatal("会话应已挂起")
	}

	// 待审批期间普通输入被门禁拒绝
	blocked := e.Handle(context.Background(), harness.NewInput("hitl-s", "别的事"))
	if blocked.Kind != harness.OutcomeRejected || blocked.Reject != harness.RejectHitlPending {
		t.Fatalf("待审批应拒绝普通输入：%v %v", blocked.Kind, blocked.Reject)
	}

	// ③ 审批回流：approve → 记忆精确规则 + 解挂 + 续跑
	decided := e.Handle(context.Background(),
		harness.NewInput("hitl-s", "").WithHitl(harness.HitlApprove, cards[0].CallID, "确认过"))
	if !decided.IsTask() {
		t.Fatalf("批准应续跑：%v %q", decided.Kind, decided.Text)
	}
	decided.Request.Await() // fake 缺省回"完成"
	if sess.History().IsPending() {
		t.Fatal("审批后应解挂")
	}
	if st := e.Status("hitl-s"); st.PendingHitl != 0 {
		t.Fatalf("审批后卡片应清零：%+v", st)
	}

	// 原值全等放行；变体仍拦截（再挂卡）
	called = false
	result = ep.InterceptTool(reqWithTool(withSess, "shell"), chain)
	if !called || result.IsError {
		t.Fatalf("批准后原值应放行：%v %+v", called, result)
	}
	variant := ai.NewToolRequest(map[string]any{ai.AttrSessionID: "hitl-s"},
		map[string]any{"command": "sudo rm -rf /var"})
	called = false
	result = ep.InterceptTool(reqWithTool(variant, "shell"), chain)
	if called || result.IsError {
		t.Fatalf("变体命令不应放行（应再挂卡）：called=%v %+v", called, result)
	}
}

// reqWithTool 构造带名请求（模型层 doToolCall 同款形态）。
func reqWithTool(base *ai.ToolRequest, name string) *ai.ToolRequest {
	return ai.NewToolRequestWithName(name, base.ToolContext(), base.Args())
}

// ---- HITL 端到端（挂起 → 决策 → 续跑）----

func TestHarnessHitlApproveEndToEnd(t *testing.T) {
	// 脚本：1) 模型调 shell 特权命令 → 拦截挂起；2) 批准后重提议 → 放行执行；
	// 3) 最终回答
	f := newFakeOpenAI(t,
		toolCallJSON("shell", `{"command":"sudo rm x"}`),
		toolCallJSON("shell", `{"command":"sudo rm x"}`),
		`{"id":"c1","model":"m","choices":[{"message":{"role":"assistant","content":"清理完成"},"finish_reason":"stop"}]}`,
	)
	e := newTestEngine(t, f, harness.WithHitlEnabled(true))

	out := e.Handle(context.Background(), harness.NewInput("s", "清理 x"))
	if !out.IsTask() {
		t.Fatalf("应受理：%v", out.Kind)
	}
	res := out.Request.Await()
	if !res.Suspended() {
		t.Fatalf("应挂起收尾：%+v", res)
	}
	if len(res.HitlCards) != 1 || res.HitlCards[0].ToolName != "shell" {
		t.Fatalf("应暴露一张卡片：%+v", res.HitlCards)
	}
	if st := e.Status("s"); st.PendingHitl != 1 {
		t.Fatalf("状态应含待审批：%+v", st)
	}

	// 待审批期间普通输入被拒
	blocked := e.Handle(context.Background(), harness.NewInput("s", "别的事"))
	if blocked.Kind != harness.OutcomeRejected || blocked.Reject != harness.RejectHitlPending {
		t.Fatalf("待审批应拒绝普通输入：%v %v", blocked.Kind, blocked.Reject)
	}

	// 批准 → 续跑 → 放行执行 → 最终回答
	decided := e.Handle(context.Background(),
		harness.NewInput("s", "").WithHitl(harness.HitlApprove, res.HitlCards[0].CallID, "确认过"))
	if !decided.IsTask() {
		t.Fatalf("批准应续跑：%v %q", decided.Kind, decided.Text)
	}
	final := decided.Request.Await()
	if !final.Completed || final.Text != "清理完成" {
		t.Fatalf("续跑终态：%+v", final)
	}
	if st := e.Status("s"); st.PendingHitl != 0 {
		t.Fatalf("审批后应清零：%+v", st)
	}
	// 假模型命中 3 次（挂起/重提议/最终回答）
	if n := f.count(); n != 3 {
		t.Fatalf("模型请求数：%d", n)
	}
}

func TestHarnessHitlRejectEndToEnd(t *testing.T) {
	f := newFakeOpenAI(t,
		toolCallJSON("shell", `{"command":"cat /etc/passwd"}`),
		`{"id":"c1","model":"m","choices":[{"message":{"role":"assistant","content":"好的，不看了"},"finish_reason":"stop"}]}`,
	)
	e := newTestEngine(t, f, harness.WithHitlEnabled(true))

	res := e.Handle(context.Background(), harness.NewInput("s", "看配置")).Request.Await()
	if !res.Suspended() || len(res.HitlCards) != 1 {
		t.Fatalf("应挂起：%+v", res)
	}
	// 拒绝（带备注）→ 模型改道 → 最终回答
	decided := e.Handle(context.Background(),
		harness.NewInput("s", "").WithHitl(harness.HitlReject, res.HitlCards[0].CallID, "敏感文件"))
	if !decided.IsTask() {
		t.Fatalf("拒绝应续跑改道：%v", decided.Kind)
	}
	final := decided.Request.Await()
	if !final.Completed || final.Text != "好的，不看了" {
		t.Fatalf("改道终态：%+v", final)
	}
	// 模型命中 2 次（挂起 + 改道），工具未执行
	if n := f.count(); n != 2 {
		t.Fatalf("模型请求数：%d", n)
	}
}

// ---- 会话状态/移除 ----

func TestHarnessSessionLifecycle(t *testing.T) {
	f := newFakeOpenAI(t)
	e := newTestEngine(t, f)

	if e.GetSession("nope") != nil {
		t.Fatal("未建会话应为 nil")
	}
	s := e.GetOrNewSession("live")
	if s.ID != "live" || s.History() == nil {
		t.Fatalf("惰建会话：%+v", s)
	}
	e.SetSessionModel("live", "gpt-test")
	if m := e.GetSession("live").SelectionModel(); m != "gpt-test" {
		t.Fatalf("会话选模：%q", m)
	}
	if !e.RemoveSession("live") || e.GetSession("live") != nil {
		t.Fatal("移除应生效")
	}
	// 再次输入重建
	e.Handle(context.Background(), harness.NewInput("live", "你好")).Request.Await()
	if e.GetSession("live") == nil {
		t.Fatal("输入应重建会话")
	}
}

// ---- @点名路由（瞬时目标，不入会话驻留）----

func TestHarnessMentionRouting(t *testing.T) {
	f := newFakeOpenAI(t)
	e := newTestEngine(t, f)
	e.AgentManager().AddAgentIfAbsent(
		harness.NewDefinitionBuilder("explore2").Description("探查专家").
			SystemPrompt("你是探查专家，负责定位入口。").ToolsAdd("read").Build())

	out := e.Handle(context.Background(), harness.NewInput("s", "@explore2 找一下入口"))
	if !out.IsTask() {
		t.Fatalf("点名应受理：%v %q", out.Kind, out.Text)
	}
	out.Request.Await()
	// 请求体 system 提示应含点名代理的指令段
	req := f.request(t, 0)
	msgs, _ := req["messages"].([]any)
	first, _ := msgs[0].(map[string]any)
	sys, _ := first["content"].(string)
	if !strings.Contains(sys, "探查专家") {
		t.Fatalf("点名代理指令应进系统段：%q", sys)
	}
	// 瞬时目标不驻留：后续普通输入回主代理
	e.Handle(context.Background(), harness.NewInput("s", "你好")).Request.Await()
	sys2, _ := f.request(t, 1)["messages"].([]any)[0].(map[string]any)["content"].(string)
	if strings.Contains(sys2, "定位入口") {
		t.Fatalf("点名不应驻留会话：%q", sys2)
	}
}
