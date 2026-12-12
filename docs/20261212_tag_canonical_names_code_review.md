# 标签规范名实现：Code Review

PR #12 · `284a770` · [变更计划](20261212_tag_canonical_names.md) · [前两轮方案评审](20261212_tag_canonical_names_review.md)

**结论：建议修改后合并。** 慢查询的修复通过本地规模验证。合并前优先处理两类会中断迁移的问题：`tags` 为 JSON `null`，以及同一画廊同时含冲突和非冲突别名。另有三个问题影响批量计算、再次上线和抓取失败统计。

本次审查的是实现，不重复方案评审。新版已在写回向量前按 GID 顺序锁定画廊、核对标签快照，并在同一事务内为实际写入的画廊计算评分。重建标记可跨重启保留，回滚也不再依赖新版 worker。

## 慢查询：修复通过

据提交方逐句计时，前两次迁移各卡约 15 分钟，主因是检查受影响画廊是否含非数组标签值。原计划对约 26 万行 `eh_galleries` 和 52 万行 `tc_vals` 做 `Nested Loop Semi Join`。实际没有满足异常条件的行，无法提前退出，最坏约 1,352 亿次比较。重建 `tags` 的关联子查询也值得改，但不是这次卡住的主因。

[019 的修复](../migrations/019_tag_canonical_names.sql#L56) 先提取去重后的 `tc_gids` 并加主键，再按 GID 连接画廊做检查；四张临时表建好后都显式执行 `ANALYZE`。后续按集合聚合重建 `tags`，不再逐个画廊扫描标签表。

在独立的 PostgreSQL 16 + pgvector 容器中生成 26 万个画廊，其中 4 万个受影响，每个 13 个标签，共 52 万条受影响标签值。结果如下：

| 测量项 | 本地结果 |
|---|---:|
| 非数组检查，`EXPLAIN (ANALYZE, TIMING OFF)` | 9.064 ms |
| `tag_canonical_apply('perf')`，改写 40,000 行 | 1.780 s |

检查语句实际使用 `Merge Join` 连接画廊和 `tc_gids`，外层 `Nested Loop` 用于展开 JSON，不再反复扫描整张 `tc_vals`。建议将 SQL 注释中的“使用 hash join”改为“提供临时表基数统计，避免反复扫描大表”。验收看实际扫描量，不要求固定连接算法。

合成数据的重复率高，`Memoize` 命中 39,999 次；以上耗时不能外推到生产库。回填计时不含推荐数据重置、向量重建或整次部署，未在本地重跑旧版慢查询。

## P1：可能中断迁移

### 1. 缺失标签容器会覆盖旧标签，JSON `null` 会使回填失败

位置：[详情解析](../scraper-go/parser/parser.go#L525) · [写入标记](../scraper-go/task/common.go#L180) · [序列化](../scraper-go/db/db.go#L241) · [迁移展开标签](../migrations/019_tag_canonical_names.sql#L61)

详情页没有 `#taglist` 时，解析器不调用 `parseDetailTags`，`Tags` 保持 nil，`Unresolved` 仍为 0。于是 `KeepTags=false`，写入时 nil map 被编码成 JSON `null`，已有标签和显示文字都会被覆盖。迁移和[词表重建](../scraper-go/db/embeddings.go#L221) 都会对 `tags` 调用 `jsonb_each`。

**已复现数据库错误**：给一行写入 `'null'::jsonb` 后执行 `tag_canonical_apply`，得到 `cannot call jsonb_each on a non-object`。页面到写库的路径为静态检查，未确认生产库存在此类行。

**建议与验收**：区分“容器缺失，无法判断”和“确认没有标签”。前者保留已有两列，首次抓取按失败处理；后者写 `{}`。迁移前单独统计 SQL NULL、JSON `null` 和其他非对象值，明确修复或拒绝策略。分别覆盖已有画廊缺失容器、合法空标签、存量 JSON `null` 三种情况。

### 2. 按键登记冲突、按画廊跳过，导致最终校验失败

位置：[登记冲突并删除待处理行](../migrations/019_tag_canonical_names.sql#L90) · [逐值校验](../migrations/019_tag_canonical_names.sql#L158)

**已复现**：同一画廊包含以下标签：

```json
{"artist": ["abc | alias1", "abc | alias2", "xyz | alias3"]}
```

只有 `abc` 的两个值被登记到例外表，但 `DELETE FROM tc_vals` 跳过整个 GID。`xyz | alias3` 留在原行且没有例外记录，最终校验报错 `1 " | " values left that are not recorded exceptions`，整个事务回滚。现有测试的冲突画廊只有冲突键，未覆盖这个组合。

**建议与验收**：保留整行跳过和逐值校验。先找出冲突 GID，再登记这些画廊里所有未改写的带别名值，区分直接冲突和因同一画廊冲突而跳过。以上样例应保持原行不变、登记三个值，其他正常画廊仍能完成回填。

## P2：恢复、任务统计与批处理

### 3. 回滚期间别名消失，再次上线仍保留旧显示文字

位置：[rollback.sql](../scripts/tag_canonical/rollback.sql#L25) · [forward.sql](../scripts/tag_canonical/forward.sql#L16)

**已复现**：先迁移 `x | X`，再执行回滚。模拟旧版重新抓取，将标签改为 `x`，不更新 `tag_display`，然后执行 `forward.sql`。实际仍有 `{"a:x":"x | X"}`，预期为 `{}`。此行已不含分隔符，回填不会选中；清理脚本只检查键是否存在，而 `a:x` 依然存在。

**建议与验收**：可靠记录回滚期间由旧版重写的行，再次上线时从这些行的最新显示文字完整生成映射，不沿用旧值。补测别名消失、别名变化和未重新抓取三种情况，确认不会误删未改动行的有效映射。

### 4. 新画廊跳过入库后仍计为成功，评论仍会写入

位置：[批量写入](../scraper-go/db/db.go#L125) · [incremental](../scraper-go/task/incremental.go#L355) · [full](../scraper-go/task/full.go#L188) · [favorites](../scraper-go/task/favorites.go#L137)

**静态检查**：`UpsertGalleriesBulk` 跳过标签无法解析的新画廊并返回实际写入数，但调用方丢弃返回值，按输入长度记录成功，且继续提交原始评论批次。若跳过的画廊有评论，会触及[画廊外键](../migrations/007_gallery_comments.sql#L13)。全量任务还会推进游标，不能假定下一页会重试该画廊。

**建议与验收**：返回实际写入数和跳过的 GID，按结果统计失败、过滤评论、安排重试。用一个正常画廊和一个带评论但解析失败的新画廊组成同一批，验证只计一次成功、不写孤立评论、失败项可重试。

### 5. SQL NULL 快照转为空字符串，可能阻塞整批向量写回

位置：[可空的 `tags` 列](../migrations/001_core_schema.sql#L20) · [读取快照](../scraper-go/db/embeddings.go#L376) · [写回比较](../scraper-go/db/embeddings.go#L437)

**静态检查，未通过 Go 集成测试复现**。这与第 1 条的 JSON `null` 不同：SQL NULL 扫入 `[]byte` 后，`string(tagsJSON)` 得到空字符串，传给 `v.tags::jsonb` 时不是合法 JSON。一条此类记录就可能导致事务回滚，下一轮再次选中同一批。

**建议与验收**：用可空快照保留 SQL NULL，或在读取和条件写回两侧统一空值语义。混合一条 SQL NULL 和一条正常记录跑完整批处理，确认不会阻塞正常记录，并保留并发修改标签时跳过旧向量的保护。

## 验证范围

在 `scraper-go/` 下将 `TEST_DATABASE_URL` 指向一次性 pgvector 实例，执行：

```sh
go test -count=1 -v -tags integration ./db ./worker ./parser ./task
```

四个包均通过，未报告跳过；其中包括 6 个 `TestTagCanonical*` 和 4 个 `TestEnsureRebuilt*` 数据库测试。第 1–3 条的数据库复现是额外手工实验，尚未加入自动化测试。未运行其他 Go 包，未访问生产数据库。测试容器已删除。
