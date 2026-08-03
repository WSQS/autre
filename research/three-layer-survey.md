# 三层活动追踪结构调研

> Issue: https://github.com/WSQS/autre/issues/8
> 调研对象：WakaTime / ActivityWatch / Screenpipe 的 raw → session → digest 三层实现
> 目的：为 autre 的存储设计（#3）、digest 生成（#4）、git 适配器（#2）提供参考
> 调研日期：2026-08-02
> 方法：官方文档 + 仓库源码（WakaTime CLI / Wakapi / ActivityWatch aw-core / Screenpipe）

---

## TL;DR（收敛出的铁律）

1. **Raw 层是不可变的、追加写入的事件流，时间戳是主键，永不重写。** WakaTime heartbeat、ActivityWatch event、Screenpipe OCR/音频帧都遵循——raw 存的是「发生过的事实」，不是结论。所有派生层（session/digest）都从 raw 重算，不回写。

2. **Session（duration）是 raw 事件按「超时间隙」合并的产物，合并规则必须可解释、可重算。** 三家都用同一种核心算法：「相邻事件间隔 < 阈值 → 并入同一段」。阈值可配（WakaTime 默认 15min、Wakapi 默认 10min、AW pulsetime 通常 5s–30s），但合并是确定性的纯函数，给定 raw + 阈值永远算出同一结果。

3. **间隙里的「空白时间」是一个明确的设计决策，不是 bug。** WakaTime 选择「向上填充到阈值」（pad），刻意高估以补偿非打字工作；ActivityWatch 选择「中点对半切」（flood 到 gap 中点）；autre 必须显式选一种并写进 ADR，不能含糊。

4. **Digest 的计算时机只有两种合理姿势：查询时算（AW）或按天预计算 + 当天查询时算（WakaTime/Wakapi）。** 不存在「实时增量预计算」这种——因为当天数据还在涨，无法 finalize。WakaTime 的 `is_up_to_date` + HTTP 202 就是这个二分法的协议化表达。

5. **分类/聚合规则与原始数据分离存储。** WakaTime 把 project/language 等派生字段标在 heartbeat 上但仍保留 raw entity；ActivityWatch 把 regex 规则存在 UI 配置、查询时套用——改规则即可回溯重分类全部历史，永不迁移数据。autre 的 git 适配器（project = repo、language = 文件扩展名）应是查询时/会话时映射，而不是写死进 raw。

---

## WakaTime

### 数据流总览
编辑器插件 → `wakatime-cli`（Go）→ POST heartbeat → WakaTime 服务端（闭源）。客户端只负责采集与离线暂存，所有 session/digest 计算在服务端。

### 1. Raw heartbeat 的 schema

**客户端发送的字段**（来自 `wakatime-cli` 源码 `pkg/heartbeat/heartbeat.go` 的 `Heartbeat` 结构体）：

```go
type Heartbeat struct {
    Entity                string     `json:"entity"`            // 文件路径 / URL / app 名
    EntityType            EntityType `json:"type"`              // file|domain|url|app
    Category              string     `json:"category,omitempty"`// coding|browsing|building|...
    Time                  float64    `json:"time"`              // Unix epoch 秒（float）
    IsWrite               *bool      `json:"is_write,omitempty"`
    Project               *string    `json:"project,omitempty"`
    Branch                *string    `json:"branch,omitempty"`
    Language              *string    `json:"language,omitempty"`
    LineNumber            *int       `json:"lineno,omitempty"`
    CursorPosition        *int       `json:"cursorpos,omitempty"`
    Lines                 *int       `json:"lines,omitempty"`
    Dependencies          []string   `json:"dependencies,omitempty"`
    ProjectRootCount      *int       `json:"project_root_count,omitempty"`
    UserAgent             string     `json:"user_agent"`
    // AI 相关（新增）：AIInputTokens / AIOutputTokens / AISession / AILineChanges / ...
    // 注：APIKey / APIURL / LocalFile 等字段 json:"-" 不发服务端
}
```

服务端**额外存储** `editor`、`operating_system`、`machine`、`created_at`（见 Wakapi 兼容模型，WakaTime 闭源但行为一致）。

