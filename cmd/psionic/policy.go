package main

import (
	"regexp"
	"strings"
)

// inboundMessage is the transport-independent subset used for admission.
type inboundMessage struct {
	MessageID    string
	GuildID      string
	ChannelID    string
	ParentID     string
	AuthorID     string
	RoleIDs      []string
	IsDM         bool
	IsGroupDM    bool
	IsThread     bool
	FromSelf     bool
	FromBot      bool
	FromWebhook  bool
	MentionsBot  bool
	RepliesToBot bool
	ReferenceID  string

	// Group DMs carry the current channel recipients so admission can check
	// every member, not only the sender. Unknown membership fails closed.
	GroupMembersKnown bool
	GroupMemberIDs    []string
}

// admission is the decision for one inbound event. A denied event produces no
// model call, state write, history read, or reply.
type admission struct {
	Allowed bool
	Reason  string
}

type accessPolicy struct {
	dmPolicy          string
	allowFrom         map[string]bool
	dmEnabled         bool
	dmGroupEnabled    bool
	dmGroupChannels   []string
	contextVisibility string
	groupPolicy       string
	guilds            map[string]*guildSettings
	ownerAllowFrom    map[string]bool
}

const (
	dmPolicyPairing = "pairing"
	defaultAtHour   = 4

	contextVisibilityAll            = "all"
	contextVisibilityAllowlist      = "allowlist"
	contextVisibilityAllowlistQuote = "allowlist_quote"
	defaultContextVisibility        = contextVisibilityAllowlist
)

func newAccessPolicy(s *fileSettings) *accessPolicy {
	discord := s.Channels.Discord
	p := &accessPolicy{
		dmPolicy:          discord.DMPolicy,
		dmEnabled:         true,
		contextVisibility: defaultContextVisibility,
		groupPolicy:       discord.GroupPolicy,
		guilds:            discord.Guilds,
	}
	if p.dmPolicy == "" {
		p.dmPolicy = dmPolicyPairing
	}
	if p.groupPolicy == "" {
		p.groupPolicy = "allowlist"
	}
	p.allowFrom = idSet(discord.AllowFrom)
	if discord.ContextVisibility != "" {
		p.contextVisibility = discord.ContextVisibility
	}
	if discord.DM != nil {
		if discord.DM.Enabled != nil {
			p.dmEnabled = *discord.DM.Enabled
		}
		p.dmGroupEnabled = discord.DM.GroupEnabled != nil && *discord.DM.GroupEnabled
		p.dmGroupChannels = discord.DM.GroupChannels
	}
	if s.Commands != nil {
		p.ownerAllowFrom = idSet(s.Commands.OwnerAllowFrom)
	}
	return p
}

func (p *accessPolicy) isOwner(userID string) bool {
	id := normalizeUserID(userID)
	return id != "" && p.ownerAllowFrom[id]
}

// dmSenderAllowed applies channels.discord.dmPolicy to one 1:1 direct
// message. channels.discord.dm.enabled is checked by admit. Group DMs use
// their own switches and the shared allowFrom trusted-user list instead.
func (p *accessPolicy) dmSenderAllowed(msg inboundMessage) admission {
	switch p.dmPolicy {
	case "disabled":
		return admission{Reason: "direct messages are disabled"}
	case "open":
		return admission{Allowed: true}
	case "allowlist":
		if id := normalizeUserID(msg.AuthorID); id != "" && p.allowFrom[id] {
			return admission{Allowed: true}
		}
		return admission{Reason: "sender is not in the direct-message allowlist"}
	case dmPolicyPairing:
		// Static allowFrom entries remain usable. The pairing workflow itself
		// is not implemented, so an unknown sender stays denied.
		if id := normalizeUserID(msg.AuthorID); id != "" && p.allowFrom[id] {
			return admission{Allowed: true}
		}
		return admission{Reason: "sender is not paired or allowlisted"}
	default:
		return admission{Reason: "unsupported direct-message policy"}
	}
}

// trustedUserAllowed checks the shared allowFrom trusted-user list used by
// group DMs. Wildcard access is honored only under dmPolicy open; startup
// validation also rejects wildcard entries under every other policy.
func (p *accessPolicy) trustedUserAllowed(userID string) bool {
	id := normalizeUserID(userID)
	if id == "" {
		return false
	}
	if p.allowFrom[id] {
		return true
	}
	return p.dmPolicy == "open" && p.allowFrom["*"]
}

