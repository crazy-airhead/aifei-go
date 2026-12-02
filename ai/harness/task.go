// task.go 子任务调度能力包（对标 solon-ai 4.2.0 TaskTalent 终态四工具）：
// task（串行同步）/ task_start（入队后台）/ task_wait（阻塞等待+状态列表）/
// task_stop（停止/取结果）。子任务 = 独立子会话（taskId 即子会话 id）+ 独立
// react 运行；父停止经 ctx 取消链传播（ParentStopLink 的 Go 对应—— WithoutCancel
// 派生 + 父 ctx 观察者）；嵌套守护取上游 TASK_DEPTH 的 ToolContext 形态；
// 超长结果落盘 spill。上游 multitask/generate 已在 4.2.0 下线，不再保留。
package harness

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/crazy-airhead/aifei-go/ai"
	"github.com/crazy-airhead/aifei-go/ai/agent"
	"github.com/crazy-airhead/aifei-go/ai/agent/react"
	"github.com/crazy-airhead/aifei-go/log"
)

// 工具名与常量（对标 TaskTalent 常量族）。
const (
	ToolTask      = "task"
	ToolTaskStart = "task_start"
	ToolTaskWait  = "task_wait"
	ToolTaskStop  = "task_stop"

	// DefaultSubagentConcurrency 子任务并行缺省上限（上游 5）。
	DefaultSubagentConcurrency = 5
	// MaxSubagentConcurrency 硬上限（上游钳制 10）。
	MaxSubagentConcurrency = 10
	// TaskIDPrefix 任务 id 前缀（task-32hex；id 即子会话 id）。
	TaskIDPrefix = "task-"
	// MaxTaskResultChars 结果驻留上限（超出 spill 落盘——上游 20000）。
	MaxTaskResultChars = 20000
	// MetaSubtasks 任务清单挂会话/工具上下文的键。
	MetaSubtasks = "_subtasks"
	// taskDepthKey 嵌套深度键（ToolContext；上游 TASK_DEPTH ThreadLocal 的
	// Go 形态——工具上下文随请求面传播）。
	taskDepthKey = "__taskDepth"
)

// normalizeConcurrency 并行上限归一（0→缺省 5；>10→10；<0→缺省）。
func normalizeConcurrency(n int) int {
	if n <= 0 {
		return DefaultSubagentConcurrency
	}
	if n > MaxSubagentConcurrency {
		return MaxSubagentConcurrency
	}
	return n
}

// taskState 子任务状态：queued/running/done/stopped/cancelled。
type taskState string

const (
	taskQueued    taskState = "queued"
	taskRunning   taskState = "running"
	taskDone      taskState = "done"
	taskStopped   taskState = "stopped"
	taskCancelled taskState = "cancelled"
)

// SubTask 子任务（运行态由内部 mu 保护；对外只读快照）。
type SubTask struct {
	ID        string
	AgentName string
	Prompt    string
	CreatedAt time.Time

	mu        sync.Mutex
	state     taskState
	result    string
	err       error
	cancel    context.CancelFunc
	done      chan struct{}
	collected bool
	parentCtx context.Context // 发起时的父工具 ctx（排队补位启动用）
}

