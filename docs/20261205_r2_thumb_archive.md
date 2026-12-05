# R2 缩略图归档（已下线）

2026-12-05 下线。最后一个包含这条管线的 commit 是 `609309b`，代码和配置都从那之后删掉了，要恢复就从这个 commit 找回来。

bucket `eh-stash-thumbs` 保留，作为冻结的快照（218,673 个对象，5.33 GB，key 是 gid，在 R2 免费额度内）。之后不会再写入新封面。写入用的 API token 已经吊销，要读取的话得重新建一个只读 token。

## 原来的管线

前端从来不读 R2：封面一直是把 `eh_galleries.thumb` 里的 `s.exhentai.org` 地址改写成 `ehgt.org` 直接热链（`frontend/src/shared/gallery.js` 的 `getThumbUrl`）。R2 只是一份「抓到过的每张封面」的存档。

1. **入队**：`db.UpsertGalleriesBulk` 在写入图库的同一个事务里，把每个带封面的 gid 写进 `thumb_queue (gid, thumb_url, status, retry_count, next_retry_at)`。封面地址变了、或者之前失败过，就重置成 `pending`。
2. **下载**：scraper 里的 thumb worker（`worker/thumb.go`，`THUMB_WORKERS` 个 goroutine）用 `FOR UPDATE SKIP LOCKED` 领取一条，经过独立的限速器（`THUMB_RATE_INTERVAL` 秒一次）用 `client.FetchThumb` 下载。下载走普通 TLS 的 keep-alive 客户端，显式带上 EH 的 cookie，因为 `s.exhentai.org` 不带 cookie 会返回 403。
3. **上传**：`thumbstore.R2.Put` 用 S3 API 写进 bucket `eh-stash-thumbs`，key 是 gid，`Content-Type` 按内容嗅探。上传成功才标 `done`。
4. **失败**：404 直接标 `failed`；其他错误按指数退避重试（2、4、8 分钟封顶），最多 10 次。scraper 启动时把残留的 `processing` 重置回 `pending`。
5. **开关**：四个 `R2_*` 环境变量都配了才启动 thumb worker；本地开发不配，队列就一直停在 `pending`。

## 为什么下线

调查记录在 tracker#1（2026-12-05）：

- **它要防的情况没有出现**：从 DB 随机抽样，按前端的方式请求 ehgt.org，已删除（`is_active = false`）、expunged、正常图库各 100 个，全部能拿到封面；另外下载了 30 张已删除图库的封面，30 个 hash 各不相同，不是统一的占位图。局限：DB 里没有删除时间，回答不了「删除很久以后」的情况。
- **存档取不回来**：代码里对 R2 只有 `Put`，没有任何读取路径。
- **维护代价**：每天要用 EH 账号下载约 250 张封面；还要维护 R2 凭据、`thumbstore`、CI 里的 R2 集成测试，以及 aws-sdk 依赖。
- **规模**：下线时 bucket 里有 218,673 个对象，共 5.33 GB；`thumb_queue` 没有积压（pending 0，failed 20）。

## 如果 ehgt.org 以后拿不到封面

只把这条管线从 `609309b` 恢复回来是不够的，原来就缺一条读取路径。还要做两件事：

- 让前端在 ehgt.org 拿不到时回退到别的来源，比如 api 代理一份 R2 的对象，或者给 bucket 开公开访问
- 新的存储要能按 gid 取回封面（原来的 key 就是 gid）