// groupMembersAllowed requires current group DM membership and the sender to
// be in the shared trusted-user allowlist. Unknown or empty membership fails
// closed.
func (p *accessPolicy) groupMembersAllowed(msg inboundMessage) admission {
	if !msg.GroupMembersKnown || len(msg.GroupMemberIDs) == 0 {
		return admission{Reason: "group direct-message members are unavailable"}
	}
	if !p.trustedUserAllowed(msg.AuthorID) {
		return admission{Reason: "sender is not in the trusted-user allowlist"}
	}
	for _, member := range msg.GroupMemberIDs {
		if !p.trustedUserAllowed(member) {
			return admission{Reason: "group member is not in the trusted-user allowlist"}
		}
	}
	return admission{Allowed: true}
}

// contextAuthorAllowed reports whether a historical author may enter this
// route's prompt context. It applies the same guild/channel sender lists,
// shared group-DM allowlist, or personal DM policy as admission. Callers
// exclude the bot and webhook authors before calling it.
func (p *accessPolicy) contextAuthorAllowed(msg inboundMessage, authorID string, roleIDs []string) bool {
	id := normalizeUserID(authorID)
	if id == "" {
		return false
	}
	if msg.IsGroupDM {
		return p.trustedUserAllowed(id)
	}
	if msg.IsDM {
		if !p.dmEnabled {
			return false
		}
		return p.dmSenderAllowed(inboundMessage{AuthorID: id}).Allowed
	}
	switch p.groupPolicy {
	case "open", "allowlist":
	default:
		return false
	}
	guild, ok := p.guild(msg.GuildID)
	if !ok {
		if !p.allowsUnlistedGuilds() {
			return false
		}
		guild = &guildSettings{}
	}
	if !senderAllowed(id, roleIDs, guild.Users, guild.Roles) {
		return false
	}
	channelKey := msg.ChannelID
	if msg.ParentID != "" {
		channelKey = msg.ParentID
	}
	channel, _ := guild.Channel(channelKey)
	if channel != nil && !senderAllowed(id, roleIDs, channel.Users, channel.Roles) {
		return false
	}
	return true
}

// contextRoleLookupNeeded reports whether guild or channel sender rules can
// admit a historical author by role and the author is not already allowed by
// user ID. It avoids member lookups when no role rule applies.
func (p *accessPolicy) contextRoleLookupNeeded(msg inboundMessage, authorID string) bool {
	if msg.IsDM || msg.IsGroupDM {
		return false
	}
	switch p.groupPolicy {
	case "open", "allowlist":
	default:
		return false
	}
	guild, ok := p.guild(msg.GuildID)
	if !ok {
		return false
	}
	// The caller already checked without roles. A lookup is useful only if
	// at least one role could satisfy every sender rule that still denies.
	if !senderAllowed(authorID, nil, guild.Users, guild.Roles) && len(guild.Roles) == 0 {
		return false
	}
	channelKey := msg.ChannelID
	if msg.ParentID != "" {
		channelKey = msg.ParentID
	}
	channel, _ := guild.Channel(channelKey)
	return channel == nil || senderAllowed(authorID, nil, channel.Users, channel.Roles) || len(channel.Roles) > 0
}

