# 标签改存规范名（变更计划，待 review）

2026-12-12 起草，问题记录在 zeroAlcBeer/tracker#21。本文是变更计划，还没有动代码。

## 谁受影响、解决什么

- **使用者**：唯一的使用者是站长本人，日常在前端按标签浏览、搜索、看推荐。
- **现在的问题**：`eh_galleries.tags` 存的是详情页上给人看的显示文字。有别名的标签存成了 `2t | navier haruka 2t` 这样的字符串，而不是标签本身。结果：
  1. 增量抓取把这些画廊判成「标签变了」，每扫到一次就重新抓一次详情，永远停不下来。一个本来不需要的详情请求，会让封禁更容易触发。
  2. 按标签搜索、`TAG_BLACKLIST`、标签翻译、推荐用的词表，都按「命名空间 + 标签名」来匹配，碰到这种字符串就失效：搜不到、挡不住、翻译不出来、被当成另一个词。
- **涉及规模**：全库 219,722 个画廊里有 37,827 个（17%）带这种字符串，涉及 1,603 个不同的标签。
- **改完的效果**：
  - 增量抓取不再白刷。按最新 1000 个画廊估算，每轮少约 90 次详情请求；
  - 上面四个用到标签的功能，对这 17% 的画廊恢复正常；
  - 显示文字另外保留，不丢信息。

## 定义

以画廊 4391150 为例。列表页：

```html
<div class="gt" title="artist:2t">2t</div>
```

详情页：

```html
<div class="gt" id="td_artist:2t">
  <a id="ta_artist:2t" onclick="return toggle_tagmenu(283924,'artist:2t',this)">2t | navier haruka 2t</a>
</div>
```

| 名称 | 例子 | 定义 |
|---|---|---|
| 规范名 | `artist:2t` | E-H 内部标识一个标签的写法，格式是「命名空间:标签名」。列表的 `title`、详情的 `id` 和 `onclick` 都用它，两边一致 |
| 标签名 | `2t` | 规范名去掉命名空间之后的部分，也就是 `tags` 里每个元素应该存的值 |
| 显示文字 | `2t \| navier haruka 2t` | 详情页链接上给人看的文字。有别名或附带说明时，就是「标签名 \| 别名或说明」；没有的时候，就等于标签名 |

「 | 」后面不一定是别名，也可能是一句说明，例如 `japanese | definition revised please read the wiki`。

## 现状

### 写入

`parser.ParseDetail` 遍历 `#taglist` 的每一行：命名空间取第一个 `td` 的文字，去掉末尾的冒号，取不到就记为 `misc`；标签取 `div a` 的文字，也就是显示文字。写入 `tags` 的结构是 `{"命名空间": ["显示文字", …]}`。incremental、full、favorites、refresh_detail 四个任务都走这条路径。

### 比较

`task.shouldRefreshFromList` 取列表上所有 class 以 `gt` 开头的元素的**文字**（不带命名空间），转成小写；只要有一个在 `tags` 拍平后的集合里找不到，就去抓详情。

### 使用 `tags` 的地方

| 位置 | 用法 | 碰到显示文字时 |
|---|---|---|
| `api/routers/galleries.py` 标签搜索 | `g.tags @> {"artist":["2t"]}` | 带别名的画廊搜不到 |
| 同上，`TAG_BLACKLIST` | 同样的包含查询 | 带别名的标签挡不住 |
| `frontend` 的 `useTagTranslation` | 按 `tags[命名空间][标签名]` 查翻译 | 查不到 |
| `scraper-go/db/embeddings.go` 的词表 | 按 `(命名空间, 值)` 统计词频 | 显示文字被当成一个单独的词 |

### 数据（2026-12-12）

| 命名空间 | 带「 \| 」的标签数 | 被画廊用到的次数 |
|---|---|---|
| parody | 392 | 14,084 |
| artist | 682 | 11,978 |
| character | 326 | 8,457 |
| language | 1 | 4,497 |
| cosplayer | 113 | 3,323 |
| group | 89 | 1,128 |

72 小时里被刷新 3 次以上的 1,168 个画廊中，有 1,023 个（88%）带这种字符串。

## 方案

### 1. 数据模型

