---
name: upstream-sync
description: 分析上游仓库（Java aifei、solon、solon-ai、solon-flow）自上次核对以来的变更，逐项分类评估（已同步/建议引入/不适用/待评估），产出 docs/arch/upstream-sync/ 报告并推进基线。当用户要"同步上游"、"看看上游变了什么"、"评估上游某变更是否值得引入"时使用。
---

# 上游同步分析（aifei Java / solon 系）

对照上游仓库与 aifei-go 现状，产出**决策输入**报告：变更清单 + 逐项评级 + 建议引入排序。报告是给用户拍板的输入，不是拍板本身。

**产出物**（每次运行）：

1. `docs/arch/upstream-sync/YYYY-MM-DD.md` — **累计式同步文档**，文件名 = 本累积期首轮扫描日期：零落地期每轮增量更新同一份；期间有建议项落地则新开一份以当轮日期命名的文档从头累计，旧期保留作历史（发布到文档站，侧边栏每期一条）
2. `docs/arch/upstream-sync/_state.md` — 基线推进（`_` 前缀被 srcExclude 排除，不发布）

## 上游仓库

基线 hash 一律读 `_state.md`，不要凭记忆。四个仓的远端/基线各有坑，见文末。

**镜像布局**：四个上游镜像统一在 `/Users/airhead/WorkSpace/aifei/upstream/`，镜像即本技能的专属工作区。

| 仓库 | 镜像路径 | 上游 ref | 对应 Go 模块 |
|------|----------|----------|--------------|
| aifei (Java) | `/Users/airhead/WorkSpace/aifei/upstream/aifei` | `origin/main`（jfinal 官方） | 见下方映射表 |
| solon | `/Users/airhead/WorkSpace/aifei/upstream/solon` | `origin/main` | 见下方映射表 |
| solon-ai | `/Users/airhead/WorkSpace/aifei/upstream/solon-ai` | `origin/main` | 见下方映射表 |
| solon-flow | `/Users/airhead/WorkSpace/aifei/upstream/solon-flow` | `origin/main` | `./flow` + `./plugins/flow` |

**观察仓**（默认不扫，用户点名才纳入——把条目加进 `_state.md` 即可）：
`goldsyear/damibus`（dami 起源）、`goldsyear/solon-plugins`。

## 子项目 → Go 模块映射

**aifei Java 模块**：core `aifei/`→`./aifei`+`./http`+`./server`；`aifei-enjoy`→`./enjoy`+`./db/sql`；`aifei-db`→`./db`+`./tools/generator`（类型映射/元数据联动）；`aifei-json`→`./json`；`aifei-log`→`./log`；`aifei-proxy`→不迁（Go 用 Handler 链/Interceptor，见 CLAUDE.md 设计决策表）；`aifei-undertow`→`./http`+`./server`。历史决定排除：`aifei-json-snack4`（json 模块已定 v2 内核方案，见 docs/arch/json-v2.md）。

**solon 主仓**：唯一移植面是 nami→`./nami`（2026-06-25 移植；⚠ 2026-10-14 上游重构把 nami 从 `solon-projects/nami` 挪到顶层 `nami-projects/`——圈范围用新路径，考古历史提交仍可用旧路径过滤）。其余子项目（solon-web/solon-data/solon-net/solon-serialization 等）是 Java aifei 核的对应物，**不逐项迁移**——只做概念级观察（重点：solon-net/remoting 形态、SnEL 演进）。仓库根另有 `UPDATE_LOG.md`（含 v1/v2/v3 分卷）。

**solon-ai 子项目**：`solon-ai-core`→`./ai`；`solon-ai-llm-dialects`→`./ai/dialect/*`；`solon-ai-agent`→`./ai/agent/{simple,react,team}`；`solon-ai-flow`→`./ai/flow`；`solon-ai-loop`→`./ai/loop`；`solon-ai-harness`→`./ai/harness`；`mcp-core`+`solon-ai-mcp`→`./mcp`+`./ai/mcp`；`solon-ai-rag-*`→`./ai/rag`+`./plugins/ai/ragloader`+`./plugins/ai/ragrepo`；`solon-ai-router`→`./ai/router`；`solon-ai-talents`→`./ai/talent`+`./plugins/ai/talent/*`；`solon-ai-ui`→`./ai/ui/*`；`solon-ai-sandbox`→`./sandbox`。**表外子目录 = 未迁移**：`acp-*`/`solon-ai-acp`/`solon-ai-anp`（Agent 通信/网络协议，新领域）、`__release`/`docs`/`*-parent`（非代码）。

## 流程

### 0. 解析参数

- 无参数 = 全部三个仓库
- `/upstream-sync aifei`（或 `solon-ai`、`solon-flow`）= 只扫指定仓库
- `/upstream-sync --since <tag|hash>` = 临时改基线重扫某区间（**不落盘**，不推进 `_state.md`）
- `/upstream-sync --full` = 忽略基线全量重扫（慎用；`_state.md` 缺基线的仓库首跑时也走这条，先问用户基线定在哪——宁可问不猜，solon-ai 可用 `v4.1.1` 迁移基线）

