<!-- upstream-sync 技能的基线状态（_ 前缀被 srcExclude 排除，不发布）。
     每次分析完成后由技能推进 baseline/analyzed_at/last_report。
     last_report 指向当前累积期文档（文件名=该期首轮扫描日期；零落地期累加更新同一份，有落地开新期）。
     手动改 baseline 即可重扫某个区间（--since 临时改基线不落盘）。
     镜像目录：/Users/airhead/WorkSpace/aifei/upstream/（2026-10-22 从工作副本整目录复制；同日远端归一：唯一远端 origin=官方仓库，fork/cnb 移除，本地 main 对齐官方，已 git clean -fdx；原工作副本技能永不触碰）。 -->

```json
{
  "aifei": {
    "path": "/Users/airhead/WorkSpace/aifei/upstream/aifei",
    "upstream": "origin/main",
    "baseline": "5a3e01d",
    "baseline_note": "2026-12-02 四扫推进（前基线 210ecc8）；本轮 11-28→11-29 共 2 提交：existsBy（Go Dao.FindExists+generator 已暴露 ✅）、locale 归一（Go strings.ToLower 天然免疫 ✅）。注意：github.com HTTP2 framing 间歇故障时用 `-c http.version=HTTP/1.1` fetch；gitee 系三仓不受影响",
    "analyzed_at": "2026-12-02",
    "last_report": "2026-12-02.md"
  },
  "solon": {
    "path": "/Users/airhead/WorkSpace/aifei/upstream/solon",
    "upstream": "origin/main",
    "baseline": "c362998cb2",
    "baseline_note": "2026-12-02 四扫推进（前基线 fe48bb91a6）；本轮 23 提交：solon 4.2.0 于 2026-11-30 正式发版（c362998cb2 即发版提交）+ solon-ai 插件清单同步（镜像 solon-ai 变更，不重复评）+ SimpleScheduler misfix/SnelUtil 松匹配/httputils reactive（均 ⚪/🟡 对 Go）。⚠ 2026-10-14 上游目录重构：nami 移至顶层 nami-projects/。遗留开放项：PlantUML 选项化(P2)（nami form 实体已于 2026-12-02 落地）。**同步策略（2026-12-02 拍板）：以发版 tag 为同步基线（当前 v4.2.0=c362998cb2），main 超出 tag 的提交不扫描不追踪——下次只在新 tag 发版后核对**",
    "analyzed_at": "2026-12-02",
    "last_report": "2026-12-02.md"
  },
  "solon-ai": {
    "path": "/Users/airhead/WorkSpace/aifei/upstream/solon-ai",
    "upstream": "origin/main",
    "baseline": "0ac60da50",
    "baseline_note": "2026-12-02 四扫推进（前基线 cf373d307）；本轮 11-09→11-30 共 99 提交，**4.2.0 已于 11-30 发版（发版点=main HEAD 0ac60da50 版本提交；项目发版形态为版本提交、tag 后补——v4.1.1 同形态；tag v4.2.0 已于 12-02 核实打上，指向 0ac60da50，发版形态判断无误）**，本轮区间终点即发版点。八主题：RAG 过滤四修（SQL LIKE/ES lk Go 解析器无算子免疫 ✅、Milvus 无后端 ⚪、Weaviate 转义 Go 同族变体缺陷 🟢 P2 weaviate.go:215）、子代理系统（generate 动态创建被撤——Go GenerateTalent 静态形态被背书 🟡）、.gitignore 感知扫描（Go mount 无感知 🟢 P2-low）、file/terminal 编码（read 4KB 探测思路适用 Go file talent 🟢 P2-low file.go:90-107）、MCP serverInfo（Go client.go:228-245 已有 ✅）、HistoryMode 历史策略 ❓、zvec 后端 🟡、IM 域 churn ❓（观望条件已满足，是否立项拍板）。跨轮未落地 P1×3/P2×3 重申。**同日 4.2.0 官方兼容说明核对（article 1521）：multitask 已下线（建议 #2/#6 落点改 task_* 三工具终态）、generate 整体移除（「静态背书」失效→拍板 #6）、新增建议 #10 anthropic is_error（方言只读 metadata 取证）、Go sub.Call 无 ctx 取消传播缺失取证**。**同日拍板落地：#1 IM 域立项（ai/harness 按 4.2.0 终态整体重写：Handle 受理/Session 运行时/HITL 卡片流/task_* 调度/扩展五钩子/host 面）、#6 GenerateTalent 摘除（generate 告警忽略）、建议 #2/#6 ✅（task.go cap+守卫+spill）；deferred：goal/queue/steer/loop、scope/principal、i18n 等**。**同日迁移审计二次落地：多积压排水活锁修复（Go 内部缺陷，`fromDrain` 旁路）+ 工具组 `*`/`**` 区分（4.2.0 tag `ToolName.java` 实锤 `*`=公有不含 task：factory.go toolAllPublic/`**` 展开/engine.go 便捷缺省 `[\"*\", \"task\"]`/general.md disallowedTools）+ StopLoop task_wait 无参收集误报豁免（ExcludeTools 排除缝，Go 原生缺陷）**。**同步策略（2026-12-02 拍板）：以发版 tag 为同步基线（当前 v4.2.0=0ac60da50），main 超出 tag 的 4.2.1 周期提交不扫描不追踪——同日误入的第五轮跟踪已整体撤销，下次只在新 tag 发版后核对**",
    "analyzed_at": "2026-12-02",
    "last_report": "2026-12-02.md"
  },
  "solon-flow": {
    "path": "/Users/airhead/WorkSpace/aifei/upstream/solon-flow",
    "upstream": "origin/main",
    "baseline": "e4f3c42",
    "baseline_note": "2026-12-02 四扫：0 提交，基线不变（062cf2f=dev 冻结快照仍是移植源，e4f3c42=v4.1.1 为分析基线）。遗留待拍板：Context vars→data 改名方式（三轮）",
    "analyzed_at": "2026-12-02",
    "last_report": "2026-12-02.md"
  }
}
```
