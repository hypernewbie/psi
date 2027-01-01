package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/bwmarrin/discordgo"
	bolt "go.etcd.io/bbolt"
)

func TestNormalizeDiscord(t *testing.T) {
	botID := "999999999999999999"
	const guildID = "323456789012345678"
	const channelID = "423456789012345678"
	event := &discordgo.MessageCreate{Message: &discordgo.Message{
		ID:        "123456789012345678",
		GuildID:   guildID,
		ChannelID: channelID,
		Content:   "hello <@" + botID + ">",
		Author:    &discordgo.User{ID: "223456789012345678", Username: "Aster"},
		Member:    &discordgo.Member{Roles: []string{"623456789012345678"}},
		Mentions:  []*discordgo.User{{ID: botID}},
	}}
	msg := normalizeDiscord(event, botID)
	if !msg.MentionsBot || msg.FromSelf || msg.FromBot || msg.IsDM {
		t.Fatalf("normalized = %+v", msg)
	}
	if len(msg.RoleIDs) != 1 || msg.MessageID != event.ID {
		t.Fatalf("identity = %+v", msg)
	}
	event.MessageReference = &discordgo.MessageReference{MessageID: "723456789012345678"}
	event.ReferencedMessage = &discordgo.Message{Author: &discordgo.User{ID: botID}}
	if got := normalizeDiscord(event, botID); !got.RepliesToBot || got.ReferenceID != event.MessageReference.MessageID {
		t.Fatal("reply to the bot was not recognized")
	}
	event.Author.Bot = true
	if got := normalizeDiscord(event, botID); !got.FromBot {
		t.Fatal("bot author was not recognized")
	}
	event.WebhookID = "823456789012345678"
	if got := normalizeDiscord(event, botID); !got.FromWebhook {
		t.Fatal("webhook was not recognized")
	}
}

func TestDiscordDestinationRefreshesGroupMembership(t *testing.T) {
	session, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	const (
		botID     = "999999999999999999"
		alice     = "223456789012345678"
		bob       = "323456789012345678"
		channelID = "523456789012345678"
	)
	if err := session.State.ChannelAdd(&discordgo.Channel{
		ID: channelID, Type: discordgo.ChannelTypeGroupDM,
		Recipients: []*discordgo.User{{ID: alice}},
	}); err != nil {
		t.Fatal(err)
	}
	requests := 0
	session.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		if req.Method != http.MethodGet {
			return nil, fmt.Errorf("unexpected method %s", req.Method)
		}
		return jsonHTTPResponse(req, http.StatusOK, `{"id":"`+channelID+`","type":3,"recipients":[{"id":"`+alice+`"},{"id":"`+bob+`"},{"id":"`+botID+`"}]}`), nil
	})}
	msg := inboundMessage{ChannelID: channelID, AuthorID: alice}
	if !resolveDiscordDestination(context.Background(), session, &msg, botID) || !msg.IsGroupDM || msg.IsDM || !msg.GroupMembersKnown {
		t.Fatalf("normalized group DM = %+v", msg)
	}
	if requests != 1 {
		t.Fatalf("group DM refresh requests = %d", requests)
	}
	if len(msg.GroupMemberIDs) != 2 || !containsID(msg.GroupMemberIDs, alice) || !containsID(msg.GroupMemberIDs, bob) || containsID(msg.GroupMemberIDs, botID) {
		t.Fatalf("group members = %v", msg.GroupMemberIDs)
	}
	settings := mustSettings(t, `{ channels: { discord: {
  dmPolicy: "allowlist", allowFrom: ["`+alice+`"],
  dm: { groupEnabled: true },
} } }`)
	if got := newAccessPolicy(settings).admit(msg, false); got.Allowed {
		t.Fatal("group DM with an untrusted current member was admitted")
	}
}

func TestDiscordDestinationRejectsUnverifiedChannels(t *testing.T) {
	const channelID, guildID, senderID, botID = "523456789012345678", "623456789012345678", "223456789012345678", "999999999999999999"
	for _, tc := range []struct {
		name, guild, body string
		status            int
		cachedGroupDM     bool
	}{
		{name: "null DM metadata", status: http.StatusOK, body: `null`},
		{name: "different DM ID", status: http.StatusOK, body: `{"id":"` + senderID + `","type":1}`},
		{name: "thread with no parent", guild: guildID, status: http.StatusOK, body: `{"id":"` + channelID + `","guild_id":"` + guildID + `","type":11}`},
		{name: "unknown guild destination", guild: guildID, status: http.StatusNotFound, body: `{}`},
		{name: "group refresh fails", cachedGroupDM: true, status: http.StatusNotFound, body: `{}`},
		{name: "group refresh changes type", cachedGroupDM: true, status: http.StatusOK, body: `{"id":"` + channelID + `","type":1}`},
		{name: "group refresh rate limited", cachedGroupDM: true, status: http.StatusTooManyRequests, body: `{"retry_after":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session, err := discordgo.New("Bot test")
			if err != nil {
				t.Fatal(err)
			}
			if tc.cachedGroupDM {
				if err := session.State.ChannelAdd(&discordgo.Channel{
					ID: channelID, Type: discordgo.ChannelTypeGroupDM,
					Recipients: []*discordgo.User{{ID: senderID}},
				}); err != nil {
					t.Fatal(err)
				}
			}
			requests := 0
			session.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				if requests > 1 {
					return nil, fmt.Errorf("unexpected retry")
				}
				return jsonHTTPResponse(req, tc.status, tc.body), nil
			})}
			msg := inboundMessage{ChannelID: channelID, GuildID: tc.guild, AuthorID: senderID}
			if resolveDiscordDestination(context.Background(), session, &msg, botID) {
				t.Fatal("accepted an unverified destination")
			}
			if requests != 1 {
				t.Fatalf("channel lookup requests = %d, want 1", requests)
			}
		})
	}
}

func TestGuildChannelUsesItsOwnPolicyNotTheCategory(t *testing.T) {
	const guildID, channelID, categoryID = "623456789012345678", "523456789012345678", "423456789012345678"
	session, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	// Guild create can omit guild_id from its channel entries.
	if err := session.State.GuildAdd(&discordgo.Guild{ID: guildID, Channels: []*discordgo.Channel{{
		ID: channelID, ParentID: categoryID, Type: discordgo.ChannelTypeGuildText,
	}}}); err != nil {
		t.Fatal(err)
	}
	session.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("made a network request for a cached guild channel")
		return nil, nil
	})}
	settings := mustSettings(t, `{channels:{discord:{guilds:{"`+guildID+`":{
		channels:{"`+channelID+`":{enabled:false},"*":{enabled:true}}
	}}}}}`)
	msg := inboundMessage{GuildID: guildID, ChannelID: channelID, AuthorID: "223456789012345678"}
	if !resolveDiscordDestination(context.Background(), session, &msg, "999999999999999999") {
		t.Fatal("valid cached guild channel was not resolved")
	}
	if newAccessPolicy(settings).admit(msg, true).Allowed {
		t.Fatal("category replaced the channel's disabled rule")
	}
}

func TestStripBotMention(t *testing.T) {
	botID := "999999999999999999"
	for _, text := range []string{"<@" + botID + "> /new", "<@!" + botID + "> hello"} {
		if got := stripBotMention(text, botID); strings.Contains(got, botID) {
			t.Fatalf("mention survived: %q", got)
		}
	}
}

func TestSplitDiscordTextRespectsLimits(t *testing.T) {
	text := strings.Repeat("line\n", 40)
	chunks := splitDiscordText(text, 40, 5)
	if len(chunks) < 2 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	for _, chunk := range chunks {
		if len(chunk) > 40 {
			t.Fatalf("character limit exceeded: %q", chunk)
		}
		if strings.Count(chunk, "\n") > 4 {
			t.Fatalf("line limit exceeded: %q", chunk)
		}
	}
}

func TestSplitDiscordTextBalancesCodeFences(t *testing.T) {
	var b strings.Builder
	b.WriteString("before\n```go\n")
	for i := 0; i < 40; i++ {
		b.WriteString("fmt.Println(\"line\")\n")
	}
	b.WriteString("```\nafter")
	chunks := splitDiscordText(b.String(), 120, 17)
	if len(chunks) < 2 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	for i, chunk := range chunks {
		open := strings.Count(chunk, "```")
		if open%2 != 0 {
			t.Fatalf("chunk %d has an unbalanced fence: %q", i, chunk)
		}
	}
}

func TestSplitDiscordTextFenceMarkersStayWithinCharacterAndLineLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		text  string
		limit int
		lines int
	}{
		{
			name:  "ordinary fence",
			text:  "```go\n" + strings.Repeat("short line\n", 80) + "```",
			limit: 120,
			lines: 5,
		},
		{
			name:  "long fence opener",
			text:  "```" + strings.Repeat("x", 40) + "\n" + strings.Repeat("body\n", 20) + "```",
			limit: 80,
			lines: 5,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chunks := splitDiscordText(tc.text, tc.limit, tc.lines)
			if len(chunks) == 0 || len(chunks) > maxDiscordChunks {
				t.Fatalf("chunk count = %d", len(chunks))
			}
			for i, chunk := range chunks {
				if len(chunk) > tc.limit && chunk != "[truncated]" {
					t.Fatalf("chunk %d exceeds character limit: %d > %d", i, len(chunk), tc.limit)
				}
				if lines := strings.Count(chunk, "\n") + 1; lines > tc.lines {
					t.Fatalf("chunk %d exceeds line limit: %d > %d: %q", i, lines, tc.lines, chunk)
				}
			}
		})
	}
}

