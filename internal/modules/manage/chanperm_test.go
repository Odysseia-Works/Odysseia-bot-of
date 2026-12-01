package manage

import (
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestGrantedOverwrite(t *testing.T) {
	const other = discordgo.PermissionAddReactions
	cases := []struct {
		name            string
		cur             *discordgo.PermissionOverwrite
		op              string
		allow, deny     int64
		changed, remove bool
	}{
		{"新加", nil, opAdd, grantPerms, 0, true, false},
		{"保留已有的允许和禁止", &discordgo.PermissionOverwrite{Allow: other, Deny: discordgo.PermissionSendMessages | discordgo.PermissionMentionEveryone}, opAdd,
			other | grantPerms, discordgo.PermissionMentionEveryone, true, false},
		{"已经有了", &discordgo.PermissionOverwrite{Allow: grantPerms | other}, opAdd, grantPerms | other, 0, false, false},
		{"收回后整条删", &discordgo.PermissionOverwrite{Allow: grantPerms}, opRemove, 0, 0, true, true},
		{"收回保留别的", &discordgo.PermissionOverwrite{Allow: grantPerms | other}, opRemove, other, 0, true, false},
		{"没有可收回", nil, opRemove, 0, 0, false, false},
	}
	for _, c := range cases {
		a, d, ch, rm := grantedOverwrite(c.cur, c.op)
		if a != c.allow || d != c.deny || ch != c.changed || rm != c.remove {
			t.Errorf("%s: got allow=%d deny=%d changed=%v remove=%v", c.name, a, d, ch, rm)
		}
	}
}

func TestMemberOverwrite(t *testing.T) {
	c := &discordgo.Channel{PermissionOverwrites: []*discordgo.PermissionOverwrite{
		{ID: "1", Type: discordgo.PermissionOverwriteTypeRole},
		{ID: "1", Type: discordgo.PermissionOverwriteTypeMember, Allow: 5},
	}}
	if o := memberOverwrite(c, "1"); o == nil || o.Allow != 5 {
		t.Fatalf("got %+v", o)
	}
	if memberOverwrite(c, "2") != nil {
		t.Fatal("want nil")
	}
}
