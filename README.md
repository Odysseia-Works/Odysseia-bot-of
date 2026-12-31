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
- **处罚面板**：右键用户「处罚」、右键消息「处罚这条消息的作者」、`/管理 处罚`、`/中层 处罚` 直接弹出同一个表单，管理组和中层（中层可用名单里的组）共用。表单最多 5 项：
  - **违规类型**（可不选，默认空白）：配置 `punish.presets` 里的条目，可按身份组限定谁看得到；选了以后，下面留空的格子提交时按预设补上，填了的以填的为准，确认卡上看得到，点「改」可以再改。aff（按以前的 aff 次数自动定罚）和四字（换处罚身份组）也是违规类型。
  - **处罚种类**：禁言 + 警告期、单纯警告期；管理组还有封禁、封禁（不公示）、封禁并删 1 天 / 7 天消息（删消息要不要别的管理同意看 `approval.escalate`）；能力表给了 `kick` 的还有踢出、踢出并删最近 1 天 / 7 天消息（不封禁，处理被盗的号用；删消息是先封禁再马上解封，同样看 `approval.escalate`）。中层的时长受 `/管理 中层配置` 的上限管。
  - **禁言时长**、**警告期**、**理由**（手填，必填；选了违规类型、理由留空时用类型名称）。公示、私信、处罚记录写的就是这个理由。
- **处罚记录上的操作**：处罚留痕区每条记录下面有「改理由」「撤销」，禁言、警告记录还有「改时长」（填错时间时改，从处罚时间算起，马上生效；也可以用 `/管理 改时长`、`/中层 改时长`），禁言、封禁记录还有「提前解除」「解封」（提前解除只是提前放出来，记录照旧有效；撤销＝记录作废）。`/查记录` 查人、看编号时也能做这些，查人时还有「四字恢复」「补记 1 次 aff」。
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
| punish | 处罚面板（禁言、警告期、封禁，违规类型）、批量封、查记录、撤销、改理由、改时长、提前解除、解封；`/解封 用户 理由`（单独的解封指令，不用先查记录，别的 bot 封的也能解，能力表 `unban`，和 `/查记录` 的「按 ID 解封」同一个流程）；配了多个服务器且 `sync.timeout` 打开时，手动或别的 bot 做的禁言、改时长、解除也会同步到其他服务器（要「查看审核日志」权限，不含 AutoMod） |
| roles | 职务组增减、领取面板、身份组申请和投票审核、任期、前置组补扫 |
| threads | 删消息、冲水、标注、帖子管理、`/嵌入恢复`（恢复被点 × 隐藏的链接预览、图片嵌入；管理组任何消息，帖主限自己帖子的首楼） |
| manage | 关门/开门、锁帖、批量操作、频道权限、荣誉组、禁止某人领取荣誉组（`/管理 身份组 禁止领取`，能解除）、论坛换标签（`/管理 论坛换标签`：把论坛里所有带旧标签的帖子换成新标签，已归档的也换） |
| midtier | `/中层`（打开同一个处罚面板、改理由、改时长、锁帖）和 `/中层配置` |
| fourword | 服务器标签处罚（处罚面板的违规类型「四字」）和恢复（`/查记录` 的按钮；到期后在审批频道提醒管理，确认标签改了再点「恢复」） |
| voting、botmsg、backtop、autodelete、stats | 投票、以 bot 名义发消息（改 bot 发过的消息：`/管理 机器人消息 编辑`，或右键消息「编辑机器人消息」）、回到顶部、频道自动删消息、消息统计 |
| invite | 分服受控邀请 |
| invitelog | 进服、退服播报：谁邀请的、用的哪个邀请链接（或服务器专属链接）、邀请人累计邀请人数、第几次加入、这次待了多久（默认不跑，见示例配置的 `invite_log`） |
| creator | 创作者审核 |
| summary | `/总结`：频道/帖子 AI 总结、总结预设、讨论预设；`/总结 接口` 让授权身份组在 DC 里填全服共用的 OpenAI 兼容接口，`/总结 我的接口` 让每个人填只给自己用的（按 DC 用户 ID 记，密钥加密存库） |
| selfmod | 社区投票删消息/禁言（搬石公投） |
| rotation | 分管轮替、呼叫值班组（呼唤蛙人） |
| election | 募选：自荐、公示、大众和管理双轨投票 |
| contest | 赛事：办赛申请、投稿、展示、书单 |
| archive | 论坛自动归档（通常由单独的「归档」实例跑） |
| rolesync | 主服和分服的身份组同步监控（默认关闭）：定时对照配置里的每一对身份组，对不上的发到监控频道；`/身份组同步` 立即对照、查某个人、修复、开关自动修复。以主服为准，只改分服 |
| forumtitle、titleguard | 论坛标题导出、标题规范（可接 OpenAI 兼容模型，默认关闭、默认演练） |
| ticket | 工单（默认关闭）：入口面板 → 选类型 → 表单 → 私密频道「工单-编号」，管理面板召唤、转接，关闭时整个频道导出成离线网页发到归档频道；平台举报经收件频道转开单、处理结果回写。编号记在归档频道里的计数消息上（与 OdysseiaTicketBot 的计数格式相同） |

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

- Privileged Gateway Intents：**Server Members Intent**（自动收回职务组要用）。不开工单模块就不需要 Message Content；
  开了工单（`ticket`）要打开 **Message Content Intent**：读归档频道里别的 bot 发的编号计数消息、导出工单频道里的聊天记录、读平台收件频道的请求都要读别人消息的内容（bot 登录时不用另外申请，接口读消息时生效）。
- bot 身份组放在所有职务组之上、管理组之下；权限只给：管理身份组、超时成员、封禁成员、踢出成员、管理消息、管理帖子、管理频道。**不要给管理员。**
  用 `/管理 关门`（暂停邀请）或进退服播报（`invitelog`，要读邀请链接的使用次数）时再加「管理服务器」。

## 参考的项目

部分功能的设计、用法和界面文案来自这些 bot，感谢原作者：

- [The Parliament Bot](https://github.com/ESSEX-CV9/The-Parliament-Bot)
- [ManageBot](https://github.com/ESSEX-CV9/ManageBot)
- [Odysseia-Main](https://github.com/starowo/Odysseia-Main)
- [OdysseiaTicketBot](https://github.com/Creeper-of-Fire/OdysseiaTicketBot)

各仓库的许可和沿用范围见 [NOTICE](NOTICE)。

## 协议

GNU Affero General Public License v3.0（见 [LICENSE](LICENSE)）：可以查看、修改、自己部署；发布改过的版本，或者把改过的版本作为 bot 提供给别人使用时，要按同一协议公开源码。
参与贡献见 [CONTRIBUTING.md](CONTRIBUTING.md)。
