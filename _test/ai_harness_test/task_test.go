// task_test.go 子任务调度能力包测试（solon-ai 4.2.0 TaskTalent 四工具终态）：
// 工具集与指令形态（可用子代理清单/策略段/隐藏代理过滤/multitask·generate
// 下线面）、task 串行同步（general 子代理 + 系统提示透传 + 未知代理回主
// 代理）、嵌套守护拒绝（子任务内 task 调用被拒后照常完成）、task_start/
// task_wait 后台推进与收集、并行上限排队补位、task_stop 三态（运行中停止/
// 排队取消/未知 id/已完成直取）、超长结果落盘 spill。
package ai_harness_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	ai "github.com/crazy-airhead/aifei-go/ai"
	_ "github.com/crazy-airhead/aifei-go/ai/dialect/openai"
	"github.com/crazy-airhead/aifei-go/ai/harness"
)

// taskToolCtx 工具调用上下文（会话 id 注入——agent.call 运行期同形态）。
func taskToolCtx(sessionID string) context.Context {
	return ai.ContextWithToolContext(context.Background(),
		map[string]any{ai.AttrSessionID: sessionID})
}

// taskTools 取 talent 四工具（按名索引）。
func taskTools(t *testing.T, e *harness.Engine) map[string]ai.FunctionTool {
	t.Helper()
	out := map[string]ai.FunctionTool{}
	for _, tool := range e.TaskTalent().Tools(nil) {
		out[tool.Name()] = tool
	}
	for _, name := range []string{"task", "task_start", "task_wait", "task_stop"} {
		if out[name] == nil {
			t.Fatalf("工具 %s 缺失：%v", name, out)
		}
	}
	return out
}

var taskIDRe = regexp.MustCompile(`<task_id>(task-[0-9a-f]+)</task_id>`)

// extractTaskID 从 task_start 回执取任务 id。
func extractTaskID(t *testing.T, started string) string {
	t.Helper()
	m := taskIDRe.FindStringSubmatch(started)
	if m == nil {
		t.Fatalf("task_start 回执无任务 id：%s", started)
	}
	return m[1]
}

func TestHarnessTaskToolsShape(t *testing.T) {
	e := newTestEngine(t, newFakeOpenAI(t))
	tools := taskTools(t, e)

	ins := e.TaskTalent().Instruction(nil)
	if !strings.Contains(ins, "<available_agents>") || !strings.Contains(ins, "general") {
		t.Fatalf("指令应含可用子代理清单：%s", ins)
	}
	if !strings.Contains(ins, "task_start") || !strings.Contains(ins, "task_wait") ||
		!strings.Contains(ins, "不能嵌套") {
		t.Fatalf("指令应含四工具策略：%s", ins)
	}
	if strings.Contains(ins, "git-summary") {
		t.Fatal("hidden 代理不应出现在清单")
	}
	if strings.Contains(ins, "multitask") || strings.Contains(ins, "generate") {
		t.Fatal("4.2.0 已下线 multitask/generate，指令不应出现")
	}
	for _, name := range []string{"task", "task_start", "task_wait", "task_stop"} {
		if tools[name].Description() == "" {
			t.Fatalf("工具 %s 缺描述", name)
		}
	}
}

// TestHarnessTaskSerial 串行同步：general 子代理执行 + 系统提示透传 + 结果
// 包裹形态；未知代理名回落主代理（4.2.0 AgentManager 语义——不再报错）。
func TestHarnessTaskSerial(t *testing.T) {
	f := newFakeOpenAI(t)
	e := newTestEngine(t, f)
	tools := taskTools(t, e)

	out := callTool(t, tools["task"], taskToolCtx("main"),
		map[string]any{"agent_name": "general", "prompt": "做点事"})
	if !strings.Contains(out, `<task_result agent="general"`) ||
		!strings.Contains(out, `status="done"`) || !strings.Contains(out, "完成") {
		t.Fatalf("结果包裹形态：%s", out)
	}
	if f.count() < 1 {
		t.Fatal("子代理应产生模型请求")
	}
	// 子代理请求携带 general 的系统提示正文
	msgs, _ := f.request(t, 0)["messages"].([]any)
	sys, _ := msgs[0].(map[string]any)
	content, _ := sys["content"].(string)
	if !strings.Contains(content, "全能执行专家") {
		t.Fatalf("general 系统提示：%q", content)
	}

	// 未知代理名：回落主代理执行（wrap 保留 agent 原名）
	out = callTool(t, tools["task"], taskToolCtx("main"),
		map[string]any{"agent_name": "nope", "prompt": "x"})
	if !strings.Contains(out, `<task_result agent="nope"`) || !strings.Contains(out, `status="done"`) {
		t.Fatalf("未知代理应回落主代理执行：%s", out)
	}
}