func TestSplitDiscordTextSkipsFenceBalancingWhenLimitsCannotFitMarkers(t *testing.T) {
	text := "```go\nalpha\nbeta\n```"
	for _, tc := range []struct {
		name  string
		limit int
		lines int
	}{
		{name: "character limit", limit: 8, lines: 5},
		{name: "line limit", limit: 100, lines: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chunks := splitDiscordText(text, tc.limit, tc.lines)
			for i, chunk := range chunks {
				if len(chunk) > tc.limit {
					t.Fatalf("chunk %d exceeds character limit: %q", i, chunk)
				}
				if lines := strings.Count(chunk, "\n") + 1; lines > tc.lines {
					t.Fatalf("chunk %d exceeds line limit: %d > %d", i, lines, tc.lines)
				}
			}
		})
	}
}

func TestSplitDiscordTextBoundsChunkCount(t *testing.T) {
	text := strings.Repeat("x", discordMaxChars*maxDiscordChunks+100)
	chunks := splitDiscordText(text, discordMaxChars, maxDiscordChunks)
	if len(chunks) > maxDiscordChunks {
		t.Fatalf("chunks = %d, limit = %d", len(chunks), maxDiscordChunks)
	}
}

func TestSplitDiscordTextMarksDroppedChunks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		text  string
		limit int
		lines int
	}{
		{"line limit", strings.Repeat("short line\n", 400), 2000, 17},
		{"byte budget", strings.Repeat("x", 40000), 2000, 17},
		{"small limit", strings.Repeat("x", 100), 2, 17},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chunks := splitDiscordText(tc.text, tc.limit, tc.lines)
			if len(chunks) == 0 || len(chunks) > maxDiscordChunks {
				t.Fatalf("chunk count = %d", len(chunks))
			}
			if !strings.HasSuffix(chunks[len(chunks)-1], "[truncated]") {
				t.Fatalf("missing truncation notice in %q", chunks[len(chunks)-1])
			}
			for i, chunk := range chunks {
				if len(chunk) > tc.limit && !(i == len(chunks)-1 && chunk == "[truncated]") {
					t.Fatalf("chunk exceeds character limit: %q", chunk)
				}
				if strings.Count(chunk, "\n") >= tc.lines {
					t.Fatalf("chunk exceeds line limit: %q", chunk)
				}
			}
		})
	}
}

func TestSplitDiscordTextMarksTruncationInsideFence(t *testing.T) {
	text := "```go\n" + strings.Repeat("line\n", 400) + "```"
	chunks := splitDiscordText(text, 2000, 5)
	if len(chunks) != maxDiscordChunks {
		t.Fatalf("chunk count = %d", len(chunks))
	}
	last := chunks[len(chunks)-1]
	if !strings.Contains(last, "[truncated]") || strings.Count(last, "```") != 2 {
		t.Fatalf("truncated fence = %q", last)
	}
}

func TestBalanceFencesKeepsAClosingFenceAtTheChunkStart(t *testing.T) {
	chunks := balanceFences([]string{"```go\ncode", "```\nafter"})
	if len(chunks) != 2 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	if got := strings.Count(chunks[1], "```"); got != 2 {
		t.Fatalf("reopened chunk has %d fences: %q", got, chunks[1])
	}
}