// State 状态名。
func (st *SubTask) State() string {
	if st == nil {
		return ""
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return string(st.state)
}

// ResultState 结果快照（状态+文本）。
func (st *SubTask) ResultState() (string, string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return string(st.state), st.result
}

// Done 结束信号（运行中任务在 cancel 后关闭）。
func (st *SubTask) Done() <-chan struct{} {
	if st == nil {
		return nil
	}
	return st.done
}

// finish 终态登记（恰一次语义由调用方顺序保证）。
func (st *SubTask) finish(state taskState, result string, err error) {
	st.mu.Lock()
	if st.state == taskRunning || st.state == taskQueued {
		st.state = state
		st.result = result
		st.err = err
	}
	st.mu.Unlock()
	select {
	case <-st.done:
	default:
		close(st.done)
	}
}

// stop 请求停止（queued/running 才有效；返回是否触发）。
func (st *SubTask) stop() taskState {
	st.mu.Lock()
	cur := st.state
	if cur == taskQueued || cur == taskRunning {
		if st.cancel != nil {
			st.cancel()
		}
		if cur == taskQueued {
			st.state = taskCancelled
		} else {
			st.state = taskStopped
		}
		cur = st.state
	}
	st.mu.Unlock()
	return cur
}

// TaskTalent 子任务能力包（4.2.0 四工具终态）。
type TaskTalent struct {
	ai.TalentBase
	engine             *Engine
	defaultConcurrency int

	mu       sync.Mutex
	tasks    map[string]*SubTask // taskId → 任务（全态可查——stopped 结果保留可续查）
	queue    []string            // 排队 FIFO（taskId）
	byParent map[string][]string // 父会话 id → 关联任务 id
}

// NewTaskTalent 构造（concurrency 缺省 5，钳制 [1,10]）。
func NewTaskTalent(engine *Engine, concurrency int) *TaskTalent {
	return &TaskTalent{
		engine:             engine,
		defaultConcurrency: normalizeConcurrency(concurrency),
		tasks:              map[string]*SubTask{},
		byParent:           map[string][]string{},
	}
}

// SetDefaultConcurrency 运行时调整并行上限（钳制 [1,10]）。
func (t *TaskTalent) SetDefaultConcurrency(n int) {
	t.mu.Lock()
	t.defaultConcurrency = normalizeConcurrency(n)
	t.mu.Unlock()
}

// Name 名称。
func (t *TaskTalent) Name() string { return "task" }

// Description 描述。
func (t *TaskTalent) Description() string { return "子任务调度（并行/等待/停止）" }

// Instruction 动态指令（可用子代理清单 + 四工具策略——上游 getInstruction 形态）。
func (t *TaskTalent) Instruction(p *ai.Prompt) string {
	var sb strings.Builder
	sb.WriteString("## 当前可用的子代理\n<available_agents>\n")
	for _, def := range t.engine.AgentManager().Agents() {
		sb.WriteString(fmt.Sprintf("  - \"%s\": %s\n", def.Name(), def.Metadata.Description))
	}
	sb.WriteString("</available_agents>\n")
	sb.WriteString(`## 子任务策略：
1. 互不干扰的独立单元用 task_start 并行推进，task_wait 等待收口
2. 需要立即拿到结果的单发任务用 task（串行同步）
3. 子代理看不到主会话历史，prompt 必须自带全部背景
4. task 不能嵌套调用（子代理内再用 task 会被拒绝，请改 task_start）`)
	return sb.String()
}

// Tools 工具集（task/task_start/task_wait/task_stop）。
func (t *TaskTalent) Tools(p *ai.Prompt) []ai.FunctionTool {
	return []ai.FunctionTool{
		ai.NewTool(ToolTask).
			Desc("同步执行一个子任务（串行；阻塞至子代理完成；不可嵌套调用）").
			StringParam("agent_name", "子代理名（可用清单见指令；空=主代理）", false).
			StringParam("prompt", "任务提示（自带全部背景）", true).
			Handler(t.toolTask).Build(),
		ai.NewTool(ToolTaskStart).
			Desc("后台启动一个子任务（并行；立即返回 task_id 与状态；达并行上限时排队）").
			StringParam("agent_name", "子代理名（空=主代理）", false).
			StringParam("prompt", "任务提示（自带全部背景）", true).
			Handler(t.toolTaskStart).Build(),
		ai.NewTool(ToolTaskWait).
			Desc("等待子任务完成并取结果（无 task_id 时取最早一个已完成未收集任务；无在途任务时提示）").
			StringParam("task_id", "任务 id（task_start 返回；空=自动选择）", false).
			Handler(t.toolTaskWait).Build(),
		ai.NewTool(ToolTaskStop).
			Desc("停止子任务（排队中直接取消；运行中停止并保留部分结果；已完成的直接返回结果）").
			StringParam("task_id", "任务 id", true).
			Handler(t.toolTaskStop).Build(),
	}
}

// ---- 工具处理器 ----

// toolTask 串行同步执行（调用方 goroutine 阻塞；嵌套守护拒绝）。
func (t *TaskTalent) toolTask(ctx context.Context, args map[string]any) (any, error) {
	if depthOf(ctx) > 0 {
		return "task 不能在子任务内嵌套调用：子代理请改用 task_start 后台推进，或直接完成任务", nil
	}
	parentID := sessionIDOf(ctx)
	st := t.register(parentID, strArg(args, "agent_name"), strArg(args, "prompt"), ctx)
	defer t.releaseRunning(parentID, st.ID)
	t.execute(ctx, st)
	state, result := st.ResultState()
	return t.wrapResult(st, state, result), nil
}

// toolTaskStart 后台启动（容量满则排队；立即返回状态 XML）。
func (t *TaskTalent) toolTaskStart(ctx context.Context, args map[string]any) (any, error) {
	if depthOf(ctx) > 0 {
		return "task_start 不能在子任务内调用：子代理请直接完成任务", nil
	}
	parentID := sessionIDOf(ctx)
	st := t.register(parentID, strArg(args, "agent_name"), strArg(args, "prompt"), ctx)

	if !t.tryAdmit(st, parentID, ctx) {
		return fmt.Sprintf("<task_started>\n  <task_id>%s</task_id>\n  <status>queued</status>\n</task_started>", st.ID), nil
	}
	return fmt.Sprintf("<task_started>\n  <task_id>%s</task_id>\n  <status>running</status>\n</task_started>", st.ID), nil
}

// toolTaskWait 阻塞等待（200ms 心跳复检父停止；无参自动选最早未收集任务）。
func (t *TaskTalent) toolTaskWait(ctx context.Context, args map[string]any) (any, error) {
	st := t.pickForWait(strArg(args, "task_id"))
	if st == nil {
		return "当前没有待处理的后台子任务", nil
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-st.done:
			t.markCollected(st)
			state, result := st.ResultState()
			if state == string(taskCancelled) {
				return t.wrapResult(st, state, "任务已取消"), nil
			}
			return t.wrapResult(st, state, result), nil
		case <-ctx.Done():
			// 父停止/父轮结束：任务继续后台运行，返回当前状态清单
			return t.statusList("等待被中断，后台任务继续运行"), nil
		case <-ticker.C:
			if ctx.Err() != nil {
				return t.statusList("等待被中断，后台任务继续运行"), nil
			}
		}
	}
}

