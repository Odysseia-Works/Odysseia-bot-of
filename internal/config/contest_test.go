package config

import (
	"strings"
	"testing"
)

func TestContestPlatform(t *testing.T) {
	p := ContestPlatform{SiteURL: " https://example.com/ "}
	if got := p.BooklistURL(7); got != "https://example.com/booklists/7" {
		t.Errorf("书单地址：%s", got)
	}
	if p.BooklistURL(0) != "" || (ContestPlatform{}).BooklistURL(7) != "" {
		t.Error("没书单、没站点都不出地址")
	}
	for site, bad := range map[string]bool{
		"":                         false,
		"https://example.com":      false,
		"ftp://example.com":        true,
		"https://u:p@example.com":  true,
		"https://example.com/?a=1": true,
		"example.com":              true,
	} {
		errs := Contest{Platform: ContestPlatform{SiteURL: site}}.problems()
		got := len(errs) > 0 && strings.Contains(strings.Join(errs, ""), "contest.platform.site_url")
		if got != bad {
			t.Errorf("%q：%v", site, errs)
		}
	}
}