func TestNewDiscordTransportClampsLimits(t *testing.T) {
	settings := mustSettings(t, `{
  channels: { discord: {
    token: "test-token",
    historyLimit: 1000,
    textChunkLimit: 5000,
    maxLinesPerMessage: 1,
    replyToMode: "all",
    suppressEmbeds: false,
  } },
}`)
	transport, err := newDiscordTransport("test-token", settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer transport.session.Close()
	if transport.historyLimit != maxHistoryLimit || transport.textLimit != discordMaxChars {
		t.Fatalf("limits = %d, %d", transport.historyLimit, transport.textLimit)
	}
	if transport.maxLines != 1 || transport.replyToMode != "all" || transport.suppressEmbeds {
		t.Fatalf("transport = %+v", transport)
	}
}

func TestUnauthorizedCommandDoesNotAdmitAnEvent(t *testing.T) {
	// An open policy with no guild list admits the destination, not the command.
	const botID = "999999999999999999"
	settings := mustSettings(t, `{channels:{discord:{groupPolicy:"open"}},
		commands:{ownerAllowFrom:["123456789012345678"]}}`)
	rt := newGuildTestRuntime(t, settings, botID, "")
	channel := &discordgo.Channel{ID: "423456789012345678", GuildID: "323456789012345678", Type: discordgo.ChannelTypeGuildText}
	d, responses := newInteractionTransport(t, botID, channel)
	event := &discordgo.MessageCreate{Message: &discordgo.Message{
		ID: "523456789012345678", GuildID: channel.GuildID, ChannelID: channel.ID,
		Content:  "<@" + botID + "> /status",
		Author:   &discordgo.User{ID: "223456789012345678"},
		Mentions: []*discordgo.User{{ID: botID}},
	}}
	rt.handleDiscord(t.Context(), d, event)
	checkGuildEventReservation(t, rt.state, "")
	checkGuildNativeResponse(t, *responses, "")
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if len(rt.chats) != 0 {
		t.Errorf("unauthorized command created %d chats", len(rt.chats))
	}
}

func TestConversationBusyTracksAnActiveRun(t *testing.T) {
	chat := &conversation{}
	if chat.busy() {
		t.Fatal("idle conversation reported busy")
	}
	chat.running = true
	if !chat.busy() {
		t.Fatal("active conversation reported idle")
	}
	chat.running = false
	chat.runStop = func() {}
	if !chat.busy() {
		t.Fatal("cancellable run reported idle")
	}
}

func TestRouteKeySeparatesDMScopes(t *testing.T) {
	settings := mustSettings(t, `{ channels: { discord: {} }, session: { dmScope: "per-peer" } }`)
	agentDir := t.TempDir()
	rt := newRuntime(settings, selectedAgent{Workspace: t.TempDir()}, nil, agentDir, filepath.Join(agentDir, "auth.json"), nil, configDefaults(), nil, log.New(io.Discard, "", 0))
	if got := rt.routeKey(inboundMessage{IsDM: true, ChannelID: "1", AuthorID: "2"}); got != "dm:2" {
		t.Fatalf("per-peer key = %q", got)
	}
	rt.settings.Session.DMScope = "main"
	if got := rt.routeKey(inboundMessage{IsDM: true, ChannelID: "1", AuthorID: "2"}); got != "dm:main" {
		t.Fatalf("main key = %q", got)
	}
	rt.settings.Session.DMScope = "per-channel-peer"
	if got := rt.routeKey(inboundMessage{IsDM: true, ChannelID: "1", AuthorID: "2"}); got != "dm:1:2" {
		t.Fatalf("per-channel-peer key = %q", got)
	}
	if got := rt.routeKey(inboundMessage{GuildID: "3", ChannelID: "4"}); got != "guild:3:4" {
		t.Fatalf("guild key = %q", got)
	}
}

func TestRouteKeyIncludesBotAndAgent(t *testing.T) {
	rt := &runtime{agent: selectedAgent{ID: "main"}, botID: "123456789012345678"}
	if got := rt.routeKey(inboundMessage{GuildID: "3", ChannelID: "4"}); got != "123456789012345678:main:guild:3:4" {
		t.Fatalf("route key = %q", got)
	}
}

func TestTurnHistoryOmitsTheBotEcho(t *testing.T) {
	settings := mustSettings(t, `{ channels: { discord: { dmPolicy: "allowlist", allowFrom: ["223456789012345678"] } } }`)
	rt := &runtime{
		botID: "999999999999999999", discordHistory: 10, settings: settings, policy: newAccessPolicy(settings),
		logger: log.New(io.Discard, "", 0),
		transport: &recordingTransport{history: []historyMessage{
			{ID: "1", Author: "Aster", AuthorID: "223456789012345678", Text: "hello"},
			{ID: "2", Author: "Psionic", AuthorID: "999999999999999999", Text: "answer"},
		}},
	}
	got := rt.turnHistory(context.Background(), sourceTurn{message: inboundMessage{
		MessageID: "3", AuthorID: "223456789012345678", IsDM: true,
	}})
	if len(got) != 1 || got[0].Text != "hello" {
		t.Fatalf("history = %+v", got)
	}
}

func TestTurnHistoryAppliesContextVisibility(t *testing.T) {
	const botID = "999999999999999999"
	guildPolicy := `{ channels: { discord: {
  groupPolicy: "allowlist",
  guilds: { "323456789012345678": {
    users: ["223456789012345678", "444444444444444444"],
    channels: { "423456789012345678": { enabled: true, roles: ["623456789012345678"] } },
  } },
} } }`
	guildAll := strings.Replace(guildPolicy, `{ channels: { discord: {`, `{ channels: { discord: { contextVisibility: "all",`, 1)
	dmPolicy := `{ channels: { discord: { dmPolicy: "allowlist", allowFrom: ["123456789012345678"] } } }`
	groupPolicy := `{ channels: { discord: {
  dmPolicy: "allowlist", allowFrom: ["123456789012345678"],
  dm: { groupEnabled: true },
} } }`
	guildHistory := []historyMessage{
		{ID: "role", AuthorID: "444444444444444444", Text: "role"},
		{ID: "guild-only", AuthorID: "223456789012345678", Text: "guild only"},
		{ID: "stranger", AuthorID: "555555555555555555", Text: "stranger"},
		{ID: "bot", AuthorID: botID, Text: "bot"},
		{ID: "webhook", AuthorID: "666666666666666666", IsWebhook: true, Text: "webhook"},
	}
	dmHistory := []historyMessage{
		{ID: "alice", AuthorID: "123456789012345678", Text: "alice"},
		{ID: "bob", AuthorID: "555555555555555555", Text: "bob"},
		{ID: "bot", AuthorID: botID, Text: "bot"},
	}
	guildMsg := inboundMessage{
		MessageID: "current", GuildID: "323456789012345678", ChannelID: "423456789012345678",
		AuthorID: "444444444444444444", RoleIDs: []string{"623456789012345678"},
	}
	cases := []struct {
		name    string
		body    string
		msg     inboundMessage
		history []historyMessage
		roles   map[string][]string
		want    []string
	}{
		{name: "guild allowlist filters by guild and channel role", body: guildPolicy, msg: guildMsg, history: guildHistory,
			roles: map[string][]string{"444444444444444444": {"623456789012345678"}}, want: []string{"role"}},
		{name: "guild all preserves non-bot history", body: guildAll, msg: guildMsg, history: guildHistory, want: []string{"role", "guild-only", "stranger", "webhook"}},
		{name: "DM allowlist", body: dmPolicy, msg: inboundMessage{MessageID: "current", ChannelID: "323456789012345678", AuthorID: "123456789012345678", IsDM: true}, history: dmHistory, want: []string{"alice"}},
		{name: "group DM trusted list", body: groupPolicy, msg: inboundMessage{
			MessageID: "current", ChannelID: "523456789012345678", AuthorID: "123456789012345678", IsGroupDM: true,
			GroupMembersKnown: true, GroupMemberIDs: []string{"123456789012345678"},
		}, history: dmHistory, want: []string{"alice"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := mustSettings(t, tc.body)
			rt := &runtime{
				botID: botID, discordHistory: 10, settings: settings, policy: newAccessPolicy(settings),
				logger: log.New(io.Discard, "", 0), transport: &recordingTransport{history: tc.history, roles: tc.roles},
			}
			got := rt.turnHistory(context.Background(), sourceTurn{message: tc.msg})
			ids := make([]string, len(got))
			for i := range got {
				ids[i] = got[i].ID
			}
			if strings.Join(ids, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("history IDs = %v, want %v", ids, tc.want)
			}
		})
	}
}

func TestDiscordHistoryAndReferenceCarryAuthorMetadata(t *testing.T) {
	session, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	const (
		guildID   = "323456789012345678"
		channelID = "423456789012345678"
		userID    = "444444444444444444"
	)
	session.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/messages/ref"):
			return jsonHTTPResponse(req, http.StatusOK, `{"id":"ref","content":" quoted ","author":{"id":"`+userID+`","username":"Dana"},"guild_id":"`+guildID+`"}`), nil
		case strings.HasSuffix(req.URL.Path, "/messages"):
			return jsonHTTPResponse(req, http.StatusOK, `[
  {"id":"2","content":"hook","author":{"id":"555555555555555555","username":"Hook","bot":true},"webhook_id":"777777777777777777"},
  {"id":"1","content":" from rest ","author":{"id":"`+userID+`","username":"Dana"},"webhook_id":""},
  null
]`), nil
		default:
			return nil, fmt.Errorf("unexpected request path %s", req.URL.Path)
		}
	})}
	d := &discordTransport{session: session}
	history, err := d.readMessages(context.Background(), channelID, 10, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 {
		t.Fatalf("history = %+v", history)
	}
	byID := make(map[string]historyMessage, len(history))
	for _, message := range history {
		byID[message.ID] = message
	}
	if got := byID["1"]; got.AuthorID != userID || got.IsBot || got.IsWebhook || got.Text != "from rest" {
		t.Fatalf("REST history metadata = %+v", got)
	}
	if got := byID["2"]; !got.IsBot || !got.IsWebhook {
		t.Fatalf("REST webhook metadata = %+v", got)
	}
	ref, err := d.message(context.Background(), channelID, "ref")
	if err != nil {
		t.Fatal(err)
	}
	if ref.AuthorID != userID || ref.Text != "quoted" {
		t.Fatalf("reference metadata = %+v", ref)
	}
}

