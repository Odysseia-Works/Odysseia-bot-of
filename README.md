# odysseia-bot

一个面向大型中文 Discord 社区的管理 bot（Go）。由人发起、会动到别人的管理操作都集中在这里：处罚、职务组、帖子和频道管理，加上自动归档、回到顶部这些日常工具。

## 设计要点

- **权限只写在配置文件里。** 谁能做什么、上限多少、只能在哪些频道用、任职规则（不能兼任、前置组），都在 `config.yaml`。配置文件放在服务器上，改动走 git 记录。
- **每个写操作都走同一条流程**（`internal/core/flow.go`）：
  提出 → 查权限 → 确认卡（只有发起人能点）→ 需要时第二人批准（批准人不能是发起人）→ 点按钮那一刻再查一次权限 → 执行 → 写日志、公示、私信本人。
- **身份一律实时查。** 发起人、对象、批准人的身份组都从 Discord 事件或实时接口拿，不用缓存，刚卸任的人马上失效。
- **对人动手要比对方排位高**（`ranks`）；职务组只能发比自己低的组。
- **同一张卡只会执行一次**（数据库里状态只能从 pending 变一次）。
- **操作日志只能追加**：SQLite 触发器禁止修改和删除 `oplog`。
- **紧急开关**：`/bot 暂停` 后，除超管外所有写操作都拒绝。
- **身份组申请**：`/领取面板` 发「申请身份组」按钮，成员在私密下拉里选组。配置 `role_apply` 里的组要填理由或投票审核（够票自动发组，反对够了拒绝，到期过期，结果私信本人），没配的组直接领取；发组仍走能力表 `role_claim`。
- **处罚面板**：`/处罚`、右键用户「处罚」、右键消息「处罚这条消息的作者」打开同一个私密面板。「种类」下拉只列出自己有能力的项：禁言、警告、解除禁言、踢出、申请封禁、封禁、解封，查记录（每条可以撤销），四字处罚/四字恢复，以及在帖子里打开时的帖内禁言/解除帖内禁言。帖主用右键「子区禁言/解除」。
- **前置组**（`offices.prerequisites`）：比如深渊之钥、老八要先有已验证。成员更新、成员加入时发现前置组没了就自动收回（私信、按规则公示、写日志）。
  早就缺前置组的老持有者靠定时补扫 `offices.prerequisite_sweep`：分页列全服成员、只在内存里判断。先用 `dry_run: true`（默认）上线，
  看日志频道里「前置组补扫（演练）」的人数；没问题再改 `dry_run: false` 重启，下次补扫才真的收回（`quiet` 默认不私信、不公示，只发一条汇总）。说明见 `config/config.example.yaml`。
- **分管轮替**（模块 `rotation`，默认不跑）：`/分管轮替` 给每个被轮替的身份组配人数上限、每月问询时间、通知和招募频道；
  到点在频道里公开发留任问询并 @here，截止后自动卸任选择离任和没回答的人（写日志、公示、私信本人），有空位就公开招募，
  申请人在确认卡上二次确认、确认时实时复查资格和名额，招满关闭按钮。`/呼唤蛙人` 让有 `frog_call` 的人代为 @ 蛙人组（每人冷却默认 60 秒，化粪池禁用）。
  现任名单只记被轮替的组（成员更新事件实时维护，每天全服核对一次）。说明见 `config/config.example.yaml` 的 `role_rotation`。
- 42 万成员不进内存：不缓存成员，需要时实时查（补扫列成员时一页一页处理，不留成员列表）。
- **募选**（`election`）：`/募选管理` 发起 → 候选池成员点按钮自荐 → 公示期（可打回、恢复）→ 大众投票 + 管理内部投票（多选、可改票）→
  按权重合并（默认大众 0.7 : 管理 0.3）排名，到点自动推进；平票或开了二次确认时先发待确认卡，公示时在结果下开子区公布实名得票明细。
  频道、投票资格等在 `/募选管理 配置` 里设（存数据库），候选池 API 的 Token 只从环境变量 `ELECTION_APPROVED_API_TOKEN` 读；`/募选测试` 只在 `election.test_mode` 时注册。

## 架构

```
cmd/odysseia-bot        入口：读配置 → 选模块 → 打开 SQLite → 拿模块锁 → 连网关
internal/bot            网关接入、注册斜杠指令、分发交互、心跳；把各模块的管理指令收进 /管理
internal/core           模块接口和统一的操作流程：确认卡、审批、公示、私信、只追加日志、过期处理
internal/policy         权限判断（纯函数）：grants、ranks、频道限制、任职规则
internal/config         读 YAML、身份组/频道名字换 ID、-check 校验
internal/store          SQLite：待确认操作、处罚记录、身份组申请和投票、只追加的 oplog
internal/cmdperm        用一次服务器管理员 OAuth 授权，按能力表设置每条指令的可见范围
internal/modules/*      各功能模块，见下表
```