- 客户端发：`POST /api/v1/users/current/heartbeats`（单条）或 `POST /api/v1/users/current/heartbeats.bulk`（数组，**最多 25 条/请求**）。
- GET `/api/v1/users/current/heartbeats?date=YYYY-MM-DD` 返回某天全部心跳（`start`/`end`/`timezone` + `data[]`）。
- 服务端按心跳内容算 **hash** 做去重（Wakapi：`gorm:"uniqueIndex"` 的 17 字符 hash）。

**来源**：
- https://github.com/wakatime/wakatime-cli/blob/master/pkg/heartbeat/heartbeat.go
- https://wakatime.com/developers（Heartbeats / Heartbeats Bulk 端点）

### 2. 15min 间隙规则与 session 合并

**官方表述**：「Durations are created by joining multiple Heartbeats together when they're within 15 minutes of each other.」**默认 15 分钟，可在账户 Keystroke Timeout 偏好里改。**

源码实证（开源兼容服务端 Wakapi `services/duration.go` `getLive()`，逻辑与 WakaTime 文档一致）：

```go
heartbeatsTimeout := interval  // 用户可配，Wakapi 默认 10min（旧 2min），范围 1min–1h
const heartbeatPadding = 0     // 间隙超过阈值时的填充（Wakapi 设 0；WakaTime 用阈值本身填充）

for h := range heartbeats {
    d1 := models.NewDurationFromHeartbeat(h).WithTimeout(interval).Hashed()
    // ...
    sameDay := BeginOfDay(d1.Time) == BeginOfDay(latest.Time)
    dur := sameDay ? d1.Time.Sub(latest.Time.Add(latest.Duration)) : 0
    latest.Duration += (dur < heartbeatsTimeout) ? dur : heartbeatPadding

    // 开新段条件：间隔超阈值 || 不同 entity 分组 || 跨天
    if dur >= heartbeatsTimeout || latest.GroupHash != d1.GroupHash || !sameDay {
        // 开新 duration
    } else {
        latest.NumHeartbeats++
    }
}
```

**关键算法点**（这是 autre session 合并可直接抄的最小算法）：
- 心跳按时间排序，顺序遍历。
- `dur` = 当前心跳时间 − 上一段结束时间（上一段开始 + 已累加 duration）。
- `dur < timeout` → 把 `dur` 加到当前段（即「间隙被吸收进同一段」）。
- `dur >= timeout` → 当前段封口，开新段。
- 分组还看「同 entity 哈希 + 同一天」（同文件连续编辑才算一段；切文件就开新段，即使间隔很小）。

### 3. `is_up_to_date` 与 digest 预计算时机

**协议层**：stats/summaries 端点在数据未就绪时返回 **HTTP 202 Accepted** + `is_up_to_date: false`，客户端应重试。`percent_calculated` 表示后台刷新进度。

**计算时机**（Wakapi `services/aggregation.go` + `services/summary.go` 给出的清晰实现）：
- **按天预计算**：`AggregationService.Schedule()` 注释原文——「Schedule a job to (re-)generate summaries every day shortly after midnight」。每日凌晨把「昨天」整天的 summary 写库（`aggregateIntervalDays = 1`，一直聚合到「昨天 23:59:59」）。
- **当天查询时算**：`SummaryService.Retrieve()` 取已预生成的 summary 覆盖区间，再用 `getMissingIntervals()` 找出未覆盖的（主要是今天）缺口，调用 `Summarize()` 实时从 durations 算。
- **混合返回**：预计算段 + 实时段 `mergeSummaries()` 后返回。

> 这就是「为什么 `is_up_to_date` 会是 false」：今天的数据是实时拼的，可能落后于最新心跳；只有过了午夜、后台 cron 跑完，那一整天才被 finalize 成不可变的 summary。

### 4. 预计算 vs 查询时算

**结论：两者都用。** 历史天 = 预计算（持久化到 summary 表）；当天 = 查询时算（从 raw→duration→summary 现算）。这是 15min 规则能落地为「Durations」表的前提：duration 同样有后台定时重算（Wakapi：`generateDurationsInterval = 12 * time.Hour`，且 `pending` 集合防并发），查询时若 cache miss 或用户改了 timeout 就 `getLive()` 现算。