func TestDiscordHistoryRequiresCurrentRoleMembership(t *testing.T) {
	const (
		guildID = "323456789012345678"
		userID  = "444444444444444444"
		roleID  = "623456789012345678"
		trusted = "223456789012345678"
	)
	settings := mustSettings(t, `{ channels:{ discord:{ guilds:{"`+guildID+`":{users:["`+trusted+`"],roles:["`+roleID+`"]}} } } }`)
	currentMember := `{"user":{"id":"` + userID + `"},"roles":["` + roleID + `"]}`
	for _, tc := range []struct {
		name, body      string
		status          int
		cancelInRequest bool
		wantRoleHistory bool
	}{
		{name: "current role", status: http.StatusOK, body: currentMember, wantRoleHistory: true},
		{name: "revoked role", status: http.StatusOK, body: `{"user":{"id":"` + userID + `"},"roles":[]}`},
		{name: "null member", status: http.StatusOK, body: `null`},
		{name: "invalid JSON", status: http.StatusOK, body: `{`},
		{name: "different member", status: http.StatusOK, body: `{"user":{"id":"` + trusted + `"},"roles":["` + roleID + `"]}`},
		{name: "rate limit", status: http.StatusTooManyRequests, body: `{"retry_after":0}`},
		{name: "canceled request", status: http.StatusOK, body: currentMember, cancelInRequest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session, err := discordgo.New("Bot test")
			if err != nil {
				t.Fatal(err)
			}
			// The gateway snapshot still grants the role in every case.
			if err := session.State.GuildAdd(&discordgo.Guild{ID: guildID, Members: []*discordgo.Member{{
				User: &discordgo.User{ID: userID}, Roles: []string{roleID},
			}}}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			requests := 0
			session.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				if requests > 1 || !strings.HasSuffix(req.URL.Path, "/guilds/"+guildID+"/members/"+userID) {
					return nil, fmt.Errorf("unexpected member request: %s", req.URL.Path)
				}
				if tc.cancelInRequest {
					cancel()
					if req.Context().Err() == nil {
						t.Error("member request did not inherit cancellation")
					}
				}
				return jsonHTTPResponse(req, tc.status, tc.body), nil
			})}
			rt := &runtime{policy: newAccessPolicy(settings), transport: &discordTransport{session: session}}
			got := rt.filterTurnHistory(ctx, inboundMessage{GuildID: guildID}, []historyMessage{
				{ID: "role-1", AuthorID: userID}, {ID: "role-2", AuthorID: userID}, {ID: "trusted", AuthorID: trusted},
			})
			want := 1
			if tc.wantRoleHistory {
				want = 3
			}
			if len(got) != want || got[len(got)-1].ID != "trusted" || requests != 1 {
				t.Fatalf("filtered history = %+v, want %d messages ending with trusted; member requests = %d, want 1", got, want, requests)
			}
		})
	}
}

func TestUnverifiedDiscordDestinationDoesNotAdmitEvents(t *testing.T) {
	const botID, sender, channel, message, interaction = "999999999999999999", "123456789012345678", "323456789012345678", "423456789012345678", "523456789012345678"
	state, err := openState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer state.close()
	settings := mustSettings(t, `{ channels:{ discord:{ dmPolicy:"open",allowFrom:["*"] } }, commands:{ ownerAllowFrom:["`+sender+`"] } }`)
	d, _ := newInteractionTransport(t, botID)
	d.session.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || !strings.HasSuffix(req.URL.Path, "/channels/"+channel) {
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
			return nil, fmt.Errorf("unexpected request")
		}
		return jsonHTTPResponse(req, http.StatusOK, `{"id":"`+channel+`"}`), nil
	})}
	rt := &runtime{settings: settings, policy: newAccessPolicy(settings), state: state, logger: d.logger}
	ctx := context.Background()
	rt.handleDiscord(ctx, d, &discordgo.MessageCreate{Message: &discordgo.Message{
		ID: message, ChannelID: channel, Author: &discordgo.User{ID: sender}, Content: "hello",
	}})
	rt.handleInteraction(ctx, d, interactionEvent(interaction, channel, "", sender))
	for _, key := range []string{botID + "\x00" + message, botID + "\x00interaction:" + interaction} {
		if admitted, err := state.admitEvent(key, time.Now()); err != nil || !admitted {
			t.Fatalf("unverified event touched admission state: admitted=%v err=%v", admitted, err)
		}
	}
}

func TestDeniedInteractionsGetNoResponse(t *testing.T) {
	const (
		botID = "999999999999999999"
		owner = "123456789012345678"
		other = "223456789012345678"
	)
	dmChannel := &discordgo.Channel{ID: "323456789012345678", Type: discordgo.ChannelTypeDM}
	guildChannel := &discordgo.Channel{ID: "423456789012345678", GuildID: "523456789012345678", Type: discordgo.ChannelTypeGuildText}
	cases := []struct {
		name    string
		body    string
		channel *discordgo.Channel
		guildID string
		userID  string
	}{
		{
			name: "outsider DM",
			body: `{ channels: { discord: { dmPolicy: "allowlist", allowFrom: ["` + owner + `"] } },
  commands: { ownerAllowFrom: ["` + owner + `"] } }`,
			channel: dmChannel, userID: other,
		},
		{
			name: "disabled personal DM",
			body: `{ channels: { discord: { dmPolicy: "open", allowFrom: ["*"], dm: { enabled: false } } },
  commands: { ownerAllowFrom: ["` + owner + `"] } }`,
			channel: dmChannel, userID: other,
		},
		{
			name: "native commands disabled",
			body: `{ channels: { discord: { dmPolicy: "allowlist", allowFrom: ["` + owner + `"] } },
  commands: { ownerAllowFrom: ["` + owner + `"], native: false } }`,
			channel: dmChannel, userID: owner,
		},
		{
			name:    "guild not allowed",
			body:    `{ channels: { discord: { groupPolicy: "allowlist" } } }`,
			channel: guildChannel, guildID: guildChannel.GuildID, userID: owner,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := mustSettings(t, tc.body)
			rt := &runtime{settings: settings, policy: newAccessPolicy(settings), logger: log.New(io.Discard, "", 0)}
			d, responses := newInteractionTransport(t, botID, tc.channel)
			rt.handleInteraction(context.Background(), d, interactionEvent("623456789012345678", tc.channel.ID, tc.guildID, tc.userID))
			if len(*responses) != 0 {
				t.Fatalf("denied interaction responded: %+v", *responses)
			}
		})
	}
}

func TestAdmittedNonOwnerInteractionGetsFixedDenial(t *testing.T) {
	settings := mustSettings(t, `{ channels: { discord: { dmPolicy: "allowlist", allowFrom: ["223456789012345678"] } },
  commands: { ownerAllowFrom: ["123456789012345678"] } }`)
	rt := &runtime{settings: settings, policy: newAccessPolicy(settings), logger: log.New(io.Discard, "", 0)}
	d, responses := newInteractionTransport(t, "999999999999999999", &discordgo.Channel{
		ID: "323456789012345678", Type: discordgo.ChannelTypeDM,
	})
	rt.handleInteraction(context.Background(), d, interactionEvent("623456789012345678", "323456789012345678", "", "223456789012345678"))
	checkGuildNativeResponse(t, *responses, "Not authorized.")
}

func newGuildTestRuntime(t *testing.T, settings *fileSettings, botID, wantReply string) *runtime {
	t.Helper()
	state, err := openState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := state.close(); err != nil {
			t.Error(err)
		}
	})
	agentDir := t.TempDir()
	tr := &recordingTransport{}
	factory := &fakeFactory{}
	rt := newRuntime(settings, selectedAgent{Workspace: t.TempDir(), Model: "demo/large-model"}, nil,
		agentDir, filepath.Join(agentDir, "auth.json"), state, configDefaults(), tr, log.New(io.Discard, "", 0))
	rt.clients = factory.build
	// The status report reads the model's context window from the catalogue.
	rt.models = testModels(t)
	rt.setBotID(botID)
	t.Cleanup(func() {
		rt.close()
		var want []string
		if wantReply != "" {
			want = []string{wantReply}
		}
		if got := tr.messages(); !slices.Equal(got, want) {
			t.Errorf("ordinary replies = %q, want %q", got, want)
		}
		if len(tr.typing) != 0 || len(factory.fakes) != 0 {
			t.Errorf("unexpected work: %d typing indicators, %d provider builds", len(tr.typing), len(factory.fakes))
		}
	})
	return rt
}

