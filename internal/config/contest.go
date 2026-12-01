package config

import (
	"net/url"
	"strconv"
	"strings"
)

// Contest 是赛事模块（/赛事、/查看赛事稿件、/管理 赛事）的设置。
//
// 赛事本身的设置（轨道、审批论坛、赛事分类、审核员、许可论坛、外部服务器、通知身份组……）和 TPB 一样存在数据库里，
// 用 /管理 赛事 … 改，初始值由 tools/tpbimport-contest 从 TPB 的 contestSettings.json 导入，这里不重复写。
// 这里只放 TPB 写在环境变量里的东西：书单同步（往外部论坛索引页推赛事书单，TPB 的 forumApiService）。
type Contest struct {
	ForumAPI ContestForumAPI `yaml:"forum_api"`
	Platform ContestPlatform `yaml:"platform"`
}

// ContestPlatform 平台（新站）上的赛事书单。DC 旧索引页的赛事书单迁到平台后，赛事频道置顶的
// 「🎨 最近投稿作品展示」（赛事归档面板）上加一个「📚 平台书单」链接按钮，链到 {site_url}/booklists/{书单 ID}。
// 频道 → 书单 ID 的对应存在数据库 contest_platform_links 里，由 tools/contest-platform-links 按平台那边
// link_dc_tournaments.py 导出的对表 CSV 写入。site_url 不写就不加按钮。
type ContestPlatform struct {
	// SiteURL 平台站点地址（和平台的 PUBLIC_SITE_URL 一样），例如 https://example.com。
	SiteURL string `yaml:"site_url"`
}

// BooklistURL 赛事书单在平台上的地址；没配站点或没有书单返回空。
func (p ContestPlatform) BooklistURL(booklistID int64) string {
	u := strings.TrimRight(strings.TrimSpace(p.SiteURL), "/")
	if u == "" || booklistID <= 0 {
		return ""
	}
	return u + "/booklists/" + strconv.FormatInt(booklistID, 10)
}

// ContestForumAPI 书单同步。默认关。密钥不写在这里，只从环境变量 FORUM_API_KEY 读（和 TPB 的 .env 同名）。
type ContestForumAPI struct {
	// Enabled 打开书单同步：建赛事、投稿、拒稿、改标题时推到索引页，/赛事 书单 的同步、删除、列表可用。
	Enabled bool `yaml:"enabled"`
	// BaseURL 索引页 API 地址（对应 TPB 的 FORUM_API_BASE）。没有默认值：不写时书单同步不启用。
	BaseURL string `yaml:"base_url"`
	// Timeout 每次请求最多等多久，默认 15s。
	Timeout Duration `yaml:"timeout"`
}

// DefaultForumAPIBase 索引页地址的默认值：空，即必须在配置里写 base_url 才会同步。
const DefaultForumAPIBase = ""

// BaseURLOr 地址，去掉结尾的 /；没写时返回空串（书单同步不启用）。
func (f ContestForumAPI) BaseURLOr() string {
	u := strings.TrimSpace(f.BaseURL)
	if u == "" {
		u = DefaultForumAPIBase
	}
	return strings.TrimRight(u, "/")
}

func (c Contest) problems() []string {
	var errs []string
	f := c.ForumAPI
	if strings.TrimSpace(f.BaseURL) != "" {
		u, err := url.Parse(strings.TrimSpace(f.BaseURL))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			errs = append(errs, "contest.forum_api.base_url：要填 http(s):// 开头的地址")
		} else if u.User != nil || u.RawQuery != "" {
			errs = append(errs, "contest.forum_api.base_url：地址里不要带账号密码或 ? 参数（密钥放环境变量 FORUM_API_KEY）")
		}
	}
	if f.Timeout < 0 {
		errs = append(errs, "contest.forum_api.timeout 不能是负数")
	}
	if site := strings.TrimSpace(c.Platform.SiteURL); site != "" {
		u, err := url.Parse(site)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			errs = append(errs, "contest.platform.site_url：要填 http(s):// 开头的地址")
		} else if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			errs = append(errs, "contest.platform.site_url：地址里不要带账号密码、? 参数或 #")
		}
	}
	return errs
}
