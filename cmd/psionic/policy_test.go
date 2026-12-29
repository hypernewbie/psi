package main

import (
	"fmt"
	"io"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAdmissionDMDirectPolicy(t *testing.T) {
	base := `{ channels: { discord: { dmPolicy: "allowlist", allowFrom: ["123456789012345678"] } } }`
	settings := mustSettings(t, base)
	policy := newAccessPolicy(settings)
	allowed := policy.admit(inboundMessage{AuthorID: "123456789012345678", IsDM: true}, false)
	if !allowed.Allowed {
		t.Fatalf("allowlisted DM denied: %s", allowed.Reason)
	}
	denied := policy.admit(inboundMessage{AuthorID: "999999999999999999", IsDM: true}, false)
	if denied.Allowed {
		t.Fatal("unknown DM allowed")
	}
}

func TestAdmissionDMPairingUsesStaticAllowFrom(t *testing.T) {
	settings := mustSettings(t, `{ channels: { discord: { dmPolicy: "pairing", allowFrom: ["123456789012345678"] } } }`)
	policy := newAccessPolicy(settings)
	if got := policy.admit(inboundMessage{AuthorID: "123456789012345678", IsDM: true}, false); !got.Allowed {
		t.Fatalf("allowlisted pairing DM denied: %+v", got)
	}
	if got := policy.admit(inboundMessage{AuthorID: "999999999999999999", IsDM: true}, false); got.Allowed {
		t.Fatalf("unknown pairing DM allowed: %+v", got)
	}
}

func TestAdmissionGuildAndChannelAllowlists(t *testing.T) {
	settings := mustSettings(t, `{
  channels: { discord: {
    groupPolicy: "allowlist",
    guilds: {
      "323456789012345678": {
        users: ["223456789012345678"],
        channels: { "423456789012345678": { enabled: true, roles: ["623456789012345678"] } },
      },
    },
  } },
}`)
	policy := newAccessPolicy(settings)
	msg := inboundMessage{
		GuildID:   "323456789012345678",
		ChannelID: "423456789012345678",
		AuthorID:  "223456789012345678",
		RoleIDs:   []string{"623456789012345678"},
	}
	if got := policy.admit(msg, true); !got.Allowed {
		t.Fatalf("permitted guild sender denied: %s", got.Reason)
	}
	msg.ChannelID = "523456789012345678"
	if got := policy.admit(msg, true); got.Allowed {
		t.Fatal("unlisted channel allowed")
	}
	msg.ChannelID = "423456789012345678"
	msg.RoleIDs = nil
	if got := policy.admit(msg, true); got.Allowed {
		t.Fatal("sender without the channel role allowed")
	}
	msg.GuildID = "999999999999999999"
	if got := policy.admit(msg, true); got.Allowed {
		t.Fatal("unlisted guild allowed")
	}
}

func TestAdmissionMentionPrecedence(t *testing.T) {
	settings := mustSettings(t, `{
  channels: { discord: {
    guilds: {
      "323456789012345678": {
        requireMention: false,
        channels: {
          "423456789012345678": { requireMention: true },
          "*": { enabled: true },
        },
      },
    },
  } },
}`)
	policy := newAccessPolicy(settings)
	msg := inboundMessage{GuildID: "323456789012345678", ChannelID: "423456789012345678", AuthorID: "123456789012345678"}
	if got := policy.admit(msg, false); got.Allowed {
		t.Fatal("channel mention requirement was ignored")
	}
	msg.ChannelID = "523456789012345678"
	if got := policy.admit(msg, false); !got.Allowed {
		t.Fatalf("guild default denied: %s", got.Reason)
	}
}

func TestAdmissionIgnoresBotsAndSelf(t *testing.T) {
	settings := mustSettings(t, `{ channels: { discord: {} } }`)
	policy := newAccessPolicy(settings)
	for name, msg := range map[string]inboundMessage{
		"self":    {AuthorID: "123456789012345678", IsDM: true, FromSelf: true},
		"bot":     {AuthorID: "223456789012345678", IsDM: true, FromBot: true},
		"webhook": {AuthorID: "323456789012345678", IsDM: true, FromWebhook: true},
	} {
		if got := policy.admit(msg, true); got.Allowed {
			t.Fatalf("%s message allowed", name)
		}
	}
}

func TestAdmissionRejectsMissingAuthor(t *testing.T) {
	settings := mustSettings(t, `{ channels: { discord: {
  dmPolicy: "open", allowFrom: ["*"], groupPolicy: "open",
  dm: { groupEnabled: true },
} } }`)
	policy := newAccessPolicy(settings)
	for name, msg := range map[string]inboundMessage{
		"direct message":       {IsDM: true},
		"group direct message": {IsGroupDM: true, GroupMembersKnown: true, GroupMemberIDs: []string{"123456789012345678"}},
		"guild message":        {GuildID: "323456789012345678", ChannelID: "423456789012345678"},
	} {
		if got := policy.admit(msg, true); got.Allowed {
			t.Fatalf("%s without an author was admitted", name)
		}
	}
}

func TestAdmissionOpenGuildWithoutEntry(t *testing.T) {
	settings := mustSettings(t, `{ channels: { discord: { groupPolicy: "open" } } }`)
	policy := newAccessPolicy(settings)
	if got := policy.admit(inboundMessage{GuildID: "323456789012345678", ChannelID: "423456789012345678", AuthorID: "123456789012345678"}, true); !got.Allowed {
		t.Fatalf("open guild denied: %s", got.Reason)
	}
}

func TestAccessInvariantPolicy(t *testing.T) {
	const (
		guildA      = "123456789012345678"
		guildB      = "223456789012345678"
		channelID   = "323456789012345678"
		siblingID   = "423456789012345678"
		threadID    = "523456789012345678"
		authorID    = "623456789012345678"
		otherID     = "723456789012345678"
		guildRole   = "823456789012345678"
		channelRole = "923456789012345678"
	)
	base := inboundMessage{GuildID: guildA, ChannelID: channelID, AuthorID: authorID}
	makePolicy := func(t *testing.T, mode, guilds string) *accessPolicy {
		t.Helper()
		var groupPolicy string
		if mode != "default" {
			groupPolicy = fmt.Sprintf(`groupPolicy:%q,`, mode)
		}
		return newAccessPolicy(mustSettings(t, `{channels:{discord:{`+groupPolicy+`guilds:`+guilds+`}}}`))
	}
	checkAdmission := func(t *testing.T, policy *accessPolicy, msg inboundMessage, want bool) {
		t.Helper()
		if got := policy.admit(msg, true); got.Allowed != want {
			t.Errorf("admission for guild %s channel %s (parent %q) = %+v, want allowed=%v",
				msg.GuildID, msg.ChannelID, msg.ParentID, got, want)
		}
	}
	t.Run("guild policy", func(t *testing.T) {
		for _, mode := range []string{"default", "allowlist", "open", "disabled"} {
			t.Run(mode, func(t *testing.T) {
				for _, tc := range []struct {
					name, guilds   string
					allowA, allowB bool
				}{
					{"listed", fmt.Sprintf(`{%q:{}}`, guildA), mode != "disabled", false},
					{"empty", `{}`, mode == "open", mode == "open"},
				} {
					t.Run(tc.name, func(t *testing.T) {
						policy := makePolicy(t, mode, tc.guilds)
						checkAdmission(t, policy, base, tc.allowA)
						otherGuild := base
						otherGuild.GuildID = guildB
						checkAdmission(t, policy, otherGuild, tc.allowB)
					})
				}
			})
		}
	})
	t.Run("destination rules", func(t *testing.T) {
		otherGuild, sibling, thread := base, base, base
		otherGuild.GuildID = guildB
		sibling.ChannelID = siblingID
		thread.ChannelID, thread.ParentID, thread.IsThread = threadID, channelID, true
		for _, tc := range []struct {
			name, guilds string
			msg          inboundMessage
			want         bool
		}{
			{"disabled entry still bounds open policy", fmt.Sprintf(`{%q:{enabled:false}}`, guildA), otherGuild, false},
			{"disabled guild overrides wildcard", fmt.Sprintf(`{%q:{enabled:false},"*":{}}`, guildA), base, false},
			{"guild wildcard admits other guild", fmt.Sprintf(`{%q:{enabled:false},"*":{}}`, guildA), otherGuild, true},
			{"guild-wide grant includes sibling", fmt.Sprintf(`{%q:{}}`, guildA), sibling, true},
			{"channel map excludes sibling", fmt.Sprintf(`{%q:{channels:{%q:{}}}}`, guildA, channelID), sibling, false},
			{"disabled channel overrides wildcard", fmt.Sprintf(`{%q:{channels:{%q:{enabled:false},"*":{}}}}`, guildA, channelID), base, false},
			{"channel wildcard admits sibling", fmt.Sprintf(`{%q:{channels:{%q:{enabled:false},"*":{}}}}`, guildA, channelID), sibling, true},
			{"allowed parent overrides disabled thread", fmt.Sprintf(`{%q:{channels:{%q:{},%q:{enabled:false}}}}`, guildA, channelID, threadID), thread, true},
			{"disabled parent overrides allowed thread", fmt.Sprintf(`{%q:{channels:{%q:{enabled:false},%q:{}}}}`, guildA, channelID, threadID), thread, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				checkAdmission(t, makePolicy(t, "open", tc.guilds), tc.msg, tc.want)
			})
		}
	})
	t.Run("sender scopes", func(t *testing.T) {
		for _, guildMatch := range []string{"user", "role", "neither"} {
			for _, channelMatch := range []string{"user", "role", "neither"} {
				t.Run("guild "+guildMatch+" channel "+channelMatch, func(t *testing.T) {
					msg := base
					guildUser, channelUser := otherID, otherID
					if guildMatch == "user" {
						guildUser = authorID
					}
					if channelMatch == "user" {
						channelUser = authorID
					}
					if guildMatch == "role" {
						msg.RoleIDs = append(msg.RoleIDs, guildRole)
					}
					if channelMatch == "role" {
						msg.RoleIDs = append(msg.RoleIDs, channelRole)
					}
					guilds := fmt.Sprintf(`{%q:{users:[%q],roles:[%q],channels:{%q:{users:[%q],roles:[%q]}}}}`,
						guildA, guildUser, guildRole, channelID, channelUser, channelRole)
					policy := makePolicy(t, "open", guilds)
					want := guildMatch != "neither" && channelMatch != "neither"
					checkAdmission(t, policy, msg, want)
					if got := policy.contextAuthorAllowed(msg, authorID, msg.RoleIDs); got != want {
						t.Errorf("context author allowed = %v, want %v", got, want)
					}
				})
			}
		}
	})
	t.Run("role-only scopes", func(t *testing.T) {
		guilds := fmt.Sprintf(`{%q:{roles:[%q],channels:{%q:{roles:[%q]}}}}`, guildA, guildRole, channelID, channelRole)
		policy := makePolicy(t, "open", guilds)
		// The admitted sender's roles must not stand in for the historical author's current roles.
		route := base
		route.RoleIDs = []string{guildRole, channelRole}
		history := []historyMessage{{ID: "1", AuthorID: otherID, Text: "earlier message"}}
		for _, tc := range []struct {
			name  string
			roles []string
			want  bool
		}{
			{"both roles", []string{guildRole, channelRole}, true},
			{"guild role only", []string{guildRole}, false},
			{"channel role only", []string{channelRole}, false},
			{"roles unavailable", nil, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				msg := base
				msg.AuthorID, msg.RoleIDs = otherID, tc.roles
				checkAdmission(t, policy, msg, tc.want)

				tr := &recordingTransport{roles: map[string][]string{otherID: tc.roles}}
				rt := &runtime{policy: policy, transport: tr}
				var wantHistory []historyMessage
				if tc.want {
					wantHistory = history
				}
				if got := rt.filterTurnHistory(t.Context(), route, history); !slices.Equal(got, wantHistory) {
					t.Errorf("filtered history = %+v, want %+v", got, wantHistory)
				}
			})
		}
	})
}

