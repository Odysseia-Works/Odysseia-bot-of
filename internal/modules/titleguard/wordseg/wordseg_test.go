package wordseg

import (
	"reflect"
	"testing"
)

// 用例取自 jieba 自带的测试，保证切法与它一致。
func TestCutMatchesJieba(t *testing.T) {
	s, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		"我们中出了一个叛徒":   {"我们", "中出", "了", "一个", "叛徒"},
		"我们中出了一个叛徒👪":  {"我们", "中出", "了", "一个", "叛徒", "👪"},
		"我来到北京清华大学":   {"我", "来到", "北京", "清华大学"},
		"他来到了网易杭研大厦":  {"他", "来到", "了", "网易", "杭研", "大厦"},
		"abc网球拍卖会def": {"abc", "网球", "拍卖会", "def"},
	}
	for in, want := range cases {
		if got := s.Cut(in); !reflect.DeepEqual(got, want) {
			t.Errorf("Cut(%q) = %q，想要 %q", in, got, want)
		}
	}
}

func TestHMMCut(t *testing.T) {
	if _, err := New(nil); err != nil {
		t.Fatal(err)
	}
	got := hmmCut("小明硕士毕业于中国科学院计算所", nil)
	want := []string{"小明", "硕士", "毕业于", "中国", "科学院", "计算", "所"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("hmmCut = %q，想要 %q", got, want)
	}
}

func TestUserWordsOverride(t *testing.T) {
	s, err := New([]UserWord{{Word: "牛逼", Freq: 500}, {Word: "戴绿帽", Freq: 0}})
	if err != nil {
		t.Fatal(err)
	}
	b := s.Boundaries("爱他就给他戴绿帽")
	if !b[6] || !b[8] {
		t.Errorf("拆词后「绿帽」两端应是词边界：%v %q", b, s.Cut("爱他就给他戴绿帽"))
	}
}
