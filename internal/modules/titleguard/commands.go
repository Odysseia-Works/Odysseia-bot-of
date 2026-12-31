package titleguard

import (
	"github.com/bwmarrin/discordgo"
)

// /标题规范 的指令定义（子命令名、参数名为了兼容已有用法保留）。
//
// 权限相关的两处约定：
//   - 「权限 授予/收回」不往数据库里写：权限只写在 config.yaml 的能力表里
//     （titleguard_review 复核 / titleguard_override 覆盖 / titleguard_dict 词表 / titleguard_settings 设置 /
//     titleguard_alert 接警），所以 授予/收回 只回一句说明，列表 显示能力表里的现状。
//   - 配置 里的「接警身份组」「词表来源」去掉了：接警身份组看能力表里的 titleguard_alert；词表只有一份。

const cmdName = "标题规范"

func floatp(f float64) *float64 { return &f }

func sub(name, desc string, opts ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: desc, Options: opts}
}

func group(name, desc string, subs ...*discordgo.ApplicationCommandOption) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionSubCommandGroup, Name: name, Description: desc, Options: subs}
}

func optStr(name, desc string, required bool, choices ...[2]string) *discordgo.ApplicationCommandOption {
	o := &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: name, Description: desc, Required: required}
	for _, c := range choices {
		o.Choices = append(o.Choices, &discordgo.ApplicationCommandOptionChoice{Name: c[0], Value: c[1]})
	}
	return o
}

func optBool(name, desc string) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionBoolean, Name: name, Description: desc}
}

func optInt(name, desc string, minV, maxV float64, required bool) *discordgo.ApplicationCommandOption {
	o := &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionInteger, Name: name, Description: desc, Required: required}
	if minV > 0 || minV == 0 && maxV > 0 {
		o.MinValue = floatp(minV)
	}
	if maxV > 0 {
		o.MaxValue = maxV
	}
	return o
}

func optForum(name, desc string, required bool) *discordgo.ApplicationCommandOption {
	return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: name, Description: desc, Required: required,
		ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildForum}}
}

var capChoices = [][2]string{
	{"复核 —— 处理升上来的申诉：驳回或放行", "复核"},
	{"覆盖 —— 通知上那个直接放行的按钮", "覆盖"},
	{"词表 —— 改词典、互斥关系、优先级、分词词库", "词表"},
	{"设置 —— 总开关、自动整改、宽限时长、论坛纳管", "设置"},
	{"接警 —— 出事时 @ 谁（不含任何操作权限）", "接警"},
}

var dimChoices = [][2]string{{"TAG 之间互斥", "tag"}, {"标题关键字之间互斥", "word"}}