func finalJSON(text string) string {
	b, _ := json.Marshal(text)
	return fmt.Sprintf(`{"id":"c1","model":"m","choices":[{"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`, b)
}

// newRoutedEngine 按模型直构引擎（routedFake 无 fakeOpenAI 形态）。
func newRoutedEngine(t *testing.T, m *ai.ChatModel, opts ...harness.Option) *harness.Engine {
	t.Helper()
	base := []harness.Option{harness.WithModel(m), harness.WithTools(testTools()...)}
	e, err := harness.NewEngine(append(base, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Shutdown)
	return e
}

// routedFake 按系统提示路由的假模型（主/子代理各一条响应队列）——端到端
// 脚本子任务内嵌调用；判据：system 含「全能执行专家」（general 定义）。
type routedFake struct {
	mu   sync.Mutex
	reqs []map[string]any
	main []string
	sub  []string
	srv  *httptest.Server
}

func newRoutedFake(t *testing.T, main, sub []string) *routedFake {
	r := &routedFake{main: main, sub: sub}
	def := `{"id":"c1","model":"m","choices":[{"message":{"role":"assistant","content":"完成"},"finish_reason":"stop"}]}`
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		r.mu.Lock()
		r.reqs = append(r.reqs, body)
		isSub := false
		if msgs, ok := body["messages"].([]any); ok && len(msgs) > 0 {
			if first, _ := msgs[0].(map[string]any); first != nil {
				if c, _ := first["content"].(string); strings.Contains(c, "全能执行专家") {
					isSub = true
				}
			}
		}
		resp := def
		switch {
		case isSub && len(r.sub) > 0:
			resp = r.sub[0]
			r.sub = r.sub[1:]
		case !isSub && len(r.main) > 0:
			resp = r.main[0]
			r.main = r.main[1:]
		}
		r.mu.Unlock()
		// 流式请求（stream:true）按 OpenAI chunk 帧回放；非流式回整体 JSON
		if v, _ := body["stream"].(bool); v {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, sseFramesFromResponse(resp))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, resp)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *routedFake) model(t *testing.T) *ai.ChatModel {
	t.Helper()
	m, err := ai.NewChatModel(ai.Config{APIURL: r.srv.URL, Model: "gpt-test", APIKey: "sk"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// taskObservations 收全部请求体中含 <task_result 的工具观察内容。
func (r *routedFake) taskObservations() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, body := range r.reqs {
		msgs, _ := body["messages"].([]any)
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			if c, _ := mm["content"].(string); strings.Contains(c, "<task_result") {
				out = append(out, c)
			}
		}
	}
	return out
}

// anyRequestContains 任一请求的任一消息含指定文本。
func (r *routedFake) anyRequestContains(substr string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, body := range r.reqs {
		msgs, _ := body["messages"].([]any)
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			if c, _ := mm["content"].(string); strings.Contains(c, substr) {
				return true
			}
		}
	}
	return false
}

// TestHarnessTaskNestedGuard 嵌套守护：串行子任务内的 task 调用被拒绝，
// 子代理以普通结果继续完成，外层照常收口。子代理须显式配 task（`*` 公开组
// 不含 task——4.2.0 语义；守护防的就是这种显式配置，general 缺省已不带）。
func TestHarnessTaskNestedGuard(t *testing.T) {
	r := newRoutedFake(t,
		[]string{toolCallJSON("task", `{"agent_name":"tasker","prompt":"外层活"}`),
			finalJSON("外层完成")},
		[]string{toolCallJSON("task", `{"agent_name":"tasker","prompt":"里层活"}`),
			finalJSON("里层收到拒绝，直接完成")})
	e := newRoutedEngine(t, r.model(t), harness.WithDefaultTools("task"))
	e.AgentManager().AddAgentIfAbsent(harness.NewDefinitionBuilder("tasker").
		Description("显式配了 task 的试探代理").
		SystemPrompt("你是全能执行专家（测试定制：被显式配了 task 工具）。").
		ToolsAdd("task").
		Build())

	text, err := e.HandleText(context.Background(), "main", "外层")
	if err != nil || text != "外层完成" {
		t.Fatalf("端到端：%q %v", text, err)
	}
	// 守护拒绝以普通文本观察送达子代理（不包 task_result）；外层收到的
	// <task_result 只应有子代理的完成结果一条
	obs := r.taskObservations()
	if len(obs) != 1 || !strings.Contains(obs[0], "里层收到拒绝，直接完成") {
		t.Fatalf("外层应收到子代理完成结果：%v", obs)
	}
	if !r.anyRequestContains("不能在子任务内嵌套调用") {
		t.Fatalf("子代理应收到嵌套拒绝观察：%v", r.reqs)
	}
}

