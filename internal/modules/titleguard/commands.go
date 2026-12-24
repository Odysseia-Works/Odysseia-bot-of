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
	{"复核：处理转到人工的申诉，驳回或放行", "复核"},
	{"覆盖：能用通知上的「直接放行」按钮", "覆盖"},
	{"词表：改词典、互斥、优先级和分词", "词表"},
	{"设置：开关、自动整改、宽限时间、管哪些论坛", "设置"},
	{"接警：有事时被 @（本身不带操作权限）", "接警"},
}

var dimChoices = [][2]string{{"TAG 和 TAG 不能同时出现", "tag"}, {"标题里的关键字不能同时出现", "word"}}

func command() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        cmdName,
		Description: "检查论坛帖子的标题和 TAG 是否按规矩分类",
		Options: []*discordgo.ApplicationCommandOption{
			sub("面板", "打开控制面板，开关总闸、自动整改、LLM 和队列"),
			sub("配置", "看或改这个服务器的标题规范设置",
				&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionChannel, Name: "接警频道",
					Description: "要人来处理的帖子会通知到这个频道", ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText}},
				optBool("启用", "整个功能开还是关"),
				optBool("自动整改", "期限到了 bot 能不能自己改"),
				optBool("启用llm", "要不要让 LLM 看标题和正文"),
				optBool("llm需确认", "LLM 判的违规要不要先给管理组确认"),
				optInt("新帖宽限小时", "新帖给作者几小时自己改，默认 24", 1, 720, false),
				optInt("老帖宽限小时", "老帖给作者几小时自己改，默认 168（7 天）", 1, 2160, false),
				optInt("老帖沉寂小时", "已归档、最后一条回复距今超过几小时就算老帖（不看发帖时间），默认 72", 1, 0, false),
				optInt("队列间隔分钟", "老帖队列每隔几分钟发一条，默认 5", 1, 0, false),
				optInt("快队列每批", "活跃帖每批最多发几条，默认 50", 1, 0, false),
				optInt("快队列间歇分钟", "活跃帖两批之间隔几分钟，默认 30", 0, 0, false),
			),
			group("权限", "身份组和能做的事",
				sub("授予", "（停用：现在在 config.yaml 的能力表里配）",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole, Name: "身份组", Description: "例如风纪委员", Required: true},
					optStr("能力", "给哪一项", true, capChoices...)),
				sub("收回", "（停用：现在在 config.yaml 的能力表里配）",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionRole, Name: "身份组", Description: "要收回的身份组", Required: true},
					optStr("能力", "不填就把这个身份组的能力全收回", false, capChoices...)),
				sub("列表", "看现在谁能做什么"),
			),
			group("论坛", "检查哪些论坛",
				sub("添加", "开始检查一个论坛",
					optForum("论坛", "选论坛（或者填「频道id」）", false),
					optStr("频道id", "论坛频道 ID，频道多不好找时直接填", false),
					optBool("正文给llm", "能不能把首楼节选发给 LLM（露骨内容多的论坛最好关）"),
					optBool("所有问题给llm", "有问题的帖子是不是一律先让 LLM 判")),
				sub("移除", "不再检查这个论坛",
					optForum("论坛", "选论坛（或者填「频道id」）", false),
					optStr("频道id", "论坛频道 ID", false)),
				sub("列表", "正在检查的论坛"),
			),
			group("词典", "关键词表",
				sub("添加", "加一个词，已有就改",
					optStr("词", "关键词", true),
					optStr("类型", "这个词算哪种", true, [2]string{"分类词", "分类词"}, [2]string{"黑名单（出现就要改）", "黑名单"},
						[2]string{"白名单（防误判）", "白名单"}, [2]string{"中性标记（例如多路线）", "中性标记"}),
					optStr("分类组", "属于哪个分类组，例如 NTR", false),
					optStr("词档", "本体词从严，关联词看上下文；不填就不改", false,
						[2]string{"本体词（大家搜的就是这几个字，从严）", "本体"}, [2]string{"关联词（沾边而已，出现在正文多半只是描述）", "关联"}),
					optStr("替换为", "黑名单词换成什么，例如 NTR", false),
					optStr("范围", "管标题的哪一段，默认整个标题", false, [2]string{"全标题", "全标题"}, [2]string{"仅标记段", "仅标记段"}, [2]string{"仅主体段", "仅主体段"}),
					optStr("备注", "写给管理组的说明", false)),
				sub("删除", "删一个词", optStr("词", "关键词", true)),
				sub("列表", "看词典"),
				sub("导出", "把词典连同互斥、优先级、分词一起导出成 JSON"),
				sub("导入", "从 JSON 导入词典，同名的词会被覆盖",
					&discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionAttachment, Name: "文件", Description: "用「导出」得到的那种 JSON 文件", Required: true}),
			),
			group("互斥组", "设置三种互斥关系",
				sub("添加", "把分类组放进一个互斥集合",
					optStr("维度", "管 TAG 还是管标题关键字", true, dimChoices...),
					optStr("集合名", "例如「男女向路线」", true), optStr("分类组", "例如 NTR", true)),
				sub("移除", "把分类组从互斥集合里拿出来",
					optStr("维度", "管 TAG 还是管标题关键字", true, dimChoices...),
					optStr("集合名", "互斥集合的名字", true), optStr("分类组", "要拿出来的分类组", true)),
				sub("交叉", "帖子挂了 X 类 TAG 时，标题里不能有 Y 类关键字",
					optStr("tag分类", "例如 百合", true), optStr("关键字分类", "例如 百破", true),
					optBool("双向", "选 true 就反过来也不行"), optBool("删除", "选 true 是删掉这一条")),
				sub("优先级", "两个分类组冲突时留哪个：数值大的留下",
					optStr("分类组", "例如 NTR", true), optInt("优先级", "越大越会被留下", 0, 1000, true)),
				sub("列表", "看三种互斥关系"),
			),
			group("分词", "调整中文分词",
				sub("补词", "分词器没认出这个词时，教它认", optStr("词", "例如 牛逼", true), optStr("备注", "加它的原因", false)),
				sub("拆词", "分词器把几个字连成了一个词时，让它拆开", optStr("词", "例如 戴绿帽", true), optStr("备注", "拆它的原因", false)),
				sub("删除", "删一条分词设置", optStr("词", "要删的词", true)),
				sub("试切", "试试一段文字会被切成哪些词", optStr("文字", "标题或一段文字", true)),
				sub("列表", "看分词词库"),
			),
			group("tag映射", "论坛的 TAG 算哪个分类组",
				sub("自动生成", "按 TAG 名在词典里找对应，手动设过的不动", optForum("论坛", "不填就把正在检查的论坛都跑一遍", false)),
				sub("查看", "看一个论坛的 TAG 对应", optForum("论坛", "论坛频道", true)),
				sub("修改", "手动设定一个 TAG 算哪个分类组",
					optForum("论坛", "论坛频道", true), optStr("tag名", "TAG 名称", true), optStr("分类组", "不填就是清掉这个对应", false)),
			),
			sub("检查", "检查一个帖子，列出每一步怎么判的", optStr("帖子", "帖子链接或 ID", true)),
			sub("扫描", "把所有帖子的标题过一遍，出一份报表",
				optForum("论坛", "不填就扫所有正在检查的论坛", false),
				optBool("静默", "true（默认）只出报表；false 会把合格的记下来、违规的排进队列")),
			group("案件", "还没处理完的案件",
				sub("列表", "还没结的案件"),
				sub("执行", "让一个挂着的案件马上按方案整改", optInt("编号", "案件编号", 0, 0, true)),
				sub("关闭", "结掉一个案件，帖子不改", optInt("编号", "案件编号", 0, 0, true)),
			),
			sub("还原", "撤回 bot 对一个帖子最近一次的修改", optStr("帖子", "帖子链接或 ID", true)),
			group("豁免", "不检查的帖子",
				sub("添加", "认可一个帖子现在的标题", optStr("帖子", "帖子链接或 ID", true), optStr("备注", "为什么放行", false)),
				sub("移除", "这个帖子恢复检查", optStr("帖子", "帖子链接或 ID", true)),
				sub("列表", "不检查的帖子有哪些"),
			),
			group("队列", "整改队列（活跃帖、老帖各一条）",
				sub("状态", "看进度"),
				sub("暂停", "先停下"),
				sub("继续", "接着跑"),
				sub("清空", "把排队的全清掉"),
				sub("重置核查", "清掉「已查过没问题」的记录，下次扫描时所有帖子重新判"),
			),
		},
	}
}