### 1. fetch 同步镜像

```bash
git -C <path> fetch --all --quiet
```

四个镜像仓是技能的专属工作区：可 fetch、可切分支、可快进合并（用户不会主动改上游，原工作副本不在分析路径上）；一律不 push、不改写历史。fetch 失败（离线）→ 用本地已有 refs 继续，报告头部标注"截至镜像最后 fetch"。

### 2. 圈定变更范围

```bash
# 总量与时间窗
git -C <path> log --oneline --no-merges <baseline>..<upstream> | wc -l
git -C <path> log --format='%h %ad %s' --date=short <baseline>..<upstream>
# 期间发布的版本（报告头部引用）
git -C <path> log --decorate --oneline <baseline>..<upstream> | grep 'tag: v'
# 某区域的体量
git -C <path> diff --stat <baseline>..<upstream> -- <dir>
```

solon-ai 与 solon 主仓都是 monorepo，先按子项目分组再逐组分析（solon 主仓子目录带 `solon-projects/` 前缀，唯 nami 自 2026-10-14 在顶层 `nami-projects/`；nami 面是重点，其余子项目只看总量）：

```bash
for d in <子项目目录...>; do echo "== $d: $(git -C <path> log --oneline <baseline>..<upstream> -- $d | wc -l | tr -d ' ') 提交"; done
```

同时读上游自带的 `UPDATE_LOG.md`（solon-ai 与 solon 仓库根都有，**新版本小节在上、旧在下**）：取基线版本小节之上的所有小节（含顶部未发布段），与 git log 双向核对——changelog 可能滞后或包含未合入内容，以 git 为准、以 changelog 校漏。

### 3. 逐主题分析

- 提交多时先按主题聚类（一个主题通常横跨多提交，参照 docs/arch/java-v1.1.0-sync.md 的归纳方式），`git show <hash>` / `git log -p <range> -- <dir>` 细读关键提交
- 每个主题对照 Go 侧现状：CLAUDE.md 模块表与架构段、`docs/arch/ai|flow/` 契约、代码本身
- 上游不兼容变更（UPDATE_LOG 会标注）即使不引入也要在报告中显式记录——它们改变"上游语义基准"

### 4. 分类评级

| 标记 | 含义 | 判据 |
|------|------|------|
| ✅ 已同步 | Go 侧有等价实现 | **必须指认到 Go 文件或契约章节**；指认不了就降级 ❓ |
| 🟢 建议引入 | 该跟进 | 修 Go 侧真实缺口/bug/安全，或高价值能力。标 P0（正确性/安全）/P1（重要能力）/P2（锦上添花），给 Go 落点模块 + 工作量粗估 |
| 🟡 值得注意 | 不引入但记录 | 方向信号、依赖前提未就绪、留待再评估 |
| ⚪ 不适用 | 明确不迁 | 语言/范式差异，或有意偏离（能引用 CLAUDE.md/docs 里的 deviation 说明则引用） |
| ❓ 待评估 | 拿不准 | 列出卡点，交用户拍板 |

### 5. 增量更新或新建累计文档 `docs/arch/upstream-sync/YYYY-MM-DD.md`

文档按**累积期**组织，文件名 = 该期首轮扫描日期。先判定期切换（以 Go 代码/git log 取证，不能凭记忆）：

- **零落地 → 累加**：自当前文档建立以来 Go 侧没有落地任何建议项 → 增量更新现有这份文档，不新建文件
- **有落地 → 开新期**：期间有建议项落地（哪怕一项）→ 新建以本轮日期命名的 `YYYY-MM-DD.md` 从头累计；未落地项搬入新文档（保留首提轮次标注），已落地项不进新建议表（扫描日志行记「上期落地 X 项」）；旧期文档原样保留作历史
- `_state.md` 的 `last_report` 同步指向当前期文档

对当前文档的增量更新规则：

- **新发现**：新主题写入对应仓库小节（沿用逐主题结构：上游做了什么 / Go 侧现状 / 评级 + 理由）；新建议按优先级插入「建议引入」表并标注首提轮次
- **未落地项保留**：原样保留表行与小节；Go 落点行号已变则更新；上游对同一主题有新动作（修复/撤回/修订）则改写该条依据并注明（例：task_result_read 建了又撤）
- **已落地项移除**：从建议表删行，对应小节评级改 `✅ 已落地（YYYY-MM-DD）`——**判定必须当轮落到 Go 代码取证**，不能凭上一轮报告或记忆断言已落地
- **拍板结果回写**：对应条目下加 `> **YYYY-MM-DD 拍板**：…` 行（历史先例：docs/arch/java-v1.1.0-sync.md 多轮拍板定稿）
- **扫描日志**：文末日志表追加一行（轮次/日期/区间与基线推进/要点）
- 头部「当前基准」与累计统计更新；本轮对已记录主题的复核结论（如「旧形态仍在/已变」）并进对应小节，不单开「重申」章节

文档骨架（新期创建或小节缺失时补齐；标题注明起始日期，如 `# 上游同步（累计评估 2026-12-02 起）`）：