func checkGuildEventReservation(t *testing.T, state *stateStore, wantKey string) {
	t.Helper()
	if err := state.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(eventsBucket)
		if bucket == nil {
			return fmt.Errorf("missing events bucket")
		}
		cursor := bucket.Cursor()
		key, _ := cursor.First()
		if string(key) != wantKey {
			return fmt.Errorf("event reservation = %q, want %q", key, wantKey)
		}
		if extra, _ := cursor.Next(); extra != nil {
			return fmt.Errorf("unexpected additional event reservation %q", extra)
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
}

func seedGuildTestChat(ctx context.Context, rt *runtime, route inboundMessage) *conversation {
	key := rt.routeKey(route)
	// Keep production capacity so a duplicate dispatch fits. No worker drains it.
	chat := &conversation{key: key, rt: rt, turns: make(chan sourceTurn, conversationQueue)}
	chat.ctx, chat.cancel = context.WithCancel(ctx)
	rt.chats[key] = chat
	return chat
}

func checkGuildTestChat(t *testing.T, chat *conversation) {
	t.Helper()
	chat.rt.mu.Lock()
	unchanged := len(chat.rt.chats) == 1 && chat.rt.chats[chat.key] == chat
	chat.rt.mu.Unlock()
	if !unchanged {
		t.Error("handler changed the seeded chat map")
	}
	// Even /stop must leave the conversation alive for later turns.
	if err := chat.ctx.Err(); err != nil {
		t.Errorf("handler cancelled the conversation: %v", err)
	}
}

// An empty event ID means no turn should be queued.
func checkGuildTestTurn(t *testing.T, chat *conversation, wantID, wantText string) sourceTurn {
	t.Helper()
	select {
	case turn := <-chat.turns:
		if wantID == "" || turn.message.MessageID != wantID || turn.text != wantText {
			t.Errorf("queued turn: id=%q text=%q, want id=%q text=%q", turn.message.MessageID, turn.text, wantID, wantText)
		}
		if extra := len(chat.turns); extra != 0 {
			t.Errorf("extra turns queued after event %q: %d", turn.message.MessageID, extra)
		}
		return turn
	default:
		if wantID != "" {
			t.Errorf("no turn queued, want event %s", wantID)
		}
		return sourceTurn{}
	}
}

// The worker rechecks ownership and uses the queued destination for replies.
func checkGuildQueuedRoute(t *testing.T, turn sourceTurn, route inboundMessage, wantReplyTo string) {
	t.Helper()
	msg := turn.message
	if msg.AuthorID != route.AuthorID || msg.GuildID != route.GuildID || msg.ChannelID != route.ChannelID {
		t.Errorf("queued author/guild/channel = %q/%q/%q, want %q/%q/%q",
			msg.AuthorID, msg.GuildID, msg.ChannelID, route.AuthorID, route.GuildID, route.ChannelID)
	}
	if turn.replyTo != wantReplyTo {
		t.Errorf("queued reply target = %q, want %q", turn.replyTo, wantReplyTo)
	}
}

const guildTestStatus = "**Context:** 128k token window\n" +
	"**Model:** demo/large-model\n" +
	"New chat — send a message to start."

func checkGuildNativeResponse(t *testing.T, responses []discordgo.InteractionResponse, want string) {
	t.Helper()
	if want == "" {
		if len(responses) != 0 {
			t.Errorf("unexpected native responses: %+v", responses)
		}
		return
	}
	if len(responses) != 1 {
		t.Errorf("native responses = %+v, want one ephemeral reply %q", responses, want)
		return
	}
	if responses[0].Type != discordgo.InteractionResponseChannelMessageWithSource {
		t.Errorf("native response type = %v, want a channel message with source", responses[0].Type)
	}
	data := responses[0].Data
	if data == nil || data.Flags != discordgo.MessageFlagsEphemeral || data.Content != want {
		t.Errorf("expected an ephemeral native reply with content %q", want)
		return
	}
	// A fixed denial must not carry extra information outside the text.
	if len(data.Embeds) != 0 || len(data.Components) != 0 || data.Attachments != nil || data.Poll != nil || data.TTS {
		t.Errorf("expected a text-only native reply %q", want)
	}
}

// Native /status starts without a seeded chat. Only admission creates one.
func checkGuildStatusChat(t *testing.T, rt *runtime, route inboundMessage, admitted bool) {
	t.Helper()
	key := rt.routeKey(route)
	rt.mu.Lock()
	chatCount, routeCreated := len(rt.chats), rt.chats[key] != nil
	rt.mu.Unlock()
	if admitted {
		if chatCount != 1 || !routeCreated {
			t.Errorf("status admission: chats=%d route created=%v", chatCount, routeCreated)
		}
	} else if chatCount != 0 {
		t.Errorf("denied interaction created %d chats", chatCount)
	}
}

func TestGuildBoundary(t *testing.T) {
	const (
		botID         = "999999999999999999"
		ownerID       = "123456789012345678"
		guildA        = "223456789012345678"
		guildB        = "323456789012345678"
		channelID     = "423456789012345678"
		messageID     = "523456789012345678"
		interactionID = "623456789012345678"
		historyID     = "723456789012345678"
		text          = "hello"
	)
	route := inboundMessage{GuildID: guildB, ChannelID: channelID, AuthorID: ownerID}
	ctx := context.Background()
	messageEvent := func() *discordgo.MessageCreate {
		return &discordgo.MessageCreate{Message: &discordgo.Message{
			ID: messageID, GuildID: guildB, ChannelID: channelID,
			Author: &discordgo.User{ID: ownerID}, Mentions: []*discordgo.User{{ID: botID}},
			Content: "<@" + botID + "> " + text,
		}}
	}
	newFixture := func(t *testing.T, settings *fileSettings) (*runtime, *discordTransport, *[]discordgo.InteractionResponse) {
		t.Helper()
		rt := newGuildTestRuntime(t, settings, botID, "")
		d, responses := newInteractionTransport(t, botID, &discordgo.Channel{
			ID: channelID, GuildID: guildB, Type: discordgo.ChannelTypeGuildText,
		})
		return rt, d, responses
	}
	cases := []struct {
		name        string
		guilds      string
		allowed     bool
		skipHistory bool
	}{
		{name: "unlisted", guilds: `{"` + guildA + `":{}}`},
		{name: "empty", guilds: `{}`, allowed: true},
		{name: "exact", guilds: `{"` + guildB + `":{}}`, allowed: true},
		{name: "wildcard", guilds: `{"*":{}}`, allowed: true},
		{name: "exact disabled", guilds: `{"` + guildB + `":{enabled:false},"*":{}}`, skipHistory: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := mustSettings(t, `{commands:{ownerAllowFrom:["`+ownerID+`"],native:true},
				channels:{discord:{groupPolicy:"open",guilds:`+tc.guilds+`}}}`)
			t.Run("message", func(t *testing.T) {
				rt, d, responses := newFixture(t, settings)
				chat := seedGuildTestChat(ctx, rt, route)
				rt.handleDiscord(ctx, d, messageEvent())
				checkGuildTestChat(t, chat)
				checkGuildNativeResponse(t, *responses, "")
				if tc.allowed {
					turn := checkGuildTestTurn(t, chat, messageID, text)
					checkGuildQueuedRoute(t, turn, route, messageID)
					checkGuildEventReservation(t, rt.state, botID+"\x00"+messageID)
				} else {
					checkGuildTestTurn(t, chat, "", "")
					checkGuildEventReservation(t, rt.state, "")
				}
			})
			if tc.name == "unlisted" {
				t.Run("message without chat", func(t *testing.T) {
					rt, d, responses := newFixture(t, settings)
					rt.handleDiscord(ctx, d, messageEvent())
					rt.mu.Lock()
					chatCount := len(rt.chats)
					rt.mu.Unlock()
					if chatCount != 0 || len(*responses) != 0 {
						t.Errorf("denied message created %d chats or responded: %+v", chatCount, *responses)
					}
					checkGuildEventReservation(t, rt.state, "")
				})
			}
			t.Run("native interaction", func(t *testing.T) {
				rt, d, responses := newFixture(t, settings)
				rt.handleInteraction(ctx, d, interactionEvent(interactionID, channelID, guildB, ownerID))
				checkGuildStatusChat(t, rt, route, tc.allowed)
				if tc.allowed {
					checkGuildNativeResponse(t, *responses, guildTestStatus)
					checkGuildEventReservation(t, rt.state, botID+"\x00interaction:"+interactionID)
				} else {
					checkGuildNativeResponse(t, *responses, "")
					checkGuildEventReservation(t, rt.state, "")
				}
			})
			// The filter checks authors, not whether a matched guild is enabled.
			if !tc.skipHistory {
				t.Run("filtered history", func(t *testing.T) {
					rt, _, _ := newFixture(t, settings)
					got := rt.filterTurnHistory(ctx, route, []historyMessage{{ID: historyID, AuthorID: ownerID, Text: text}})
					if tc.allowed && (len(got) != 1 || got[0].ID != historyID) || !tc.allowed && len(got) != 0 {
						t.Errorf("filtered history = %+v (want retained=%v)", got, tc.allowed)
					}
				})
			}
		})
	}
}

