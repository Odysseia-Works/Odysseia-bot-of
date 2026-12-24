package contest

// 数据结构与 TPB 的 data/contest*.json 相同（字段名一样，JSON 原样存进 SQLite），这样离线导入不丢字段，
// 旧消息上按钮里带的 ID（频道 ID、申请编号、投稿全局编号）也都能直接用。

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Track 赛事轨道：一个审批论坛 + 一个建频道的分类（TPB 的多轨道系统）。
type Track struct {
	ID                string            `json:"id"`
	Name              string            `json:"name"`
	Description       string            `json:"description"`
	ReviewForumID     string            `json:"reviewForumId"`
	ContestCategoryID string            `json:"contestCategoryId"`
	AllowedForumIDs   []string          `json:"allowedForumIds"`
	TagMap            map[string]string `json:"tagMap"`
	CreatedAt         string            `json:"createdAt"`
	UpdatedAt         string            `json:"updatedAt"`
}

// Settings 每个服务器一份（TPB 的 contestSettings.json 里的一项）。
type Settings struct {
	GuildID                    string            `json:"guildId"`
	DefaultTrackID             string            `json:"defaultTrackId"`
	Tracks                     map[string]*Track `json:"tracks"`
	ItemsPerPage               int               `json:"itemsPerPage"`
	ReviewerRoles              []string          `json:"reviewerRoles"`
	ApplicationPermissionRoles []string          `json:"applicationPermissionRoles"`
	// 投稿时只认顶层的 allowedForumIds（TPB 的 linkParser 就是这样，/赛事-管理许可论坛 改的也是它）
	AllowedForumIDs              []string          `json:"allowedForumIds"`
	ReviewForumID                string            `json:"reviewForumId,omitempty"`
	ContestCategoryID            string            `json:"contestCategoryId,omitempty"`
	TagMap                       map[string]string `json:"tagMap,omitempty"`
	AllowExternalSubmissionOptIn bool              `json:"allowExternalSubmissionOptIn"`
	AllowedExternalServers       []string          `json:"allowedExternalServers"`
	SubServers                   []string          `json:"subServers"`
	ApplicationNotifyRoles       []string          `json:"applicationNotifyRoles"`
	UpdatedAt                    string            `json:"updatedAt"`
}

// normalize 补默认值（TPB 的 migrateToTrackSystem：老数据没有轨道时把顶层设置当成 default 轨道）。
func (s *Settings) normalize() {
	if s.Tracks == nil {
		s.Tracks = map[string]*Track{}
	}
	if len(s.Tracks) == 0 && (s.ReviewForumID != "" || s.ContestCategoryID != "") {
		now := nowISO()
		s.Tracks["default"] = &Track{ID: "default", Name: "默认轨道", Description: "系统自动迁移的原有配置",
			ReviewForumID: s.ReviewForumID, ContestCategoryID: s.ContestCategoryID, AllowedForumIDs: s.AllowedForumIDs,
			TagMap: s.TagMap, CreatedAt: now, UpdatedAt: now}
	}
	if s.DefaultTrackID == "" && len(s.Tracks) > 0 {
		s.DefaultTrackID = "default"
	}
	if s.ItemsPerPage <= 0 {
		s.ItemsPerPage = 6
	}
	for id, t := range s.Tracks {
		if t.ID == "" {
			t.ID = id
		}
	}
}

