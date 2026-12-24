package core

import "testing"

func TestActionLogKey(t *testing.T) {
	PunishTextKinds["test_batch"] = true
	LogChannelOf["test_fixed"] = "somewhere"
	defer delete(PunishTextKinds, "test_batch")
	defer delete(LogChannelOf, "test_fixed")
	cases := []struct {
		kind string
		ok   bool
		want string
	}{
		{"role_add", true, MonitorKey},
		{"role_add", false, MonitorKey},
		{"test_batch", true, LogKey},
		{"test_batch", false, MonitorKey},
		{"test_fixed", true, "somewhere"},
	}
	for _, c := range cases {
		if got := actionLogKey(c.kind, c.ok); got != c.want {
			t.Errorf("actionLogKey(%q,%v)=%q want %q", c.kind, c.ok, got, c.want)
		}
	}
}