**来源**：
- https://wakatime.com/developers（stats 202 + is_up_to_date 语义）
- https://wakatime.com/faq（默认 15min keystroke timeout）
- https://github.com/muety/wakapi/blob/master/services/duration.go
- https://github.com/muety/wakapi/blob/master/services/aggregation.go
- https://github.com/muety/wakapi/blob/master/services/summary.go
- https://github.com/muety/wakapi/blob/master/models/user.go（DefaultHeartbeatsTimeout=10min、Min=1min、Max=1h）

### 设计参考点（对 autre）
- heartbeat 字段极简：核心就 `entity / type / time / project / category`，其余可选。git 适配器只需把 `entity=文件路径`、`project=仓库名`、`language=扩展名` 填进去。
- 去重用内容 hash（17 字符），离线暂存 → 联网批量补传。autre 的 git adapter 也可走「事件入队 + 后台提交」。
- SQLite 上 `time` 列存 INTEGER（epoch ms）而非 TEXT——Wakapi 为 SQLite 特意做的优化，autre 直接抄。

---

## ActivityWatch

### 数据流总览
`watcher`（aw-watcher-window / -web / -afk）→ `aw-server`（Python 或 Rust 版）→ SQLite。webui 通过 **query2** 查询语言在服务端现算视图。

### 1. Raw event 的 schema

极简，所有 watcher 共用同一个事件信封：

```json
{
  "timestamp": "2026-08-02T10:30:00Z",   // ISO8601，统一存 UTC（丢弃时区偏移）
  "duration": 12.5,                       // 秒
  "data": { ... }                         // 因 bucket 类型而异的子字典
}
```

**Bucket 模型**：bucket = 「一个 host 上一个 watcher 的事件流容器」。bucket 元数据：`id`（如 `aw-watcher-window_hostname`）、`type`（事件类型）、`hostname`、`client`、`created`、`name`。**推荐一 host × 一 watcher = 一个 bucket**。

**核心 bucket / event 类型与 `data` 子字典**：

| event type | 典型 bucket | `data` 内容 | 来源 watcher |
|---|---|---|---|
| `currentwindow` | windowbucket | `{app, title}` | aw-watcher-window |
| `web.tab.current` | webbucket | `{url, title, audible, incognito}` | aw-watcher-web |
| `afkstatus` | afkbucket | `{status: "afk"\|"not-afk"}` | aw-watcher-afk |
| `app.editor.activity` | editorbucket | `{file, project, language}` | aw-watcher-vim/code 等 |

**心跳合并（pulsetime）**：watcher 不每秒写一条，而是发「heartbeat」；`aw-server` 用 `pulsetime` 把「内容相同且间隔 < pulsetime」的相邻事件合成一条（`heartbeat_reduce` / `heartbeat_merge`）：

```python
def heartbeat_merge(last_event, heartbeat, pulsetime):
    if last_event.data == heartbeat.data:                       # 必须 data 完全相同
        pulseperiod_end = last_event.timestamp + last_event.duration + timedelta(seconds=pulsetime)
        if last_event.timestamp <= heartbeat.timestamp <= pulseperiod_end:
            last_event.duration = max(last_event.duration,
                                      (heartbeat.timestamp - last_event.timestamp) + heartbeat.duration)
            return last_event
    return None
```

> **与 WakaTime 的关键区别**：WakaTime 只要「时间在阈值内」就并段（不管 entity 是否变，靠 GroupHash 分组）；AW 的 heartbeat_merge 要求 **data 完全相同**——即「同一个窗口标题持续」才合并。这是「窗口停留」与「文件活动」两种语义的差异。

### 2. 分类「查询时算」具体怎么实现

ActivityWatch **从不把分类结果落库**。分类是 `aw_transform` 纯函数，由 webui 在每次渲染时通过 **query2** 调用：

- **规则存储**：分类规则（regex）存在 **webui 的用户配置**（`src/stores/categories.ts` pinia store，可导入导出），不是 aw-server 的表。默认规则在 `src/util/classes.ts` 的 `defaultCategories`：

```ts
{ name: ['Work'],                 rule: { type: 'regex', regex: 'Google Docs|libreoffice|ReText' } },
{ name: ['Work', 'Programming'],  rule: { type: 'regex', regex: 'GitHub|Stack Overflow|vim|Spyder' } },
{ name: ['Media', 'Video'],       rule: { type: 'regex', regex: 'YouTube|Plex|VLC' } },
{ name: ['Comms', 'Email'],       rule: { type: 'regex', regex: 'Gmail|Thunderbird|mutt' } },
{ name: ['Uncategorized'],        rule: { type: null } },
// ... 多层父子结构
```