// TestHarnessTaskStartWait 后台推进：task_start 立即回执 → task_wait 阻塞
// 收集结果 → 模型收口。
func TestHarnessTaskStartWait(t *testing.T) {
	r := newRoutedFake(t,
		[]string{toolCallJSON("task_start", `{"agent_name":"general","prompt":"后台活"}`),
			toolCallJSON("task_wait", `{}`),
			finalJSON("后台任务收口完成")},
		[]string{finalJSON("后台完成")})
	e := newRoutedEngine(t, r.model(t), harness.WithDefaultTools("task"))

	text, err := e.HandleText(context.Background(), "main", "推进")
	if err != nil || text != "后台任务收口完成" {
		t.Fatalf("端到端：%q %v", text, err)
	}
	obs := r.taskObservations()
	if len(obs) == 0 || !strings.Contains(obs[len(obs)-1], `status="done"`) ||
		!strings.Contains(obs[len(obs)-1], "后台完成") {
		t.Fatalf("task_wait 观察应含结果包裹：%v", obs)
	}
}

// TestHarnessTaskWaitNoLoopFalsePositive 无参 task_wait 逐个收集不得触发
// StopLoop 自纠提示：等待/收集类调用参数恒 {}、指纹恒定，不构成动作身份
// （引擎默认豁免 task_wait；不豁免则收集 ≥3 个结果即注入 Loop Detected）。
func TestHarnessTaskWaitNoLoopFalsePositive(t *testing.T) {
	r := newRoutedFake(t,
		[]string{
			toolCallJSON("task_start", `{"agent_name":"general","prompt":"任务A"}`),
			toolCallJSON("task_start", `{"agent_name":"general","prompt":"任务B"}`),
			toolCallJSON("task_wait", `{}`),
			toolCallJSON("task_wait", `{}`),
			toolCallJSON("task_wait", `{}`),
			toolCallJSON("task_wait", `{}`),
			finalJSON("全部收集完成")},
		[]string{finalJSON("后台完成A"), finalJSON("后台完成B")})
	e := newRoutedEngine(t, r.model(t), harness.WithDefaultTools("task"))

	text, err := e.HandleText(context.Background(), "main", "并行收集")
	if err != nil || text != "全部收集完成" {
		t.Fatalf("端到端：%q %v", text, err)
	}
	if r.anyRequestContains("检测到潜在循环") {
		t.Fatal("无参 task_wait 收集流不应触发 Loop Detected 误报")
	}
	// 前两次等待各收集一个结果（观察随历史在后续请求重复出现，按 task_id
	// 去重），后两次无待收任务直接回文案
	idAttr := regexp.MustCompile(`task_id="(task-[0-9a-f]+)"`)
	ids := map[string]bool{}
	for _, o := range r.taskObservations() {
		if strings.Contains(o, `status="done"`) {
			for _, m := range idAttr.FindAllStringSubmatch(o, -1) {
				ids[m[1]] = true
			}
		}
	}
	if len(ids) != 2 {
		t.Fatalf("应恰好收集 2 个不同后台任务：%v", ids)
	}
}

// TestHarnessTaskQueue 后台队列：并行上限 1 → 第二个任务排队，首个完成后补位。
func TestHarnessTaskQueue(t *testing.T) {
	r := newRoutedFake(t, nil, []string{finalJSON("后台完成")})
	e := newRoutedEngine(t, r.model(t),
		harness.WithDefaultTools("task"), harness.WithSubagentDefaultConcurrency(1))
	tools := taskTools(t, e)

	idA := extractTaskID(t, callTool(t, tools["task_start"], taskToolCtx("main"),
		map[string]any{"agent_name": "general", "prompt": "任务A"}))
	startB := callTool(t, tools["task_start"], taskToolCtx("main"),
		map[string]any{"agent_name": "general", "prompt": "任务B"})
	if !strings.Contains(startB, "<status>queued</status>") {
		t.Fatalf("容量满应排队：%s", startB)
	}
	idB := extractTaskID(t, startB)

	// 等 A 完成（首个轮询的 task_wait 阻塞至完成）
	outA := callTool(t, tools["task_wait"], taskToolCtx("main"), map[string]any{"task_id": idA})
	if !strings.Contains(outA, `status="done"`) {
		t.Fatalf("A 应完成：%s", outA)
	}
	outB := callTool(t, tools["task_wait"], taskToolCtx("main"), map[string]any{"task_id": idB})
	if !strings.Contains(outB, `status="done"`) {
		t.Fatalf("排队任务补位后应完成：%s", outB)
	}
}