// toolTaskStop 停止/取结果（stopped 任务结果保留可续查——上游冻结语义）。
func (t *TaskTalent) toolTaskStop(ctx context.Context, args map[string]any) (any, error) {
	id := strArg(args, "task_id")
	t.mu.Lock()
	st := t.tasks[id]
	if st != nil && st.State() == string(taskQueued) {
		t.unqueue(id)
	}
	t.mu.Unlock()
	if st == nil {
		return "未找到任务：" + id, nil
	}
	switch state := st.stop(); state {
	case taskCancelled:
		return t.wrapResult(st, string(taskCancelled), "排队任务已取消"), nil
	case taskStopped:
		// 等待运行体收口（上限 10s——上游 ≤10s 同款）
		select {
		case <-st.done:
		case <-time.After(10 * time.Second):
		}
		_, result := st.ResultState()
		return t.wrapResult(st, string(taskStopped), result), nil
	default:
		state, result := st.ResultState()
		return t.wrapResult(st, state, result), nil
	}
}

// ---- 调度核心 ----

// register 登记任务（queued 起步；byParent 关联；parentCtx 留作排队补位）。
func (t *TaskTalent) register(parentID, agentName, prompt string, parentCtx context.Context) *SubTask {
	st := &SubTask{
		ID:        newTaskID(),
		AgentName: agentName,
		Prompt:    prompt,
		CreatedAt: time.Now(),
		done:      make(chan struct{}),
		parentCtx: parentCtx,
	}
	t.mu.Lock()
	st.mu.Lock()
	st.state = taskQueued
	st.mu.Unlock()
	t.tasks[st.ID] = st
	t.byParent[parentID] = append(t.byParent[parentID], st.ID)
	t.mu.Unlock()
	return st
}

// tryAdmit 容量判定 + 异步启动（false = 排队）。
func (t *TaskTalent) tryAdmit(st *SubTask, parentID string, parentCtx context.Context) bool {
	t.mu.Lock()
	running := 0
	for _, id := range t.byParent[parentID] {
		if other := t.tasks[id]; other != nil && other.State() == string(taskRunning) {
			running++
		}
	}
	if running >= t.defaultConcurrency {
		t.queue = append(t.queue, st.ID)
		t.mu.Unlock()
		return false
	}
	t.mu.Unlock()
	t.startAsync(st, parentID, parentCtx)
	return true
}