- **查询时套用**：`categorize()`（`aw_transform/classify.py`）对每个事件 in-place 写入 `e.data["$category"]`：

```python
class Rule:
    def match(self, e):
        values = [e.data.get(k) for k in self.select_keys] or list(e.data.values())
        return any(isinstance(v, str) and self.regex.search(v) for v in values)

def _categorize_one(e, classes):
    e.data["$category"] = _pick_category([c for c, rule in classes if rule.match(e)])
    return e

def _pick_deepest_cat(t1, t2):   # 多规则命中时取最深（最具体）分类
    return t2 if len(t2) >= len(t1) else t1
```

- **query2 串联**：一次视图查询是「`q2_filter_period_intersect` → `q2_categorize` → `q2_merge_events_by_keys` → `q2_chunk_events_by_key`」的管道，全在内存、对 raw events 现算。`/api/0/query/` 把这段管道发到 aw-server 执行。
- **间隙填充**（session 的另一面）：`flood()`（`aw_transform/flood.py`）——「gap ≤ pulsetime 时，相同 data 邻接事件跨越 gap 合并；不同 data 则双方各延伸到 gap 中点」。这是 AW 对「不确定区间」的明确处理（issue #124 的数据采集不确定性）。

### 3. 为什么选「查询时算」而不是存死

代码与文档没有一处「我们决定……」的宣言，但从实现可以反推出**强设计理由**：

- **规则可回溯重分类全部历史，零数据迁移**。改一条 regex，十年的旧事件立即按新分类显示——因为 raw 是不可变单一事实源，分类只是视图。
- **避免数据复制与一致性问题**。存死意味着「raw 变 → 已存的分类也要重算」；查询时算则天然一致。
- **代价**：查询成本高。AW 走的是「本地单用户、数据量有限、查询频次低」的路线，付得起这个成本。这与 WakaTime「多租户 SaaS、要扛大量 dashboard 查询」形成对照——后者必须预计算。

**来源**：
- https://docs.activitywatch.net/en/latest/buckets-and-events.html
- https://docs.activitywatch.net/en/latest/features/categorization.html
- https://docs.activitywatch.net/en/latest/api.html（query2）
- https://docs.activitywatch.net/en/latest/architecture.html
- https://github.com/ActivityWatch/aw-core/blob/master/aw_transform/heartbeats.py
- https://github.com/ActivityWatch/aw-core/blob/master/aw_transform/classify.py
- https://github.com/ActivityWatch/aw-core/blob/master/aw_transform/flood.py
- https://github.com/ActivityWatch/aw-webui/blob/main/src/util/classes.ts（defaultCategories）
- https://github.com/ActivityWatch/aw-webui/blob/main/src/stores/categories.ts

---

## Screenpipe

> **License 注意**：Screenpipe 是 **source-available 商业许可**（`LICENSE.md`：「Screenpipe Commercial License」，商业使用受 Evaluation period 限制），**非 OSS**。可读源码做参考，但不能照搬代码。代码只引用、不复用。

### 数据流总览
录屏/录音管线（OCR + 转录）→ SQLite（文本 + 元数据）+ 磁盘（媒体文件）→ REST API（`/search`、`/raw_sql`、`/activity-summary`）→ **LLM「pipe」**生成 digest。

### 1. `day-recap` 怎么实现——它不是代码，是 prompt + API 编排

`day-recap` 位于 `crates/screenpipe-core/assets/pipes/day-recap/pipe.md`——**单文件、frontmatter + Markdown 提示词**。Pipe 机制 = 「给 LLM 的可调度任务模板」，`schedule: manual` 表示手动触发。

它的「实现」就是这个 prompt（节选关键指令）：

```markdown
Analyze my screen and audio recordings from today (last 16 hours). Read the
screenpipe skill first. Use limit=10 per search, max 5 searches total.
Prefer /raw_sql with COUNT/GROUP BY for app usage. Use the API only — do not
write or run code.

Use this exact format:
## Summary  / ## Accomplishments / ## Key Moments / ## Unfinished Work / ## Patterns
Only report what you can verify from the data.
```

