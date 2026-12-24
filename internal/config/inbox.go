package config

// Inbox 是收件箱模块的配置。这个版本不带收件箱模块，配置里写了也不生效。
type Inbox struct{}

func (c *Config) resolveInbox(errs *[]string) {}

func (b Inbox) problems() []string { return nil }