// TrackIDs 轨道 ID，默认轨道排第一，其余按 ID 排。
func (s *Settings) TrackIDs() []string {
	var out []string
	for id := range s.Tracks {
		if id != s.DefaultTrackID {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	if _, ok := s.Tracks[s.DefaultTrackID]; ok {
		out = append([]string{s.DefaultTrackID}, out...)
	}
	return out
}

// NextTrackID 与 TPB 的 getNextTrackId 相同：没有轨道用 default，否则 track_N。
func (s *Settings) NextTrackID() string {
	if len(s.Tracks) == 0 {
		return "default"
	}
	maxN := 0
	for id := range s.Tracks {
		var n int
		if _, err := fmt.Sscanf(id, "track_%d", &n); err == nil && strings.HasPrefix(id, "track_") && n > maxN {
			maxN = n
		}
	}
	if maxN == 0 {
		return "track_2"
	}
	return fmt.Sprintf("track_%d", maxN+1)
}

// FormData 赛事申请表单。
type FormData struct {
	Title    string `json:"title"`
	Theme    string `json:"theme"`
	Duration string `json:"duration"`
	Awards   string `json:"awards"`
	Notes    string `json:"notes"`
}

// ReviewData 审核结果。
type ReviewData struct {
	ReviewerID string `json:"reviewerId"`
	Result     string `json:"result"` // approved / rejected / modification_required
	Reason     string `json:"reason"`
	ReviewedAt string `json:"reviewedAt"`
}

// 申请状态（和 TPB 一样）。
const (
	statusPending      = "pending"
	statusModification = "modification_required"
	statusApproved     = "approved"
	statusRejected     = "rejected"
	statusCancelled    = "cancelled"
	statusCompleted    = "completed"
)

// Application 赛事申请（TPB 的 contestApplications.json 里的一项）。
type Application struct {
	ID                   int64       `json:"id"`
	TrackID              string      `json:"trackId,omitempty"`
	ApplicantID          string      `json:"applicantId"`
	GuildID              string      `json:"guildId"`
	ThreadID             string      `json:"threadId"`
	Status               string      `json:"status"`
	FormData             FormData    `json:"formData"`
	ReviewData           *ReviewData `json:"reviewData"`
	ChannelID            *string     `json:"channelId"`
	CreatedAt            string      `json:"createdAt"`
	UpdatedAt            string      `json:"updatedAt"`
	ContestChannelID     string      `json:"contestChannelId,omitempty"`
	AllowExternalServers bool        `json:"allowExternalServers,omitempty"`
	CompletedAt          string      `json:"completedAt,omitempty"`
}

// Channel 赛事频道（TPB 的 contestChannels.json 里的一项）。
type Channel struct {
	ChannelID            string  `json:"channelId"`
	TrackID              string  `json:"trackId,omitempty"`
	ApplicationID        int64   `json:"applicationId"`
	ApplicantID          string  `json:"applicantId"`
	GuildID              string  `json:"guildId"`
	ContestTitle         string  `json:"contestTitle"`
	ContestTheme         string  `json:"contestTheme,omitempty"`
	ContestInfo          string  `json:"contestInfo"`
	SubmissionEntry      string  `json:"submissionEntry"`
	DisplayMessage       string  `json:"displayMessage"`
	CurrentPage          int     `json:"currentPage"`
	ItemsPerPage         int     `json:"itemsPerPage"`
	TotalSubmissions     int     `json:"totalSubmissions"`
	Submissions          []int64 `json:"submissions"`
	AllowExternalServers bool    `json:"allowExternalServers"`
	CreatedAt            string  `json:"createdAt"`
	IsFinished           bool    `json:"isFinished,omitempty"`
	FinishedAt           *string `json:"finishedAt,omitempty"`
	ParticipantRoleID    string  `json:"participantRoleId,omitempty"`
	AutoGrantRole        bool    `json:"autoGrantRole,omitempty"`
}

// ParsedInfo 投稿链接拆出来的位置。
type ParsedInfo struct {
	GuildID   string `json:"guildId"`
	ChannelID string `json:"channelId"`
	MessageID string `json:"messageId"`
}

// Preview 投稿时抓下来的作品预览。
type Preview struct {
	Title        string `json:"title"`
	Content      string `json:"content"`
	ImageURL     string `json:"imageUrl,omitempty"`
	Timestamp    int64  `json:"timestamp"` // 毫秒
	AuthorName   string `json:"authorName"`
	AuthorAvatar string `json:"authorAvatar,omitempty"`
}

// Award 获奖信息。
type Award struct {
	AwardName    string `json:"awardName"`
	AwardMessage string `json:"awardMessage"`
	AwardedAt    string `json:"awardedAt"`
}

// Submission 投稿（TPB 的 contestSubmissions.json 里的一项，键是全局编号）。
type Submission struct {
	ContestSubmissionID   int64      `json:"contestSubmissionId"`
	ContestChannelID      string     `json:"contestChannelId"`
	SubmitterID           string     `json:"submitterId"`
	OriginalURL           string     `json:"originalUrl"`
	LinkType              string     `json:"linkType"`
	ParsedInfo            ParsedInfo `json:"parsedInfo"`
	CachedPreview         Preview    `json:"cachedPreview"`
	SubmissionDescription string     `json:"submissionDescription"`
	SubmittedAt           string     `json:"submittedAt"`
	IsValid               bool       `json:"isValid"`
	IsExternal            bool       `json:"isExternal"`
	ContentVerified       bool       `json:"contentVerified,omitempty"`
	GlobalID              int64      `json:"globalId"`
	AwardInfo             *Award     `json:"awardInfo,omitempty"`
}

// WorkURL 作品消息链接。
func (s *Submission) WorkURL() string {
	return fmt.Sprintf("https://discord.com/channels/%s/%s/%s", s.ParsedInfo.GuildID, s.ParsedInfo.ChannelID, s.ParsedInfo.MessageID)
}

// HasAward 设置了奖项。
func (s *Submission) HasAward() bool { return s.AwardInfo != nil && s.AwardInfo.AwardName != "" }

func (s *Submission) submittedTime() time.Time { return parseISO(s.SubmittedAt) }

func nowISO() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

func parseISO(v string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000Z", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t
		}
	}
	return time.Time{}
}