// admit applies DM and guild policy in the same order as the existing
// installation: destination policy first, then guild/channel enablement,
// sender lists, and finally mention gating.
func (p *accessPolicy) admit(msg inboundMessage, mentioned bool) admission {
	if normalizeUserID(msg.AuthorID) == "" {
		return admission{Reason: "sender identity is unavailable"}
	}
	if msg.FromSelf || msg.FromBot || msg.FromWebhook {
		return admission{Reason: "not a human message"}
	}
	if msg.IsGroupDM {
		// Group DMs have their own switches and use the shared allowFrom
		// trusted-user list. dm.enabled and dmPolicy apply only to 1:1 DMs.
		if !p.dmGroupEnabled {
			return admission{Reason: "group direct messages are not enabled"}
		}
		if len(p.dmGroupChannels) > 0 && !containsID(p.dmGroupChannels, msg.ChannelID) {
			return admission{Reason: "group channel is not in the group allowlist"}
		}
		return p.groupMembersAllowed(msg)
	}
	if msg.IsDM {
		if !p.dmEnabled {
			return admission{Reason: "direct messages are disabled"}
		}
		return p.dmSenderAllowed(msg)
	}
	switch p.groupPolicy {
	case "disabled":
		return admission{Reason: "guild messages are disabled"}
	case "open", "allowlist":
	default:
		return admission{Reason: "unsupported guild policy"}
	}
	guild, ok := p.guild(msg.GuildID)
	if !ok {
		if !p.allowsUnlistedGuilds() {
			return admission{Reason: "guild is not allowed"}
		}
		guild = &guildSettings{}
	}
	if guild.Enabled != nil && !*guild.Enabled {
		return admission{Reason: "guild is disabled"}
	}
	channelKey := msg.ChannelID
	if msg.ParentID != "" {
		channelKey = msg.ParentID
	}
	channel, configured := guild.Channel(channelKey)
	if len(guild.Channels) > 0 && !configured {
		return admission{Reason: "channel is not in the guild allowlist"}
	}
	if channel != nil && channel.Enabled != nil && !*channel.Enabled {
		return admission{Reason: "channel is disabled"}
	}
	if !senderAllowed(msg.AuthorID, msg.RoleIDs, guild.Users, guild.Roles) {
		return admission{Reason: "sender is not allowed in this guild"}
	}
	if channel != nil && !senderAllowed(msg.AuthorID, msg.RoleIDs, channel.Users, channel.Roles) {
		return admission{Reason: "sender is not allowed in this channel"}
	}
	requireMention := true
	if guild.RequireMention != nil {
		requireMention = *guild.RequireMention
	}
	if channel != nil && channel.RequireMention != nil {
		requireMention = *channel.RequireMention
	}
	if requireMention && !mentioned {
		return admission{Reason: "message does not mention the bot"}
	}
	return admission{Allowed: true}
}

// Channel resolves a configured channel, including the wildcard entry.
func (g *guildSettings) Channel(id string) (*guildChannelSettings, bool) {
	if g.Channels == nil {
		return nil, false
	}
	if channel, ok := g.Channels[id]; ok {
		if channel == nil {
			channel = &guildChannelSettings{}
		}
		return channel, true
	}
	channel, ok := g.Channels["*"]
	if channel == nil {
		channel = &guildChannelSettings{}
	}
	return channel, ok
}

func (p *accessPolicy) allowsUnlistedGuilds() bool {
	return p.groupPolicy == "open" && len(p.guilds) == 0
}

func (p *accessPolicy) guild(id string) (*guildSettings, bool) {
	if p.guilds == nil {
		return &guildSettings{}, false
	}
	if guild, ok := p.guilds[id]; ok {
		if guild == nil {
			guild = &guildSettings{}
		}
		return guild, true
	}
	guild, ok := p.guilds["*"]
	if guild == nil {
		guild = &guildSettings{}
	}
	return guild, ok
}

func senderAllowed(userID string, roleIDs, users, roles []string) bool {
	if len(users) == 0 && len(roles) == 0 {
		return true
	}
	return containsID(users, userID) || containsAnyID(roles, roleIDs)
}

func containsAnyID(allowed, actual []string) bool {
	for _, id := range actual {
		if containsID(allowed, id) {
			return true
		}
	}
	return false
}

func containsID(list []string, id string) bool {
	id = normalizeUserID(id)
	for _, entry := range list {
		if strings.TrimSpace(entry) == "*" || normalizeUserID(entry) == id {
			return true
		}
	}
	return false
}

func hasEmptyID(list []string) bool {
	for _, entry := range list {
		if normalizeUserID(entry) == "" {
			return true
		}
	}
	return false
}

var (
	userIDPattern      = regexp.MustCompile(`^(?:(?:discord:)?user:|discord:)?(\d+)$`)
	userMentionPattern = regexp.MustCompile(`^<@!?(\d+)>$`)
)

// normalizeUserID accepts the documented ID, mention, and prefixed forms.
func normalizeUserID(raw string) string {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if match := userMentionPattern.FindStringSubmatch(raw); match != nil {
		return match[1]
	}
	if match := userIDPattern.FindStringSubmatch(raw); match != nil {
		return match[1]
	}
	return raw
}

func idSet(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[normalizeUserID(id)] = true
	}
	return set
}