func command() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        cmdName,
		Description: "管理论坛帖子的标题与 TAG 分类规范",
		Options: []*discordgo.ApplicationCommandOption{
			sub("面板", "打开配置台：查看并切换总开关、自动整改、LLM 与队列"),
			sub("配置", "查看/修改本服务器的规范设置",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: "接警频道",
					Description: "需要人工处理的帖子通知发到这里", ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText}},
				optBool("启用", "总开关"),
				optBool("自动整改", "到期后是否允许机器人动手改"),
				optBool("启用llm", "是否调用 LLM 判定标题正文"),
				optBool("llm需确认", "LLM 判出的违规是否要管理组先确认"),
				optInt("新帖宽限小时", "默认 24", 1, 720, false),
				optInt("老帖宽限小时", "默认 168（7 天）", 1, 2160, false),
				optInt("老帖沉寂小时", "已归档且沉寂超过多少小时算老帖（看最近回复，不看发帖时间），默认 72", 1, 0, false),
				optInt("队列间隔分钟", "老帖队列多久发一个，默认 5", 1, 0, false),
				optInt("快队列每批", "活跃帖一批最多发几条，默认 50", 1, 0, false),
				optInt("快队列间歇分钟", "活跃帖每批之间歇多久，默认 30", 0, 0, false),
			),
			group("权限", "哪些身份组能干哪些事",
				sub("授予", "（已改为在 config.yaml 能力表里配置）",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole, Name: "身份组", Description: "比如风纪委员", Required: true},
					optStr("能力", "要发哪一项", true, capChoices...)),
				sub("收回", "（已改为在 config.yaml 能力表里配置）",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole, Name: "身份组", Description: "要收回的身份组", Required: true},
					optStr("能力", "留空 = 收回这个身份组的全部能力", false, capChoices...)),
				sub("列表", "查看当前的权限分配"),
			),
			group("论坛", "管哪些论坛",
				sub("添加", "把一个论坛纳入管理",
					optForum("论坛", "论坛频道（和「频道id」二选一）", false),
					optStr("频道id", "直接填论坛频道 ID，频道太多不好翻时用", false),
					optBool("正文给llm", "是否允许把首楼摘录发给 LLM（露骨内容多的论坛建议关）"),
					optBool("所有问题给llm", "是否强制所有问题帖先经 LLM 判定")),
				sub("移除", "移出管理",
					optForum("论坛", "论坛频道（和「频道id」二选一）", false),
					optStr("频道id", "直接填论坛频道 ID", false)),
				sub("列表", "列出已纳入管理的论坛"),
			),
			group("词典", "维护关键词表",
				sub("添加", "新增/修改一个词条",
					optStr("词", "关键词", true),
					optStr("类型", "词条类型", true, [2]string{"分类词", "分类词"}, [2]string{"黑名单（命中即改）", "黑名单"},
						[2]string{"白名单（吃掉误判）", "白名单"}, [2]string{"中性标记（如多路线）", "中性标记"}),
					optStr("分类组", "归属的分类组，如 NTR", false),
					optStr("词档", "本体词管得严，关联词看上下文；不填保持原样", false,
						[2]string{"本体词（就是大家搜的那几个字，严格处理）", "本体"}, [2]string{"关联词（只是相关，写在正文里多半是描述）", "关联"}),
					optStr("替换为", "黑名单词替换成什么，如 NTR", false),
					optStr("范围", "在哪里生效，默认全标题", false, [2]string{"全标题", "全标题"}, [2]string{"仅标记段", "仅标记段"}, [2]string{"仅主体段", "仅主体段"}),
					optStr("备注", "给管理组看的说明", false)),
				sub("删除", "删掉一个词条", optStr("词", "关键词", true)),
				sub("列表", "查看词典"),
				sub("导出", "把词典导成 JSON（词条、互斥关系、优先级、分词词库一起）"),
				sub("导入", "从 JSON 批量导入词典（同名词条覆盖）",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionAttachment, Name: "文件", Description: "导出格式的 json", Required: true}),
			),
			group("互斥组", "配置三种互斥关系",
				sub("添加", "把一个分类组加进某个互斥集合",
					optStr("维度", "这条互斥管的是 TAG 还是标题关键字", true, dimChoices...),
					optStr("集合名", "如「男女向路线」", true), optStr("分类组", "如 NTR", true)),
				sub("移除", "把一个分类组移出互斥集合",
					optStr("维度", "TAG 还是标题关键字", true, dimChoices...),
					optStr("集合名", "集合名", true), optStr("分类组", "分类组", true)),
				sub("交叉", "挂了 X 的 TAG → 标题里不许出现 Y 的关键字",
					optStr("tag分类", "如 百合", true), optStr("关键字分类", "如 百破", true),
					optBool("双向", "true=反方向也一并禁"), optBool("删除", "传 true 表示删掉这条")),
				sub("优先级", "设置分类组的保留优先级（撞上时留数值大的）",
					optStr("分类组", "如 NTR", true), optInt("优先级", "数值越大越优先保留", 0, 1000, true)),
				sub("列表", "查看三种互斥关系"),
			),
			group("分词", "纠正中文分词器的切分",
				sub("补词", "分词器不认识这个词，加给它", optStr("词", "如 牛逼", true), optStr("备注", "为什么要加", false)),
				sub("拆词", "分词器把这个词粘得太狠，拆开", optStr("词", "如 戴绿帽", true), optStr("备注", "为什么要拆", false)),
				sub("删除", "把一条分词配置删掉", optStr("词", "要删的词", true)),
				sub("试切", "看一段文字会被切成什么", optStr("文字", "标题或片段", true)),
				sub("列表", "查看分词词库"),
			),
			group("tag映射", "论坛 TAG 对应哪个分类组",
				sub("自动生成", "用 TAG 名去词典里猜，不覆盖已人工配置的", optForum("论坛", "留空 = 已纳管的全部论坛一起跑", false)),
				sub("查看", "查看某论坛的映射", optForum("论坛", "论坛频道", true)),
				sub("修改", "手工指定某个 TAG 的分类组",
					optForum("论坛", "论坛频道", true), optStr("tag名", "TAG 名称", true), optStr("分类组", "留空表示清除映射", false)),
			),
			sub("检查", "手动检查单个帖子，显示完整判定过程", optStr("帖子", "帖子链接或 ID", true)),
			sub("扫描", "快速全量扫描：拉全部帖子标题判一遍，出报表",
				optForum("论坛", "留空 = 已纳管的全部论坛一起扫", false),
				optBool("静默", "true=只出报表不动手（默认 true）；false=合格的记账、违规的入队")),
			group("案件", "查看待处理的案件",
				sub("列表", "列出未结案件"),
				sub("执行", "对某个挂起的案件立即执行整改方案", optInt("编号", "案件编号", 0, 0, true)),
				sub("关闭", "关掉一个案件（不做任何修改）", optInt("编号", "案件编号", 0, 0, true)),
			),
			sub("还原", "还原机器人对某个帖子最近一次的改动", optStr("帖子", "帖子链接或 ID", true)),
			group("豁免", "豁免管理",
				sub("添加", "放行一个帖子的当前标题", optStr("帖子", "帖子链接或 ID", true), optStr("备注", "原因", false)),
				sub("移除", "取消豁免", optStr("帖子", "帖子链接或 ID", true)),
				sub("列表", "查看豁免名单"),
			),
			group("队列", "整改队列（活跃帖 / 老帖两条）",
				sub("状态", "查看进度"),
				sub("暂停", "暂停队列"),
				sub("继续", "继续队列"),
				sub("清空", "清空队列"),
				sub("重置核查", "清掉「已核查合格」记录，让下次全量扫描重新判一遍所有帖子"),
			),
		},
	}
}