```markdown
# 上游同步（累计评估 YYYY-MM-DD 起）

> 说明：累计式文档，文件名=本累积期首轮扫描日期；零落地期累加更新，有落地开新期；基线状态见 _state.md（不发布）；拍板以 > **YYYY-MM-DD 拍板** 行回写。
>
> **评级标记**（表须随文档发布，读者没有本技能的上下文）：✅ 已同步（Go 有等价实现/天然免疫，指认到文件行）· 🟢 建议引入（P0=正确性/安全、P1=重要能力、P2=锦上添花，P2-low 更弱）· 🟡 值得注意（不引入但记录）· ⚪ 不适用（语言/范式差异或有意偏离）· ❓ 待评估（交用户拍板）

## 当前基准（YYYY-MM-DD 第 N 轮）
| 仓库 | 累计扫描 | 时间窗 | 关键节点 |

## 建议引入（未落地全量清单，按优先级）
| # | 优先级 | 变更 | 上游出处（首提轮次） | Go 落点 | 理由 | 粗估 |

## 分仓库详述
### aifei / solon / solon-ai / solon-flow
#### <主题> → 评级（建议 #N）
- 上游做了什么（提交号/文件）
- Go 侧现状
- 评级 + 理由

## 已同步确认（累计 ✅ 清单）
## 不引入但值得注意（累计）
## 待拍板（需拍板）
## 扫描日志
| 轮次 | 日期 | 区间与基线推进 | 要点 |
```

站内引用其他文档用相对链接（如 `../java-v1.1.0-sync.md`）——死链会让 `pnpm docs:build` 直接失败。更新完在 `docs/` 下跑 `pnpm --pm-on-fail=ignore docs:build` 验证（corepack 版本检查故障时该 flag 可绕过）。侧边栏每期一条：新期文档创建时在 `docs/.vitepress/config.ts` 加 `{ text: '上游同步 YYYY-MM-DD', link: '/arch/upstream-sync/YYYY-MM-DD' }`（沿用「Java v1.1.0 同步」条目的位置与格式），旧期条目保留。

### 6. 推进基线并收尾

- 更新 `_state.md`：新 baseline = 本次分析的 `<upstream>` 实际 hash（`git -C <path> rev-parse <upstream>` 取全 hash 或固定 7 位短 hash）、`analyzed_at`；`last_report` = 当前累积期文档文件名（开新期时切换）
- `--since` 临时基线**不**写回
- 有 🟢 P0 项时提醒用户：落地时按 `docs/issues/NNNN-*.md` 建回归笔记、同步 CLAUDE.md 与 docs、发版走 scripts/tag.sh 锁步（见记忆 multi-module-tagging）

## 规则与坑

1. **aifei 镜像远端已归一为 `origin`=jfinal 官方**（2026-10-22；fork/cnb 远端移除，本地 main 重置到官方线）。分析范围 `<baseline>..origin/main`。历史教训保留：**基线绝不能取 fork 线上的提交**——曾把 fork 提交 b25c056 误记为基线（不在 jfinal main 历史里），后修正为 fork 并入点 v1.1.1（76bd72ca9）；fork 线只存在于原工作副本，镜像里没有。
2. **solon-flow 的移植源是 dev 冻结快照 `062cf2f`**（2026-03-22；dev 分支此后冻结，origin/HEAD 仍指 dev）——该提交是 origin/main 的祖先，基线因此保持 062cf2f 不变，分析范围 `062cf2f..origin/main` 自然覆盖 main 上移植后的全部变更；镜像在 main 分支（2026-10-22 起）。
3. solon-ai 出现**表外新顶层目录**时单列「新领域」小节，简述它是什么、与现有模块的关系，不急着评级。
4. 判断"已同步"最容易被骗：上游修的 bug 若 Go 实现路径不同（如 Java 异常→Go error 面）可能天然免疫，也可能 Go 侧有同源 bug——必须落到 Go 代码确认，不能只看提交标题。
5. 历史先例：`docs/arch/java-v1.1.0-sync.md`（2026-08-23，用户多轮"拍板/拍板修订"后才定稿）——评级和建议可以给，结论留给用户；拍板结果回写进报告（新增 `> **YYYY-MM-DD 拍板**` 行）。
6. 大仓库提交多时（aifei 上轮 110+ 提交归纳为 6 个主题），先聚类后细读；`--no-merges` 排掉合并提交，但 merge 提交里的冲突解决偶尔藏语义变化，主题对不上时回头查。
7. 累计文档的「已落地/仍开放」判定以**当轮 Go 代码取证**为准——上一轮报告里的行号与结论可能已过时（代码在两轮之间会动）；历史轮次细节只在扫描日志表留一行摘要，详述永远以当前状态为准。期切换判断同理：`git log --since=<上期日期>` 扫建议涉及模块确认是否真落地。
8. 发版形态坑：solon-ai 的版本发布是 **main HEAD 上的版本号提交**（subject 即版本号，如 0ac60da50 "4.2.0"），git tag 后补且 gitee/github 双镜像 tag 可能不一致（fetch 时报 would clobber 属正常）——判断发版看版本提交与 UPDATE_LOG，不要只看 tag。