func TestAccessInvariantControls(t *testing.T) {
	const (
		botID         = "999999999999999999"
		senderID      = "123456789012345678"
		otherUserID   = "223456789012345678"
		guildA        = "323456789012345678"
		guildB        = "423456789012345678"
		channelID     = "523456789012345678"
		messageID     = "623456789012345678"
		interactionID = "723456789012345678"
	)
	ctx := context.Background()
	route := inboundMessage{GuildID: guildB, ChannelID: channelID, AuthorID: senderID}
	type accessCase struct {
		name, guild, owners, nativeDenial string
		admitted, nativeDisabled          bool
	}
	fixture := func(t *testing.T, tc accessCase, wantReply string) (*conversation, *discordTransport, *[]discordgo.InteractionResponse) {
		t.Helper()
		settings := mustSettings(t, fmt.Sprintf(`{commands:{ownerAllowFrom:%s,native:%t},
			channels:{discord:{groupPolicy:"open",guilds:{%q:{}}}}}`, tc.owners, !tc.nativeDisabled, tc.guild))
		rt := newGuildTestRuntime(t, settings, botID, wantReply)
		d, responses := newInteractionTransport(t, botID, &discordgo.Channel{
			ID: channelID, GuildID: guildB, Type: discordgo.ChannelTypeGuildText,
		})
		return seedGuildTestChat(ctx, rt, route), d, responses
	}
	seedActiveRun := func(t *testing.T, chat *conversation, wantStop bool) {
		t.Helper()
		cancelled := 0
		chat.running = true
		chat.runStop = func() { cancelled++ }
		// Registered after the runtime cleanup, so this runs before shutdown.
		t.Cleanup(func() {
			if wantStop {
				if cancelled != 1 {
					t.Errorf("cancellations = %d, want 1", cancelled)
				}
				return
			}
			if cancelled != 0 || !chat.running || chat.runStop == nil {
				t.Errorf("denied event disrupted the active run (cancellations = %d)", cancelled)
			}
		})
	}
	runMessage := func(t *testing.T, tc accessCase, text string, attachment *discordgo.MessageAttachment, stop bool) {
		t.Helper()
		wantReply := ""
		if tc.admitted && stop {
			wantReply = "✅ Stopped."
		}
		chat, d, responses := fixture(t, tc, wantReply)
		if !tc.admitted || stop {
			seedActiveRun(t, chat, tc.admitted && stop)
		}
		event := &discordgo.MessageCreate{Message: &discordgo.Message{
			ID: messageID, GuildID: guildB, ChannelID: channelID, Author: &discordgo.User{ID: senderID},
			Content: "  <@" + botID + ">  " + text + "  ", Mentions: []*discordgo.User{{ID: botID}},
		}}
		if attachment != nil {
			event.Content, event.Mentions = "", nil
			event.Attachments = []*discordgo.MessageAttachment{attachment}
			event.ReferencedMessage = &discordgo.Message{Author: &discordgo.User{ID: botID}}
		}
		chat.rt.handleDiscord(ctx, d, event)
		checkGuildTestChat(t, chat)
		checkGuildNativeResponse(t, *responses, "")
		if !tc.admitted {
			checkGuildEventReservation(t, chat.rt.state, "")
			checkGuildTestTurn(t, chat, "", "")
			return
		}
		checkGuildEventReservation(t, chat.rt.state, botID+"\x00"+messageID)
		if stop {
			checkGuildTestTurn(t, chat, "", "")
			return
		}
		turn := checkGuildTestTurn(t, chat, messageID, text)
		checkGuildQueuedRoute(t, turn, route, messageID)
		if attachment != nil && (len(turn.attachments) != 1 || turn.attachments[0].Name != attachment.Filename) {
			t.Errorf("queued attachments = %+v, want %q", turn.attachments, attachment.Filename)
		}
	}
	type controlCase struct{ command, modelRef string }
	runNative := func(t *testing.T, tc accessCase, control controlCase, active bool) {
		t.Helper()
		command, modelRef := control.command, control.modelRef
		chat, d, responses := fixture(t, tc, "")
		if active {
			seedActiveRun(t, chat, tc.admitted && command == "stop")
		}
		event := interactionEvent(interactionID, channelID, guildB, senderID)
		data := discordgo.ApplicationCommandInteractionData{Name: command}
		commandText := "/" + command
		if modelRef != "" {
			data.Options = []*discordgo.ApplicationCommandInteractionDataOption{{
				Name: "model", Type: discordgo.ApplicationCommandOptionString, Value: modelRef,
			}}
			commandText += " " + modelRef
		}
		event.Data = data
		chat.rt.handleInteraction(ctx, d, event)
		checkGuildTestChat(t, chat)
		if !tc.admitted {
			checkGuildEventReservation(t, chat.rt.state, "")
			checkGuildTestTurn(t, chat, "", "")
			checkGuildNativeResponse(t, *responses, tc.nativeDenial)
			return
		}
		checkGuildEventReservation(t, chat.rt.state, botID+"\x00interaction:"+interactionID)
		switch command {
		case "stop":
			checkGuildTestTurn(t, chat, "", "")
			checkGuildNativeResponse(t, *responses, "Stopped.")
		case "status":
			checkGuildTestTurn(t, chat, "", "")
			checkGuildNativeResponse(t, *responses, guildTestStatus)
		default:
			turn := checkGuildTestTurn(t, chat, interactionID, commandText)
			// An interaction ID is not a Discord message reference.
			checkGuildQueuedRoute(t, turn, route, "")
			checkGuildNativeResponse(t, *responses, "Queued.")
		}
	}
	owner, nonOwner := fmt.Sprintf(`[%q]`, senderID), fmt.Sprintf(`[%q]`, otherUserID)
	unlistedOwner := accessCase{name: "owner outside guild list", guild: guildA, owners: owner}
	listedOwner := accessCase{name: "owner in listed guild", guild: guildB, owners: owner, admitted: true}
	listedNonOwner := accessCase{name: "non-owner in listed guild", guild: guildB, owners: nonOwner, nativeDenial: "Not authorized."}
	status := controlCase{command: "status"}
	for _, control := range []controlCase{
		{command: "new"}, {command: "reset"}, {command: "stop"}, status,
		{command: "model", modelRef: "demo/small-model"}, {command: "model"}, {command: "compact"},
	} {
		command := control.command
		name := command
		if command == "model" && control.modelRef == "" {
			name = "model without argument"
		}
		t.Run(name, func(t *testing.T) {
			text := "/" + strings.ToUpper(command[:1]) + command[1:]
			if control.modelRef != "" {
				text += "   " + control.modelRef
			}
			for _, tc := range []accessCase{unlistedOwner, listedOwner, listedNonOwner} {
				t.Run(tc.name, func(t *testing.T) {
					t.Run("text", func(t *testing.T) {
						runMessage(t, tc, text, nil, command == "stop")
					})
					t.Run("native", func(t *testing.T) {
						active := !tc.admitted || command == "stop"
						runNative(t, tc, control, active)
					})
					// A busy chat independently blocks native new and reset. Check
					// denial on an idle chat too, just as for the allowed owner.
					if !tc.admitted && (command == "new" || command == "reset") {
						t.Run("native idle", func(t *testing.T) {
							runNative(t, tc, control, false)
						})
					}
				})
			}
		})
	}
	t.Run("denied native stop preserves pending text command", func(t *testing.T) {
		chat, d, responses := fixture(t, listedOwner, "")
		seedActiveRun(t, chat, false)
		chat.rt.handleDiscord(ctx, d, &discordgo.MessageCreate{Message: &discordgo.Message{
			ID: messageID, GuildID: guildB, ChannelID: channelID, Author: &discordgo.User{ID: senderID},
			Content: "<@" + botID + "> /status", Mentions: []*discordgo.User{{ID: botID}},
		}})
		if len(chat.turns) != 1 {
			t.Fatal("expected one pending owner command before the stop")
		}

		// The two senders share a guild channel and therefore a conversation.
		stop := interactionEvent(interactionID, channelID, guildB, otherUserID)
		stop.Data = discordgo.ApplicationCommandInteractionData{Name: "stop"}
		chat.rt.handleInteraction(ctx, d, stop)
		checkGuildNativeResponse(t, *responses, "Not authorized.")
		checkGuildTestChat(t, chat)
		checkGuildEventReservation(t, chat.rt.state, botID+"\x00"+messageID)
		turn := checkGuildTestTurn(t, chat, messageID, "/status")
		checkGuildQueuedRoute(t, turn, route, messageID)
	})
	t.Run("stop with native commands disabled", func(t *testing.T) {
		t.Run("native owner", func(t *testing.T) {
			tc := accessCase{guild: guildB, owners: owner, nativeDisabled: true}
			runNative(t, tc, controlCase{command: "stop"}, true)
		})
		t.Run("text owner", func(t *testing.T) {
			tc := accessCase{guild: guildB, owners: owner, nativeDisabled: true, admitted: true}
			runMessage(t, tc, "/stop", nil, true)
		})
		t.Run("text non-owner", func(t *testing.T) {
			tc := accessCase{guild: guildB, owners: nonOwner, nativeDisabled: true}
			runMessage(t, tc, "/stop", nil, true)
		})
	})
	t.Run("redelivered stop after lost callback response", func(t *testing.T) {
		chat, d, responses := fixture(t, listedOwner, "")
		event := interactionEvent(interactionID, channelID, guildB, senderID)
		event.Data = discordgo.ApplicationCommandInteractionData{Name: "stop"}
		// Discord receives the callback, but the client never gets its response.
		recorder := d.session.Client.Transport
		d.session.Client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := recorder.RoundTrip(req)
			if err != nil {
				return nil, err
			}
			resp.Body.Close()
			return nil, io.ErrUnexpectedEOF
		})
		seedActiveRun(t, chat, true)
		chat.rt.handleInteraction(ctx, d, event)
		checkGuildNativeResponse(t, *responses, "Stopped.")
		checkGuildEventReservation(t, chat.rt.state, botID+"\x00interaction:"+interactionID)

		// A later run on the same route must survive redelivery of the old stop.
		d.session.Client.Transport = recorder
		beforeReplay := len(*responses)
		seedActiveRun(t, chat, false)
		chat.rt.handleInteraction(ctx, d, event)
		checkGuildNativeResponse(t, (*responses)[beforeReplay:], "Already handled.")
		checkGuildTestChat(t, chat)
		checkGuildTestTurn(t, chat, "", "")
	})
	t.Run("status without owners", func(t *testing.T) {
		tc := accessCase{guild: guildB, owners: `[]`, nativeDenial: "Not authorized."}
		runMessage(t, tc, "/status", nil, false)
		runNative(t, tc, status, true)
	})
	t.Run("non-owner status outside guild list", func(t *testing.T) {
		tc := accessCase{guild: guildA, owners: nonOwner}
		runMessage(t, tc, "/status", nil, false)
		runNative(t, tc, status, true)
	})
	t.Run("reset with extra argument is chat", func(t *testing.T) {
		tc := accessCase{guild: guildB, owners: nonOwner, admitted: true}
		runMessage(t, tc, "/reset now", nil, false)
	})
	attachment := &discordgo.MessageAttachment{Filename: "note.txt", ContentType: "text/plain", Size: 4}
	t.Run("attachment reply in listed guild", func(t *testing.T) {
		runMessage(t, listedOwner, "", attachment, false)
	})
	t.Run("attachment reply outside guild list", func(t *testing.T) {
		runMessage(t, unlistedOwner, "", attachment, false)
	})
}