**它读什么 / 输出什么**：
- **读**：通过本地 REST API（`localhost:3030`）查询今天数据——先用 `/activity-summary` 拿应用时长（服务器端算好的），需要明细再用 `/raw_sql`（`SELECT app_name, COUNT(*) FROM frames GROUP BY app_name`）或 `/search?q=...`。还有一条「先读 `./memory.md`，跑完追加 1-3 条教训」的持续改进机制。
- **输出**：固定 5 段的 Markdown 回顾（Summary / Accomplishments / Key Moments / Unfinished Work / Patterns），结构化、带时间戳，只报数据可验证的内容。

**关键约束**（来自 `.claude/skills/screenpipe-api/SKILL.md`）：> 「用 `/activity-summary` 算时长，数字由服务端从帧时间戳算——**绝不从原始帧重算时长，也别让 LLM 加总分钟**（会漂移）。让模型标注活动，让这个端点拥有时长。」
—— 这句话是三层分离的铁证：**时长归服务端 session 层、语义归 LLM digest 层，各司其职**。

### 2. Raw 存什么

初始迁移（`crates/screenpipe-db/src/migrations/20240703111257_screenpipe.sql`）给出明确 schema：

```sql
-- 视频侧
CREATE TABLE video_chunks (id INTEGER PK, file_path TEXT NOT NULL);          -- 磁盘上的 mp4 分块
CREATE TABLE frames (id INTEGER PK, video_chunk_id INTEGER FK, offset_index INTEGER, timestamp TIMESTAMP);
CREATE TABLE ocr_text (frame_id INTEGER FK, text TEXT NOT NULL);             -- 每帧 OCR 出的文字

-- 音频侧
CREATE TABLE audio_chunks (id INTEGER PK, file_path TEXT NOT NULL);          -- 磁盘上的音频分块
CREATE TABLE audio_transcriptions (id INTEGER PK, audio_chunk_id INTEGER FK, offset_index INTEGER, timestamp TIMESTAMP, transcription TEXT);
```

**Raw 层 = 文本 + 指针**：OCR 文本、音频转录存在 SQLite；重媒体（视频/音频字节）以 `file_path` 指向磁盘文件。后续迁移还加了 `app_name`、`window_name`、`transcription_engine`，以及**部分中间聚合列**（`unique_text_lines_1hr`/`24hr`、`diff_vs_previous_frame_by_line`）——说明 Screenpipe 在 raw 表里也塞了一些「预聚合」列做去重/降本，但主体仍是原始文本。

### 3. 与 WakaTime / ActivityWatch 的三层差异

| 维度 | WakaTime / Wakapi | ActivityWatch | Screenpipe |
|---|---|---|---|
| **Raw 信号** | 离散事件（一次心跳 = 一次活动） | 离散事件（窗口/tab 切换） | 连续媒体流（视频帧 + 音频）→ 抽成 OCR/转录文本事件 |
| **Raw 体积** | 极小（一行/次活动） | 小（一行/窗口态） | 极大（每帧 KB 级 OCR；媒体文件另放磁盘） |
| **Session 层** | duration 表（服务端 15min 合并，落库） | 不落库，查询时 flood/categorize 生成 | `/activity-summary` 端点（服务端按帧时间戳算时长，未必落库） |
| **Digest 层** | stats/summaries（按天预计算表 + 202 协议） | webui 视图（query2 现算，无 digest 文本） | **LLM 生成的自然语言回顾**（pipe.md prompt 编排 API） |
| **分类** | 字段直接标在 heartbeat（project/language） | regex 规则查询时套用，永不落库 | LLM 在生成 digest 时隐式归类 |
| **许可** | 闭源 SaaS / Wakapi 是 AGPL/开源 | MPL/Apache 开源 | **source-available 商业许可** |

**最本质差异**：WakaTime 和 AW 的 digest 是「聚合统计」（数字、时长、百分比）；Screenpipe 的 digest 是「LLM 对原始文本的语义总结」。前者是确定性 SQL，后者是概率性生成——但**两者都遵守铁律 1（raw 不可变）和铁律 4（当天数据是实时态、历史才 finalize）**。`day-recap` 明确只回看「last 16 hours」、`schedule: manual`，正是因为没有「当天 finalize」一说。