- `tags` 结构不变，仍是 `{"命名空间": ["标签名", …]}`，但值改存**标签名**，即规范名去掉命名空间后的部分。上面四个使用的地方不用改代码，数据改对了就自动恢复。
- 新增一列 `tag_display jsonb NOT NULL DEFAULT '{}'`，结构是 `{"命名空间:标签名": "显示文字"}`，**只记显示文字和标签名不一样的标签**。例：`{"artist:2t": "2t | navier haruka 2t"}`。
- 这次不改 api 的返回和前端显示。前端要显示别名，以后再用 `tag_display`。

### 2. parser

- **详情页**：规范名优先从 `onclick` 的第二个参数取（`'artist:2t'`，原样保留空格）；取不到就从 `div` 的 `id` 取（去掉 `td_`，`_` 换回空格）；两个都取不到，才退回原来的「行标题 + 显示文字」。显示文字仍然取 `a` 的文字，和标签名不一样时写入 `tag_display`。
- **列表页**：`VisibleTags` 改为取 `title` 属性，得到 `命名空间:标签名`；没有 `title` 时退回原来的文字。
- `GalleryDetail` 增加 `TagDisplay map[string]string`，`BuildUpsertRow` 和 `UpsertGalleriesBulk` 把它写进 `tag_display`。

### 3. 刷新判断

`shouldRefreshFromList` 改为比较 `命名空间:标签名` 的集合。列表上某个标签不带命名空间时（退回文字的情况），只比标签名，保留现在的行为。评分比较不变。

### 4. 回填已有数据（migration 019）

纯 SQL，不请求网站，scraper 启动时执行：

1. 新增 `tag_display` 列。
2. 对每个 `tags` 里含「 | 」的画廊：每个值按第一个「 | 」拆开，前半段写回 `tags`（同一命名空间内去重），原字符串写进 `tag_display["命名空间:前半段"]`。
3. 清空 `tag_vocabulary`。embeddings worker 启动时发现词表为空，会按现有逻辑自动重建词表、清空并重算所有 embedding、重建 user_profile。

**规则需要验证**：「 | 前半段 = 标签名」目前只对 `artist:2t` 核对过。执行 migration 之前，各命名空间（parody、character、cosplayer、group、language）至少再各挑几个，对照详情页的 `id` 或 `onclick` 确认；如有例外，回填规则就改为跳过例外，留给之后的刷新来修正。

### 5. 上线顺序

1. 合并后只部署 scraper：migration 跟着 scraper 启动执行，新的 parser 同时生效。api 和前端不改。
2. 检查回填结果：含「 | 」的 `tags` 值剩 0 个，`tag_display` 里有对应的条目，`tag_vocabulary` 已重建。
3. 观察一轮增量抓取：别名画廊不再触发刷新。

### 6. 回滚

`tag_display` 里保留了原来的显示文字，可以把 `tags` 还原：对 `tag_display` 里每个键，把 `tags` 里对应的标签名换回显示文字。回滚 SQL 和 migration 放在同一个 PR 里，但不自动执行。旧版本的 scraper 会忽略 `tag_display` 这一列。

## 测试

- **parser**：照实测的真实结构写样例 HTML，不放真实标题。
  - 列表：扩展模式的 `table.glte`，`.gt` / `.gtl` 带 `title`；
  - 详情：`div id="td_…"`、带 `onclick` 的 `a`、带别名的标签、带说明的标签；
  - 断言：`tags` 存标签名，`tag_display` 只记显示文字不同的那些。
- **`shouldRefreshFromList`**（表驱动）：
  - 带别名的标签不触发刷新；
  - 新增一个标签会触发刷新；
  - 同名但命名空间不同的标签能区分；
  - 列表没有 `title` 时退回按文字比较；
  - 评分差在 0.5 以内不触发。
- **migration**：在一次性的 Postgres 里放入构造的数据，跑回填，断言 `tags`、`tag_display` 和去重结果。

## 待确认

1. `tag_display` 的键用 `命名空间:标签名`，值存完整的显示文字。这样定行不行？
2. 执行回填前，按第 4 节抽样核对规则，需不需要？
3. misc 命名空间：详情页行标题为空时记为 `misc`。列表上这类标签的 `title` 是 `misc:…` 还是不带命名空间，还没核对过。
4. 标签名里有引号、括号这类特殊字符时，`onclick` 里是怎么转义的，还没核对过。

## 不做

- 前端显示别名。
- 剩下 12% 反复刷新的另外原因，另行调查。
- 评分比较的逻辑。