func TestNormalizeUserID(t *testing.T) {
	forms := []string{
		"123456789012345678",
		"discord:123456789012345678",
		"user:123456789012345678",
		"discord:user:123456789012345678",
		"<@123456789012345678>",
		"<@!123456789012345678>",
	}
	for _, form := range forms {
		if got := normalizeUserID(form); got != "123456789012345678" {
			t.Fatalf("normalizeUserID(%q) = %q", form, got)
		}
	}
}

func mustSettings(t *testing.T, body string) *fileSettings {
	t.Helper()
	settings, err := decodeSettings([]byte(body), func(string) (string, bool) { return "token", true })
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return settings
}

func TestChannelCannotWidenGuildTools(t *testing.T) {
	settings := mustSettings(t, `{
  channels: { discord: { guilds: { "323456789012345678": {
    tools: { allow: ["skill"] },
    channels: { "423456789012345678": { tools: { alsoAllow: ["message"] } } },
  } } } },
}`)
	agentDir := t.TempDir()
	rt := newRuntime(settings, selectedAgent{Workspace: t.TempDir()}, nil, agentDir, filepath.Join(agentDir, "auth.json"), nil, configDefaults(), nil, nil)
	route := rt.routeTools(inboundMessage{GuildID: "323456789012345678", ChannelID: "423456789012345678"})
	if route.allows("message") {
		t.Fatal("channel widened the guild tool policy")
	}
	if !route.allows("skill") {
		t.Fatal("guild tool policy was lost")
	}
}