func TestAccessInvariantRecovery(t *testing.T) {
	const (
		botID         = "999999999999999999"
		ownerID       = "123456789012345678"
		guildID       = "223456789012345678"
		channelID     = "323456789012345678"
		messageID     = "423456789012345678"
		interactionID = "523456789012345678"
		otherChannel  = "623456789012345678"
		text          = "hello"
	)
	settings := mustSettings(t, fmt.Sprintf(`{commands:{ownerAllowFrom:[%q],native:true},
		channels:{discord:{groupPolicy:"open",guilds:{%q:{}}}}}`, ownerID, guildID))
	route := inboundMessage{GuildID: guildID, ChannelID: channelID, AuthorID: ownerID}
	channelURL := discordgo.EndpointChannel(channelID)
	callbackURL := discordgo.EndpointInteractionResponse(interactionID, testInteractionToken)
	channelJSON := fmt.Sprintf(`{"id":%q,"guild_id":%q,"type":%d}`, channelID, guildID, discordgo.ChannelTypeGuildText)
	run := func(t *testing.T, native bool) {
		for _, tc := range []struct {
			name, body            string
			status                int
			transportErr, bodyErr error
			cancelInRequest       bool
			cancelBeforeDispatch  bool
			lookupOnRedelivery    bool
			wantAdmission         bool
		}{
			{name: "success", status: http.StatusOK, body: channelJSON, wantAdmission: true},
			// Exercise a second lookup on the same session after a transport failure.
			{name: "transport error", transportErr: fmt.Errorf("metadata transport failed"), lookupOnRedelivery: true},
			// A rate limit must not trigger an inline retry or consume the event.
			{name: "rate limited", status: http.StatusTooManyRequests, body: `{"retry_after":0}`, lookupOnRedelivery: true},
			// A connection can fail after delivering a complete JSON object.
			{name: "body read error", status: http.StatusOK, body: channelJSON, bodyErr: io.ErrUnexpectedEOF},
			// A valid channel body must not override an HTTP failure.
			{name: "forbidden", status: http.StatusForbidden, body: channelJSON},
			// A truncated response is invalid even if its first object is complete.
			{name: "trailing invalid JSON", status: http.StatusOK, body: channelJSON + ` {`},
			// Both a type error and an absent field can leave matching IDs
			// and a zero value for type, which would otherwise mean guild text.
			{name: "invalid channel type", status: http.StatusOK, body: fmt.Sprintf(`{"id":%q,"guild_id":%q,"type":"invalid"}`, channelID, guildID)},
			{name: "missing channel type", status: http.StatusOK, body: fmt.Sprintf(`{"id":%q,"guild_id":%q}`, channelID, guildID)},
			// Unlike a cached gateway channel, a fresh lookup must identify the guild.
			{name: "missing guild ID", status: http.StatusOK, body: fmt.Sprintf(`{"id":%q,"type":%d}`, channelID, discordgo.ChannelTypeGuildText)},
			// A verified guild does not make metadata for a different channel valid.
			{name: "different channel ID", status: http.StatusOK, body: fmt.Sprintf(`{"id":%q,"guild_id":%q,"type":%d}`, otherChannel, guildID, discordgo.ChannelTypeGuildText)},
			{name: "cancelled", status: http.StatusOK, body: channelJSON, cancelInRequest: true},
			{name: "already cancelled with cached channel", cancelBeforeDispatch: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rt := newGuildTestRuntime(t, settings, botID, "")
				var chat *conversation
				if !native {
					chat = seedGuildTestChat(context.Background(), rt, route)
				}
				checkAdmission := func(t *testing.T, responses []discordgo.InteractionResponse, admitted bool) {
					t.Helper()
					wantKey, wantReply := "", ""
					if native {
						checkGuildStatusChat(t, rt, route, admitted)
						if admitted {
							wantKey, wantReply = botID+"\x00interaction:"+interactionID, guildTestStatus
						}
					} else {
						checkGuildTestChat(t, chat)
						if admitted {
							wantKey = botID + "\x00" + messageID
							turn := checkGuildTestTurn(t, chat, messageID, text)
							checkGuildQueuedRoute(t, turn, route, messageID)
						} else {
							checkGuildTestTurn(t, chat, "", "")
						}
					}
					checkGuildNativeResponse(t, responses, wantReply)
					checkGuildEventReservation(t, rt.state, wantKey)
				}

				var d *discordTransport
				var responses *[]discordgo.InteractionResponse
				deliver := func(t *testing.T, redelivery bool) {
					t.Helper()
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					if !redelivery && tc.cancelBeforeDispatch {
						cancel()
					}
					var channels []*discordgo.Channel
					if tc.cancelBeforeDispatch || (redelivery && !tc.lookupOnRedelivery) {
						channels = append(channels, &discordgo.Channel{
							ID: channelID, GuildID: guildID, Type: discordgo.ChannelTypeGuildText,
						})
					}
					if !redelivery || !tc.lookupOnRedelivery {
						d, responses = newInteractionTransport(t, botID, channels...)
					}
					before := len(*responses)
					client := d.session.Client
					recordResponse := client.Transport
					defer func() { client.Transport = recordResponse }()
					wantLookup := len(channels) == 0
					admitted := redelivery || tc.wantAdmission
					wantCallback := native && admitted
					var requests []string
					var lookupCtx context.Context
					client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
						url := req.URL.String()
						// Check the endpoint without recording the interaction token.
						requests = append(requests, req.Method)
						switch {
						// Reject retries immediately, even for a zero-delay rate limit.
						case wantLookup && lookupCtx == nil && req.Method == http.MethodGet && url == channelURL:
							lookupCtx = req.Context()
							if redelivery {
								return jsonHTTPResponse(req, http.StatusOK, channelJSON), nil
							}
							if tc.transportErr != nil {
								return nil, tc.transportErr
							}
							if tc.cancelInRequest {
								cancel()
								if err := req.Context().Err(); err != context.Canceled {
									t.Errorf("request context error = %v, want cancellation", err)
								}
							}
							resp := jsonHTTPResponse(req, tc.status, tc.body)
							if tc.bodyErr != nil {
								resp.Body = io.NopCloser(io.MultiReader(strings.NewReader(tc.body), iotest.ErrReader(tc.bodyErr)))
							}
							return resp, nil
						case wantCallback && req.Method == http.MethodPost && url == callbackURL:
							return recordResponse.RoundTrip(req)
						default:
							if req.Body != nil {
								req.Body.Close()
							}
							err := fmt.Errorf("unexpected Discord %s request", req.Method)
							t.Error(err)
							return nil, err
						}
					})
					// Each delivery has a fresh payload, even when the event ID repeats.
					if native {
						rt.handleInteraction(ctx, d, interactionEvent(interactionID, channelID, guildID, ownerID))
					} else {
						rt.handleDiscord(ctx, d, &discordgo.MessageCreate{Message: &discordgo.Message{
							ID: messageID, GuildID: guildID, ChannelID: channelID, Author: &discordgo.User{ID: ownerID},
							Content: "<@" + botID + "> " + text, Mentions: []*discordgo.User{{ID: botID}},
						}})
					}
					// Check before the fixture cancels the parent context, which
					// would hide a lookup context left alive by the handler.
					if lookupCtx != nil && lookupCtx.Err() == nil {
						t.Error("metadata lookup context is still active after delivery")
					}
					var wantRequests []string
					if wantLookup {
						wantRequests = append(wantRequests, http.MethodGet)
					}
					if wantCallback {
						wantRequests = append(wantRequests, http.MethodPost)
					}
					if !slices.Equal(requests, wantRequests) {
						t.Errorf("Discord requests = %v, want %v", requests, wantRequests)
					}
					checkAdmission(t, (*responses)[before:], admitted)
				}
				// Run the first attempt in the parent so -run cannot select a
				// redelivery without first exercising the failed lookup.
				deliver(t, false)
				if !tc.wantAdmission {
					t.Run("redelivery", func(t *testing.T) {
						deliver(t, true)
					})
				}
			})
		}
	}
	t.Run("message", func(t *testing.T) { run(t, false) })
	t.Run("native interaction", func(t *testing.T) { run(t, true) })
}