// startAsync 后台启动（独立 ctx——WithoutCancel 派生 + 父停止观察者 =
// ParentStopLink 的 Go 对应：任意父停止/父轮中断取消子任务）。
func (t *TaskTalent) startAsync(st *SubTask, parentID string, parentCtx context.Context) {
	// 排队期间被取消/已收口的任务不再启动
	if st.State() != string(taskQueued) {
		return
	}
	childCtx, cancel := context.WithCancel(context.WithoutCancel(parentCtx))
	st.mu.Lock()
	st.state = taskRunning
	st.cancel = cancel
	st.mu.Unlock()

	// 父停止观察者：父 ctx 取消 → 子任务取消；子任务先完则退出
	go func() {
		if parentCtx == nil {
			return
		}
		select {
		case <-parentCtx.Done():
			st.stop()
		case <-st.done:
		}
	}()

	go func() {
		defer t.releaseRunning(parentID, st.ID)
		t.execute(childCtx, st)
	}()
}

// execute 运行体（同步/异步共用）：子会话 + 代理构建 + react 流式执行 +
// 结果落盘。ctx 取消 → react 空收尾 → stopped；嵌套深度 +1 注入子请求
// （孙任务守护判定依据）。
func (t *TaskTalent) execute(ctx context.Context, st *SubTask) {
	childSession := t.engine.GetOrNewSession(st.ID)
	hist := childSession.History()

	var def *AgentDefinition
	if st.AgentName != "" && st.AgentName != AgentMain {
		def = t.engine.agentManager.Get(st.AgentName)
	}
	if def == nil {
		def = t.engine.mainDefinition()
	}
	ag, err := t.engine.GetAgentBuilder(def, "").Build()
	if err != nil {
		st.finish(taskDone, "子代理构建失败："+err.Error(), err)
		return
	}

	req := ag.Prompt(st.Prompt).Session(hist)
	applyRunOptions(req, t.engine, &runPlan{isDelegated: true, cwd: t.engine.Workspace()}, childSession)
	req.Options(func(o *react.Options) {
		if o.ToolContext == nil {
			o.ToolContext = map[string]any{}
		}
		o.ToolContext[taskDepthKey] = depthOf(ctx) + 1
	})

	var text string
	sink := agent.EventSinkFunc(func(ev *agent.Event) error {
		if ev != nil && ev.Kind == agent.KindRunEnd {
			text = ev.Text
		}
		return nil
	})
	if err := req.Stream(ctx, sink); err != nil {
		if ctx.Err() != nil {
			st.finish(taskStopped, text, ctx.Err())
		} else {
			st.finish(taskDone, "子任务执行失败："+err.Error(), err)
		}
		return
	}
	st.finish(taskDone, t.spillIfNeeded(st, text), nil)
}

// releaseRunning 运行占位释放（排队补位：容量空出时依序启动队首排队任务）。
func (t *TaskTalent) releaseRunning(parentID, finishedID string) {
	t.mu.Lock()
	var next *SubTask
	for len(t.queue) > 0 {
		id := t.queue[0]
		t.queue = t.queue[1:]
		if st := t.tasks[id]; st != nil && st.State() == string(taskQueued) {
			next = st
			break
		}
	}
	t.mu.Unlock()
	if next != nil {
		t.startAsync(next, parentID, next.parentCtx)
	}
}

// pickForWait 选取等待目标：显式 id → 首个已完成未收集 → 首个在途。
func (t *TaskTalent) pickForWait(id string) *SubTask {
	t.mu.Lock()
	defer t.mu.Unlock()
	if id != "" {
		return t.tasks[id]
	}
	var inflight *SubTask
	for _, st := range t.tasks {
		st.mu.Lock()
		done, collected := st.state == taskDone, st.collected
		st.mu.Unlock()
		if done && !collected {
			return st
		}
		if !done && inflight == nil {
			inflight = st
		}
	}
	return inflight
}

// markCollected 标记已收集（无参 task_wait 的游标推进）。
func (t *TaskTalent) markCollected(st *SubTask) {
	st.mu.Lock()
	st.collected = true
	st.mu.Unlock()
}

// unqueue 出队。
func (t *TaskTalent) unqueue(id string) {
	for i, qid := range t.queue {
		if qid == id {
			t.queue = append(t.queue[:i], t.queue[i+1:]...)
			return
		}
	}
}