调用方向：模块 → core（`rt.Propose`、公示、回复）→ policy（只依赖 config）→ store。模块不自己判断权限。

| 模块 | 做什么 |
| --- | --- |
| system | `/bot 暂停/恢复/状态`，总是启用 |
| punish | 处罚面板（禁言、警告、踢、封、解封、申请封禁、批量封）、查记录、撤销、改理由 |
| roles | 职务组增减、领取面板、身份组申请和投票审核、任期、前置组补扫 |
| threads | 删消息、冲水、标注、帖子管理、帖主自助 |
| manage | 关门/开门、锁帖、批量操作、频道权限、荣誉组 |
| midtier | 中层（例如风纪委员）的处罚面板和锁帖 |
| fourword | 服务器标签处罚和恢复（从处罚面板进入） |
| voting、botmsg、backtop、autodelete、stats | 投票、以 bot 名义发消息、回到顶部、频道自动删消息、消息统计 |
| invite | 分服受控邀请 |
| creator | 创作者审核 |
| selfmod | 社区投票删消息/禁言（搬石公投） |
| rotation | 分管轮替、呼叫值班组（呼唤蛙人） |
| election | 募选：自荐、公示、大众和管理双轨投票 |
| contest | 赛事：办赛申请、投稿、展示、书单 |
| archive、threadclean | 论坛自动归档、子区满员自动清理（通常由单独的「归档」实例跑） |
| verify | 答题验证 |
| forumtitle、titleguard | 论坛标题导出、标题规范（可接 OpenAI 兼容模型，默认关闭、默认演练） |

`tools/tpbimport-*` 和模块里的 `tpbimport.go` 用来从 The Parliament Bot 的数据迁移过来。

## 目录

| 位置 | 内容 |
| --- | --- |
| `cmd/odysseia-bot` | 入口 |
| `internal/config` | 读配置、名字换 ID、检查错误 |
| `internal/policy` | 权限检查（纯函数，有完整单元测试） |
| `internal/core` | 操作流程、确认卡、审批、公示、日志 |
| `internal/store` | SQLite：操作、处罚记录、身份组申请和投票、只追加日志 |
| `internal/modules/*` | 各功能模块 |
| `config/config.example.yaml`、`config/archive.example.yaml` | 配置示例（ID 都是占位，用前换成自己服务器的；`make check` 会检查） |
| `deploy/` | systemd 服务、更新脚本、定时备份、告警。安装和首次迁移见 [deploy/README.md](deploy/README.md) |
| `tools/` | 从 The Parliament Bot 迁移数据的离线导入工具 |

## 本地开发

```bash
make test     # vet + 单元测试
make check    # 检查示例配置
make linux    # 编译 Linux 版到 dist/
```

运行需要 `DISCORD_TOKEN`（systemd 下从 `LoadCredential` 的 `discord_token` 读，没有才读环境变量；读完从环境里清掉），可选 `BOT_CONFIG`、`BOT_DB`、`LOG_LEVEL=debug`、
`HEARTBEAT_URL`（外部心跳，网关连着时每 5 分钟 GET 一次）。`odysseia-bot -version` 打印编译时的提交号和 Go 版本。

CI（`.github/workflows/ci.yml`）每次推送和 PR 都跑 `go vet`、`go test`、`govulncheck` 和示例配置检查。

## 加一个新功能

1. 在 `internal/config/actions.go` 加动作名。
2. 在 `internal/modules/<名字>/` 写模块：实现 `core.Module`，在 `init()` 里 `core.Register(动作名, handler)`。
3. 命令里组好 `core.Action` 交给 `rt.Propose`。不要在模块里自己判断权限。
4. 在 `internal/modules/modules.go` 加一行，在配置的 `grants` 里给需要的身份组开权限。

## Discord 后台要开的

- Privileged Gateway Intents：**Server Members Intent**（自动收回职务组要用）。不需要 Message Content。
- bot 身份组放在所有职务组之上、管理组之下；权限只给：管理身份组、超时成员、封禁成员、踢出成员、管理消息、管理帖子、管理频道。**不要给管理员。**

## 协议

PolyForm Noncommercial License 1.0.0（见 [LICENSE](LICENSE) 和 [NOTICE](NOTICE)）：可以查看、修改、自己部署，不能用于商业目的。
参与贡献见 [CONTRIBUTING.md](CONTRIBUTING.md)。