func TestAccessInvariantContext(t *testing.T) {
	const (
		guildA    = "123456789012345678"
		guildB    = "223456789012345678"
		channelID = "323456789012345678"
	)
	entry := historyMessage{ID: "423456789012345678", AuthorID: "523456789012345678", Text: "quoted history"}
	msg := inboundMessage{GuildID: guildB, ChannelID: channelID, MessageID: "623456789012345678", ReferenceID: entry.ID}
	for _, tc := range []struct {
		name, setting       string
		wantTool, wantQuote bool
	}{
		{"default", "", false, false},
		{"allowlist_quote", `contextVisibility:"allowlist_quote",`, false, true},
		{"all", `contextVisibility:"all",`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := mustSettings(t, `{channels:{discord:{groupPolicy:"open",guilds:{"`+guildA+`":{}},`+tc.setting+`}}}`)
			roleLookups := 0
			tr := &recordingTransport{
				history: []historyMessage{entry}, reference: &entry,
				onRoleLookup: func(context.Context) { roleLookups++ },
			}
			rt := &runtime{policy: newAccessPolicy(settings), transport: tr}
			routeIO := routeConversationIO{rt: rt, msg: msg, next: tr}
			ctx := context.Background()
			matchesEntry := func(got historyMessage) bool { return got.ID == entry.ID && got.Text == entry.Text }
			history, err := routeIO.readMessages(ctx, channelID, 1, "", "")
			if err != nil {
				t.Errorf("tool history: %v", err)
			} else if tc.wantTool && (len(history) != 1 || !matchesEntry(history[0])) || !tc.wantTool && len(history) != 0 {
				t.Errorf("tool history = %+v (want entry=%v)", history, tc.wantTool)
			}
			message, err := routeIO.message(ctx, channelID, entry.ID)
			if tc.wantTool {
				if err != nil || !matchesEntry(message) {
					t.Errorf("tool message = %+v, %v; want entry %+v", message, err, entry)
				}
			} else if err == nil || err.Error() != "message is unavailable" {
				t.Errorf("tool message error = %v, want message is unavailable", err)
			}
			quote := rt.turnReference(ctx, msg)
			if tc.wantQuote && (quote == nil || !matchesEntry(*quote)) || !tc.wantQuote && quote != nil {
				t.Errorf("turn reference = %+v (want entry=%v)", quote, tc.wantQuote)
			}
			if roleLookups != 0 {
				t.Errorf("unlisted guild caused %d role lookups", roleLookups)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func jsonHTTPResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func newInteractionTransport(t *testing.T, botID string, channels ...*discordgo.Channel) (*discordTransport, *[]discordgo.InteractionResponse) {
	t.Helper()
	session, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	for _, channel := range channels {
		if channel.GuildID != "" {
			if _, err := session.State.Guild(channel.GuildID); err != nil {
				if err := session.State.GuildAdd(&discordgo.Guild{ID: channel.GuildID}); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := session.State.ChannelAdd(channel); err != nil {
			t.Fatal(err)
		}
	}
	responses := &[]discordgo.InteractionResponse{}
	session.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		// The handler only logs send errors. Fail here so a broken callback
		// cannot pass a test that expects silence.
		if req.Body != nil {
			defer req.Body.Close()
		}
		if req.Method != http.MethodPost || req.Body == nil {
			err := fmt.Errorf("expected a Discord interaction POST with a body")
			t.Error(err)
			return nil, err
		}
		var response discordgo.InteractionResponse
		if err := json.NewDecoder(req.Body).Decode(&response); err != nil {
			t.Errorf("cannot decode Discord interaction response (%T)", err)
			return nil, err
		}
		*responses = append(*responses, response)
		return &http.Response{
			StatusCode: http.StatusNoContent, Status: "204 No Content",
			Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req,
		}, nil
	})}
	transport := &discordTransport{session: session, logger: log.New(io.Discard, "", 0)}
	transport.setBotID(botID)
	return transport, responses
}

const testInteractionToken = "interaction-token"

func interactionEvent(id, channelID, guildID, userID string) *discordgo.InteractionCreate {
	event := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID: id, Type: discordgo.InteractionApplicationCommand, ChannelID: channelID, GuildID: guildID,
		Token: testInteractionToken, Data: discordgo.ApplicationCommandInteractionData{Name: "status"},
	}}
	if guildID != "" {
		event.Member = &discordgo.Member{User: &discordgo.User{ID: userID}}
	} else {
		event.User = &discordgo.User{ID: userID}
	}
	return event
}