// statusList 在途任务状态清单（task_wait 被中断时的回执）。
func (t *TaskTalent) statusList(note string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var sb strings.Builder
	sb.WriteString("<background_tasks>\n")
	if note != "" {
		sb.WriteString("  <note>" + note + "</note>\n")
	}
	for _, id := range t.queue {
		st := t.tasks[id]
		if st == nil {
			continue
		}
		sb.WriteString(fmt.Sprintf("  <task id=\"%s\" status=\"queued\"/>\n", id))
	}
	for _, st := range t.tasks {
		if s := st.State(); s == string(taskRunning) {
			sb.WriteString(fmt.Sprintf("  <task id=\"%s\" status=\"running\"/>\n", st.ID))
		}
	}
	sb.WriteString("</background_tasks>")
	return sb.String()
}

// endRound 结束轮清场（引擎 afterRun 调用）：排队中任务取消（运行中保留——
// 上游 per-round 队列生命周期同款边界）。
func (t *TaskTalent) endRound(s *Session) {
	t.mu.Lock()
	var queued []string
	for _, id := range t.queue {
		queued = append(queued, id)
	}
	t.queue = nil
	t.mu.Unlock()
	for _, id := range queued {
		if st := t.taskByID(id); st != nil {
			st.stop()
		}
	}
}

// runningCount 父会话运行中子任务数（SessionStatus 注入面）。
func (t *TaskTalent) runningCount(parentID string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, id := range t.byParent[parentID] {
		if st := t.tasks[id]; st != nil && st.State() == string(taskRunning) {
			n++
		}
	}
	return n
}

// stopAll 全量停止（Shutdown 面）。
func (t *TaskTalent) stopAll() {
	t.mu.Lock()
	list := make([]*SubTask, 0, len(t.tasks))
	for _, st := range t.tasks {
		list = append(list, st)
	}
	t.queue = nil
	t.mu.Unlock()
	for _, st := range list {
		st.stop()
	}
}

// taskByID 查任务。
func (t *TaskTalent) taskByID(id string) *SubTask {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.tasks[id]
}

// wrapResult 结果包裹（<task_result> 形态 + spill 落盘）。
func (t *TaskTalent) wrapResult(st *SubTask, state, content string) string {
	content = t.spillIfNeeded(st, content)
	return fmt.Sprintf("<task_result agent=\"%s\" task_id=\"%s\" status=\"%s\">\n%s\n</task_result>",
		st.AgentName, st.ID, state, content)
}

// spillIfNeeded 超长结果落盘（<cwd>/.files/task/<taskId>/result.txt）。
func (t *TaskTalent) spillIfNeeded(st *SubTask, content string) string {
	if len(content) <= MaxTaskResultChars {
		return content
	}
	cwd := t.engine.Workspace()
	if cwd == "" {
		cwd = "."
	}
	dir := filepath.Join(cwd, ".files", "task", st.ID)
	if err := os.MkdirAll(dir, 0o755); err == nil {
		file := filepath.Join(dir, "result.txt")
		if err := os.WriteFile(file, []byte(content), 0o644); err == nil {
			return fmt.Sprintf("结果超过 %d 字符，已落盘 %s（请用 read 工具读取全文）", MaxTaskResultChars, file)
		}
	}
	log.Warn("harness: task %s result spill failed", st.ID)
	return content[:MaxTaskResultChars] + "\n…（结果过长且落盘失败，已截断）"
}

// ---- 小工具 ----

// newTaskID task-32hex。
func newTaskID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%s%d", TaskIDPrefix, time.Now().UnixNano())
	}
	return TaskIDPrefix + hex.EncodeToString(b)
}

// depthOf 嵌套深度（ToolContext __taskDepth）。
func depthOf(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	tc := ai.ToolContextOf(ctx)
	if v, ok := tc[taskDepthKey].(int); ok {
		return v
	}
	if v, ok := tc[taskDepthKey].(float64); ok {
		return int(v)
	}
	return 0
}

// sessionIDOf 会话 id（ToolContext ai.AttrSessionID——agent.call 注入）。
func sessionIDOf(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ai.ToolContextOf(ctx)[ai.AttrSessionID].(string)
	return v
}

// strArg 字符串参数。
func strArg(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	s, _ := args[key].(string)
	return strings.TrimSpace(s)
}