**来源**：
- https://github.com/mediar-ai/screenpipe/blob/main/crates/screenpipe-core/assets/pipes/day-recap/pipe.md
- https://github.com/mediar-ai/screenpipe/blob/main/crates/screenpipe-db/src/migrations/20240703111257_screenpipe.sql
- https://github.com/mediar-ai/screenpipe/blob/main/crates/screenpipe-db/src/migrations/20240716120000_add_fields_to_ocr_text.sql
- https://github.com/mediar-ai/screenpipe/blob/main/.claude/skills/screenpipe-api/SKILL.md（`/activity-summary` / `/raw_sql` / `/search` 用法与时long 约束）
- https://github.com/mediar-ai/screenpipe/blob/main/LICENSE.md（Commercial License）

---

## 收敛：铁律 vs 设计选择

### 铁律（三家都遵守、autre 也应遵守）

| # | 铁律 | 三家证据 |
|---|---|---|
| 1 | **Raw 是不可变、追加写入的事件流；时间戳是主键；派生层只读 raw，不回写。** | WakaTime heartbeat 表去重 hash；AW event `$category` 只 in-place 标注、从不落库；Screenpipe OCR/转录表只追加 |
| 2 | **Session（duration）= 纯函数(raw, 阈值)，给定输入幂等。** | WakaTime 15min join；Wakapi `getLive()`；AW `heartbeat_reduce`/`flood` |
| 3 | **当天数据是「实时态」、历史是「finalize 态」，digest 必须区分两者。** | WakaTime `is_up_to_date`/HTTP 202；Wakapi 午夜 cron 只算到昨天；Screenpipe `day-recap` `schedule: manual`、只看 last 16h |
| 4 | **分类/映射规则与 raw 解耦存储，改规则即可回溯重算全部历史。** | AW regex 在 UI 配置、查询时套；WakaTime project/language 是 raw 上的标注但仍可被 alias 重新映射；Screenpipe 把归类留给 LLM digest 层 |
| 5 | **去重（heartbeat → 唯一事件）发生在入库前，用内容/时间窗口判定。** | WakaTime content hash uniqueIndex；AW pulsetime heartbeat_merge；Screenpipe 帧级 diff 列 |

### 设计选择（可争议、autre 需按自己场景定）

| 决策点 | WakaTime | ActivityWatch | Screenpipe | autre 倾向 |
|---|---|---|---|---|
| **间隙填充策略** | pad 到阈值（高估，补偿非打字） | flood 到中点（对半切） | 不填（交给 LLM 语义判断） | git 活动 → 借鉴 WakaTime「pad 到阈值」更合理（git commit 之间的「思考时间」应计入） |
| **Session 是否落库** | 落库（duration 表 + 12h 重算） | 不落库（查询时算） | 落 activity-summary 端点 | 单用户本地 SQLite → **先不落库、查询时算**（AW 路线），数据量大了再落 |
| **Digest 预计算** | 按天预计算 + 当天现算 | 完全查询时算 | LLM 按需生成 | 起步 **完全查询时算**；需 202 协议时再加 |
| **分类时机** | 标在 raw 上 | 查询时 regex | digest 时 LLM | git 场景 → **查询时映射**（repo=project、ext=language），规则文件化 |
| **阈值默认值** | 15min | pulsetime ~5–30s | 不适用 | git 活动节奏更慢 → **可考虑 30min–1h**（两次 commit 间隔常 >15min） |
| **存储引擎** | 服务端 DB | SQLite（每个 aw-server 一个） | SQLite + 磁盘媒体 | SQLite（与 autre 单机本地定位一致） |

---

## 对 autre 的建议（针对 #2 / #3 / #4）

### 给 #3 存储设计

1. **单库三表起步，对齐 WakaTime/AW 的最小可行 schema**：
   ```
   events(           -- raw 层，不可变追加
     id INTEGER PK,
     ts INTEGER NOT NULL,        -- epoch ms（学 Wakapi：SQLite 存 INTEGER 而非 TEXT）
     source TEXT NOT NULL,       -- "git"（预留多源）
     kind TEXT NOT NULL,         -- "commit"|"edit"|"focus"（预留）
     entity TEXT,                -- 文件路径
     project TEXT,               -- 仓库名（git adapter 填）
     language TEXT,              -- 扩展名映射（查询时或入库时填，见下）
     branch TEXT,
     author TEXT,
     raw_json TEXT               -- 原始 git payload，永不丢信息
   )
   ```
   `ts + source + entity` 上建索引。去重用 `(source, entity, ts, kind)` 唯一约束或内容 hash（学 WakaTime）。**不预设 digest 表**——先用视图/查询算，确认痛了再加。