// TestHarnessTaskStop 三态：运行中停止（等待收口+结果保留可续查）；排队
// 取消；未知 id；已完成直取结果。
func TestHarnessTaskStop(t *testing.T) {
	f := newFakeOpenAI(t)
	f.delay = 800 * time.Millisecond
	e := newTestEngine(t, f,
		harness.WithDefaultTools("task"), harness.WithSubagentDefaultConcurrency(1))
	tools := taskTools(t, e)

	// ① A 运行中（慢）；B 容量满排队
	idA := extractTaskID(t, callTool(t, tools["task_start"], taskToolCtx("main"),
		map[string]any{"agent_name": "general", "prompt": "慢活"}))
	idB := extractTaskID(t, callTool(t, tools["task_start"], taskToolCtx("main"),
		map[string]any{"agent_name": "general", "prompt": "排队活"}))

	// ② 排队取消
	if out := callTool(t, tools["task_stop"], taskToolCtx("main"),
		map[string]any{"task_id": idB}); !strings.Contains(out, `status="cancelled"`) {
		t.Fatalf("排队取消：%s", out)
	}

	// ③ 运行中停止（等待收口）+ 停止后结果保留可续查
	out := callTool(t, tools["task_stop"], taskToolCtx("main"), map[string]any{"task_id": idA})
	if !strings.Contains(out, `status="stopped"`) {
		t.Fatalf("运行中停止：%s", out)
	}
	if again := callTool(t, tools["task_stop"], taskToolCtx("main"),
		map[string]any{"task_id": idA}); !strings.Contains(again, `status="stopped"`) {
		t.Fatalf("停止后续查：%s", again)
	}

	// ④ 未知 id
	if out := callTool(t, tools["task_stop"], taskToolCtx("main"),
		map[string]any{"task_id": "task-none"}); !strings.Contains(out, "未找到任务") {
		t.Fatalf("未知 id：%s", out)
	}

	// ⑤ 已完成直取结果
	f.delay = 0
	idC := extractTaskID(t, callTool(t, tools["task_start"], taskToolCtx("main"),
		map[string]any{"agent_name": "general", "prompt": "快活"}))
	callTool(t, tools["task_wait"], taskToolCtx("main"), map[string]any{"task_id": idC}) // 阻塞至完成
	if out := callTool(t, tools["task_stop"], taskToolCtx("main"),
		map[string]any{"task_id": idC}); !strings.Contains(out, `status="done"`) {
		t.Fatalf("已完成直取：%s", out)
	}
}

// TestHarnessTaskResultSpill 超长结果落盘（>20000 字符 → <workspace>/.files/task/）。
func TestHarnessTaskResultSpill(t *testing.T) {
	dir := t.TempDir()
	big := strings.Repeat("很长的结果内容", 5000) // 35000 chars
	r := newRoutedFake(t, nil, []string{finalJSON(big)})
	e := newRoutedEngine(t, r.model(t),
		harness.WithDefaultTools("task"), harness.WithWorkspace(dir))
	tools := taskTools(t, e)

	out := callTool(t, tools["task"], taskToolCtx("main"),
		map[string]any{"agent_name": "general", "prompt": "产大结果"})
	pathRe := regexp.MustCompile(`(/[^\s（(]*result\.txt)`)
	path := pathRe.FindString(out)
	if path == "" || !strings.Contains(out, "已落盘") {
		t.Fatalf("超长结果应落盘：%q", tail(out, 200))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != len(big) {
		t.Fatalf("落盘全文长度：%d", len(data))
	}
}

// callTool 工具调用取文本。
func callTool(t *testing.T, tool ai.FunctionTool, ctx context.Context, args map[string]any) string {
	t.Helper()
	r := tool.Call(ctx, args)
	if r == nil {
		t.Fatal("工具结果为空")
	}
	return r.ContentText()
}