func TestThreadUsesParentChannelPolicy(t *testing.T) {
	settings := mustSettings(t, `{
  channels: { discord: { guilds: { "323456789012345678": {
    channels: { "423456789012345678": { enabled: true } },
  } } } },
}`)
	policy := newAccessPolicy(settings)
	base := inboundMessage{GuildID: "323456789012345678", AuthorID: "123456789012345678"}
	thread := base
	thread.ChannelID, thread.ParentID, thread.IsThread = "523456789012345678", "423456789012345678", true
	if got := policy.admit(thread, true); !got.Allowed {
		t.Fatalf("thread parent denied: %s", got.Reason)
	}
	thread.ParentID = "623456789012345678"
	if got := policy.admit(thread, true); got.Allowed {
		t.Fatal("thread with an unlisted parent allowed")
	}
}

func TestGroupDMsAreDeniedWithoutOptIn(t *testing.T) {
	settings := mustSettings(t, `{ channels: { discord: { dmPolicy: "open", allowFrom: ["*"] } } }`)
	policy := newAccessPolicy(settings)
	if got := policy.admit(inboundMessage{AuthorID: "123456789012345678", ChannelID: "323456789012345678", IsGroupDM: true}, false); got.Allowed {
		t.Fatal("group DM was admitted without opt-in")
	}
}