2. **git 适配器写入 = 纯事件追加**。`autre track` / `autre backfill` 把 `git log`/`git diff --name-only` 的每个 (commit, file) 组合转成一行 event，不在此层做 session 合并。raw 只认事实。

3. **SQLite 路线确认无误**：AW（本地单用户）和 Screenpipe（重数据量）都用 SQLite 并扛得住；autre 数据量小一个量级，SQLite 完全够。注意用 `WAL` 模式 + epoch ms 时间列（Wakapi 经验）。

### 给 #4 digest 生成

4. **第一步：纯查询时算，不落 digest 表**（学 ActivityWatch）。digest = SQL/Go 函数从 events 现算 session 再聚合。理由：autre 是本地单用户，查询成本可接受；规则（哪些 repo 算"工作"、padding 阈值）肯定会反复改，查询时算免去迁移。

5. **Session 合并直接抄 Wakapi `getLive()` 的最小算法**（见 WakaTime 段代码）：按时间排序、`dur < timeout` 并入当前段、否则开新段；阈值**默认值建议 30min**（git commit 间隔远大于按键间隔，15min 太紧会把一次工作切成多段），可配。

6. **间隙填充策略显式选一种并写 ADR**。建议：对 git 源用 **WakaTime 式「pad 到阈值」**（commit A 到 B 之间间隔 20min < 30min 阈值 → 整段计入），理由是 git 活动之间的时间通常是真在工作（读代码、调试），应计入。这条要写进文档，不能含糊。

7. **引入「当天 vs 历史」二态**。即使不预计算，也要在 digest 接口语义上区分「today（可能还在涨）」与「past days（finalize）」。今天的数据永远标 `is_up_to_date=false` 语义；过午夜即可视为不可变。这样未来若要加预计算或 LLM recap（学 Screenpipe `day-recap`），协议已经就位。

8. **未来若加 LLM recap**（如 `autre recap`），抄 Screenpipe 的分工铁律：**时长归确定性 session 层、语义归 LLM**。prompt 里硬约束「只报数据可验证的内容」「用预聚合的时长端点、不要让模型加总原始事件」。另存 `memory.md` 做跨次改进——这是 Screenpipe 值得借鉴的产品模式（不是三层结构，但是 digest 层的好实践）。

### 给 #2 git 适配器

9. **git adapter = 把 git 事实翻译成 raw event 的薄层**，职责单一：`git log --numstat --format=...` → events 行。不做合并、不做分类。

10. **派生字段（project/language/branch）在 adapter 里填**，但 raw 表保留 `raw_json` 以便规则变了能重映射（对齐铁律 4：分类与 raw 解耦）。`project = repo 名`、`language = 文件扩展名 → 语言映射表`（映射表存配置文件，不写死代码）。

11. **去重靠 git 自己的幂等性**：`git log` 对同一 commit 多次跑结果一致，所以 `(source='git', entity=file_path, ts=commit_time, kind='commit', author)` 唯一约束即可天然防重——backfill 多次跑不会重复入库。

12. **不要碰 Screenpipe 的代码**（source-available 商业许可），只借鉴架构思想。

---

## 附：调研方法与局限

- WakaTime 服务端闭源，核心算法以官方文档 + 开源兼容服务端 **Wakapi**（`github.com/muety/wakapi`，Go）源码为实证。Wakapi 的 15min 合并、`is_up_to_date`/预计算时机与 WakaTime 文档完全对应，可信度高。
- ActivityWatch 以 `aw-core`（Python，`aw_transform` 模块）+ `aw-webui`（`stores/categories.ts`、`util/classes.ts`）+ 官方文档为证。
- Screenpipe 以 `screenpipe-db` 迁移 SQL + `day-recap/pipe.md` + `.claude/skills/screenpipe-api/SKILL.md` 为证。`/activity-summary` 端点的服务端实现未逐行读，但 skill 文档的约束（「数字服务端算、别让模型加总」）已足够支撑结论。
- 所有结论均标注了来源 URL，可逐条核对。