func TestGroupDMAdmissionUsesChannelAllowlistAndSenderPolicy(t *testing.T) {
	settings := mustSettings(t, `{
  channels: { discord: {
    dmPolicy: "allowlist", allowFrom: ["123456789012345678"],
    dm: { groupEnabled: true, groupChannels: ["523456789012345678"] },
  } },
}`)
	policy := newAccessPolicy(settings)
	member := inboundMessage{
		AuthorID: "123456789012345678", ChannelID: "523456789012345678", IsGroupDM: true,
		GroupMembersKnown: true, GroupMemberIDs: []string{"123456789012345678"},
	}
	if got := policy.admit(member, false); !got.Allowed {
		t.Fatalf("allowed group DM denied: %+v", got)
	}
	stranger := member
	stranger.AuthorID = "999999999999999999"
	if got := policy.admit(stranger, false); got.Allowed {
		t.Fatal("non-allowlisted sender admitted to a group DM")
	}
	otherChannel := member
	otherChannel.ChannelID = "623456789012345678"
	if got := policy.admit(otherChannel, false); got.Allowed {
		t.Fatal("unlisted group channel admitted")
	}
	unknownMembers := member
	unknownMembers.GroupMembersKnown = false
	if got := policy.admit(unknownMembers, false); got.Allowed {
		t.Fatal("group DM with unknown membership admitted")
	}
	emptyMembers := member
	emptyMembers.GroupMemberIDs = nil
	if got := policy.admit(emptyMembers, false); got.Allowed {
		t.Fatal("group DM with empty membership admitted")
	}
	untrustedMember := member
	untrustedMember.GroupMemberIDs = []string{"123456789012345678", "999999999999999999"}
	if got := policy.admit(untrustedMember, false); got.Allowed {
		t.Fatal("group DM containing a non-allowlisted member admitted")
	}
}

func TestDMAndGroupDMSwitchesAreIndependent(t *testing.T) {
	settings := mustSettings(t, `{
  channels: { discord: {
    dmPolicy: "disabled",
    allowFrom: ["123456789012345678"],
    dm: { enabled: false, groupEnabled: true },
  } },
}`)
	policy := newAccessPolicy(settings)
	if got := policy.admit(inboundMessage{AuthorID: "123456789012345678", IsDM: true}, false); got.Allowed {
		t.Fatal("1:1 DM admitted with dm.enabled false")
	}
	group := inboundMessage{
		AuthorID: "123456789012345678", ChannelID: "523456789012345678", IsGroupDM: true,
		GroupMembersKnown: true, GroupMemberIDs: []string{"123456789012345678"},
	}
	if got := policy.admit(group, false); !got.Allowed {
		t.Fatalf("group DM blocked by disabled 1:1 policy: %s", got.Reason)
	}
}

func TestOwnerRequiresExplicitOwnerAllowFrom(t *testing.T) {
	settings := mustSettings(t, `{
  channels: { discord: { dmPolicy: "allowlist", allowFrom: ["223456789012345678", "323456789012345678"] } },
}`)
	policy := newAccessPolicy(settings)
	if len(policy.ownerAllowFrom) != 0 {
		t.Fatalf("allowlist bootstrapped an owner: %+v", policy.ownerAllowFrom)
	}
	if policy.isOwner("223456789012345678") || policy.isOwner("323456789012345678") {
		t.Fatal("allowlist entries became owners without ownerAllowFrom")
	}

	explicit := mustSettings(t, `{
  channels: { discord: { dmPolicy: "allowlist", allowFrom: ["223456789012345678"] } },
  commands: { ownerAllowFrom: ["323456789012345678"] },
}`)
	policy = newAccessPolicy(explicit)
	if !policy.isOwner("323456789012345678") || policy.isOwner("223456789012345678") {
		t.Fatal("explicit owner set is wrong")
	}

	wildcard := mustSettings(t, `{ channels: { discord: { dmPolicy: "open", allowFrom: ["*"] } } }`)
	if len(newAccessPolicy(wildcard).ownerAllowFrom) != 0 {
		t.Fatal("wildcard allowlist bootstrapped an owner")
	}

	if (&accessPolicy{ownerAllowFrom: map[string]bool{"": true}}).isOwner("") {
		t.Fatal("empty owner ID matched an empty author")
	}
}

func TestGroupDMRouteIsItsOwnSharedRoom(t *testing.T) {
	settings := mustSettings(t, `{ channels: { discord: {} } }`)
	agentDir := t.TempDir()
	rt := newRuntime(settings, selectedAgent{ID: "main", Workspace: t.TempDir()}, nil, agentDir, filepath.Join(agentDir, "auth.json"), nil, configDefaults(), nil, log.New(io.Discard, "", 0))
	rt.setBotID("123456789012345678")
	group := rt.routeKey(inboundMessage{AuthorID: "223456789012345678", ChannelID: "523456789012345678", IsGroupDM: true})
	dm := rt.routeKey(inboundMessage{AuthorID: "223456789012345678", ChannelID: "523456789012345678", IsDM: true})
	if group == dm || !strings.Contains(group, "groupdm:523456789012345678") {
		t.Fatalf("group key = %q, dm key = %q", group, dm)
	}
	if rt.isOwnerDM(inboundMessage{AuthorID: "123456789012345678", IsGroupDM: true}) {
		t.Fatal("group DM counted as a private owner DM")
	}
}
