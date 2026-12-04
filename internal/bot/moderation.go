package bot

import (
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/binpas/hcbot/internal/db"
)

// More discord.py Colour presets used by the moderation embeds.
const (
	colourYellow     = 0xFEE75C
	colourOrange     = 0xE67E22
	colourDarkOrange = 0xA84300
	colourDarkGrey   = 0x607D8B
	colourGreyple    = 0x99AAB5
	colourGold       = 0xF1C40F
	colourLightGrey  = 0x979C9F
)

const (
	noReason        = "No reason provided"
	memberNotFound  = "Member not found. Use a mention or valid user ID."
	manageMessages  = int64(discordgo.PermissionManageMessages)
	maxEmbedFields  = 25
	bulkDeleteLimit = 14 * 24 * time.Hour
)

func (b *Bot) registerModeration() {
	memberOpt := func(desc string) *discordgo.ApplicationCommandOption { return optUser("member", desc, true) }

	b.addCommand(&command{
		name:        "timeout",
		description: "Give yourself the MUTED role for a set number of minutes.",
		options:     []*discordgo.ApplicationCommandOption{optInt("minutes", "Duration in minutes (1–1440, default 10)", false)},
		handler:     b.cmdSelfTimeout,
	})
	b.addCommand(&command{
		name:        "ban",
		description: "Ban a member from the server.",
		options:     []*discordgo.ApplicationCommandOption{memberOpt("Member to ban"), optStr("reason", "Reason for the ban", false)},
		requires:    discordgo.PermissionBanMembers,
		defaultPerm: manageMessages,
		handler:     b.cmdBan,
	})
	b.addCommand(&command{
		name:        "kick",
		description: "Kick a member from the server.",
		options:     []*discordgo.ApplicationCommandOption{memberOpt("Member to kick"), optStr("reason", "Reason for the kick", false)},
		requires:    discordgo.PermissionKickMembers,
		defaultPerm: manageMessages,
		handler:     b.cmdKick,
	})
	b.addCommand(&command{
		name:        "tempban",
		description: "Ban a member for a set number of minutes (mod only).",
		options: []*discordgo.ApplicationCommandOption{
			memberOpt("Member to temp-ban"),
			optInt("duration", "Duration in minutes", false),
			optStr("reason", "Reason for the ban", false),
		},
		requires:    discordgo.PermissionBanMembers,
		defaultPerm: manageMessages,
		handler:     b.cmdTempban,
	})
	b.addCommand(&command{
		name:        "mute",
		description: "Timeout (mute) a member.",
		options: []*discordgo.ApplicationCommandOption{
			memberOpt("Member to mute"),
			optInt("duration", "Duration in minutes", false),
			optStr("reason", "Reason", false),
		},
		requires:    discordgo.PermissionModerateMembers,
		defaultPerm: manageMessages,
		handler:     b.cmdMute,
	})
	b.addCommand(&command{
		name:        "unmute",
		description: "Remove a timeout from a member.",
		options:     []*discordgo.ApplicationCommandOption{memberOpt("Member to unmute")},
		requires:    discordgo.PermissionModerateMembers,
		defaultPerm: manageMessages,
		handler:     b.cmdUnmute,
	})
	amount := optInt("amount", "Number of messages to delete", false)
	one := 1.0
	amount.MinValue = &one
	b.addCommand(&command{
		name:        "purge",
		description: "Delete a number of recent messages (max 100).",
		options:     []*discordgo.ApplicationCommandOption{amount},
		requires:    discordgo.PermissionManageMessages,
		defaultPerm: manageMessages,
		handler:     b.cmdPurge,
	})
	b.addCommand(&command{
		name:        "motd",
		description: "Give a member the Member Of The Day role for 24 h.",
		options:     []*discordgo.ApplicationCommandOption{memberOpt("Member to receive the MOTD role")},
		perm:        permMod,
		defaultPerm: manageMessages,
		handler:     b.cmdMotd,
	})

	b.addGroup(&group{name: "warn", description: "Manage warnings (mod only).", defaultPerm: manageMessages})
	b.addCommand(&command{
		name:        "warn add",
		description: "Warn a member.",
		options:     []*discordgo.ApplicationCommandOption{memberOpt("Member to warn"), optStr("reason", "Reason for the warning", false)},
		perm:        permMod,
		handler:     b.cmdWarnAdd,
	})
	b.addCommand(&command{
		name:        "warn history",
		description: "Show all warnings for a member.",
		options:     []*discordgo.ApplicationCommandOption{memberOpt("Member to look up")},
		perm:        permMod,
		handler:     b.cmdRapsheet,
	})
	b.addCommand(&command{
		name:        "warn clear",
		description: "Clear all warnings for a member.",
		options:     []*discordgo.ApplicationCommandOption{memberOpt("Member whose warnings should be cleared")},
		perm:        permMod,
		handler:     b.cmdWarnClear,
	})
	b.addCommand(&command{
		name:        "warn remove",
		description: "Remove a single warning by its ID.",
		options:     []*discordgo.ApplicationCommandOption{optInt("warning_id", "The warning ID shown in the rap sheet", true)},
		perm:        permMod,
		handler:     b.cmdWarnRemove,
	})
	// Top-level alias of /warn history, kept by request.
	b.addCommand(&command{
		name:        "rapsheet",
		description: "Show all warnings for a member (mod only, alias of /warn history).",
		options:     []*discordgo.ApplicationCommandOption{memberOpt("Member to look up")},
		perm:        permMod,
		defaultPerm: manageMessages,
		handler:     b.cmdRapsheet,
	})

	b.addCommand(&command{
		name:        "userinfo",
		description: "Show info about a member (mod only).",
		options:     []*discordgo.ApplicationCommandOption{optUser("member", "Member to look up (defaults to yourself)", false)},
		perm:        permMod,
		defaultPerm: manageMessages,
		handler:     b.cmdUserinfo,
	})
	b.addCommand(&command{
		name:        "serverinfo",
		description: "Show info about this server (mod only).",
		perm:        permMod,
		defaultPerm: manageMessages,
		handler:     b.cmdServerinfo,
	})
}

// targetMember returns the "member" option, replying with an error when the
// user isn't in the guild.
func (c *Ctx) targetMember() *discordgo.Member {
	m := c.MemberOpt("member")
	if m == nil {
		c.Reply(true, errEmbed(memberNotFound))
	}
	return m
}

func (c *Ctx) reason() string {
	if r, ok := c.Str("reason"); ok && strings.TrimSpace(r) != "" {
		return r
	}
	return noReason
}

// replyAndLog posts a public action embed, then sends it to the mod log
// with a jump link to the reply.
func (c *Ctx) replyAndLog(e *discordgo.MessageEmbed, jump bool) {
	c.Reply(false, e)
	logged := *e
	if jump {
		if url := c.ResponseURL(); url != "" {
			logged.Description += fmt.Sprintf("\n[Jump to context](%s)", url)
		}
	}
	c.b.modLog(&logged)
}

// actionFailed logs a failed moderation API call and tells the invoker.
func (c *Ctx) actionFailed(what string, err error) {
	c.logErr(what, err)
	c.Reply(true, errEmbed(fmt.Sprintf("I couldn't %s — check my permissions and role position.", what)))
}

// punishDM is the result of dmPunishment.
type punishDM struct {
	tried     bool               // false when MOD_DM_PUNISHMENT is off
	channelID string             // the DM channel
	msg       *discordgo.Message // nil when the DM failed
}

// note is the line added to the mod reply and the mod log.
func (d punishDM) note() string {
	switch {
	case !d.tried:
		return ""
	case d.msg != nil:
		return "\n*DM sent to the member.*"
	}
	return "\n*DM failed — the member does not accept DMs from the bot.*"
}

// addTo adds the DM result to an action embed.
func (d punishDM) addTo(embed *discordgo.MessageEmbed) *discordgo.MessageEmbed {
	embed.Description += d.note()
	return embed
}

// dmPunishment tells a member what was done to them, why, and for how
// long. It does not name the moderator. length may be empty (kick, warn).
// Ban and kick must call it before the action: after the member leaves,
// the bot usually shares no server with them and cannot DM them.
func (b *Bot) dmPunishment(guildID, userID, action, length, reason string, colour int) punishDM {
	if !b.cfg.Bool("MOD_DM_PUNISHMENT") {
		return punishDM{}
	}
	server := "the server"
	if g, err := b.s.State.Guild(guildID); err == nil && g.Name != "" {
		server = "**" + g.Name + "**"
	}
	if reason == "" {
		reason = noReason
	}
	desc := fmt.Sprintf("You were %s in %s.", action, server)
	if length != "" {
		desc += "\n**Length:** " + length
	}
	desc += "\n**Reason:** " + reason
	d := punishDM{tried: true}
	dm, err := b.s.UserChannelCreate(userID)
	if err != nil {
		log.Printf("punishment DM to %s: open DM: %v", userID, err)
		return d
	}
	d.channelID = dm.ID
	if d.msg, err = b.s.ChannelMessageSendEmbed(dm.ID, makeEmbed("Moderation notice", desc, colour)); err != nil {
		log.Printf("punishment DM to %s: %v", userID, err)
	}
	return d
}

// undo deletes a DM sent before an action that then failed.
func (b *Bot) undoDM(d punishDM) {
	if d.msg == nil {
		return
	}
	if err := b.s.ChannelMessageDelete(d.channelID, d.msg.ID); err != nil {
		log.Printf("delete punishment DM: %v", err)
	}
}

// lengthUntil formats a timed punishment length with its end time.
func lengthUntil(seconds int64) string {
	end := time.Now().Add(time.Duration(seconds) * time.Second).Unix()
	return fmt.Sprintf("%s (ends %s)", humaniseDuration(seconds), discordTimestamp(end, "f"))
}

// jailLength is lengthUntil, or "indefinite" for a sentence with no end.
func jailLength(seconds int64) string {
	if seconds <= 0 {
		return "indefinite"
	}
	return lengthUntil(seconds)
}

func (b *Bot) cmdSelfTimeout(c *Ctx) {
	minutes := c.Int("minutes", 10)
	if minutes < 1 || minutes > 1440 {
		c.Reply(true, errEmbed("Choose a duration between 1 and 1440 minutes."))
		return
	}
	role := b.role(c.GuildID(), b.cfg.ID("MUTED_ROLE"))
	if role == nil {
		c.Reply(true, errEmbed("The MUTED role is not set. Ask a server administrator to configure it in /setup."))
		return
	}
	if role.ID == c.GuildID() || role.Managed {
		c.Reply(true, errEmbed("The configured MUTED role cannot be assigned. Ask a server administrator to check /setup."))
		return
	}

	c.Defer(true)
	c.Reply(true, b.startSelfTimeout(c, role.ID, minutes))
}

func (b *Bot) startSelfTimeout(c *Ctx, roleID string, minutes int64) *discordgo.MessageEmbed {
	guildID, userID := c.GuildID(), c.UserID()
	b.selfTimeoutMu.Lock()
	defer b.selfTimeoutMu.Unlock()

	member, err := b.s.GuildMember(guildID, userID)
	if err != nil {
		c.logErr("check member roles", err)
		return errEmbed("I couldn't check your roles. Try again later.")
	}
	if slices.Contains(member.Roles, roleID) {
		return errEmbed("You already have the MUTED role.")
	}
	if _, err := b.s.GuildAuditLog(guildID, "", "", selfTimeoutAuditAction, 1); err != nil {
		c.logErr("read audit log", err)
		return errEmbed("I couldn't read the server audit log. Ask a server administrator to check my permissions.")
	}

	runAt := time.Now().Add(time.Duration(minutes) * time.Minute)
	id, err := b.db.ScheduleSelfTimeout(guildID, userID, roleID, runAt)
	if err != nil {
		c.logErr("save self-timeout timer", err)
		return errEmbed("I couldn't save your self-timeout timer. The MUTED role was not added.")
	}
	// A gateway error may hide a successful grant. Do not retry it or discard its timer.
	if err := b.s.GuildMemberRoleAdd(guildID, userID, roleID,
		auditReason(selfTimeoutReason(id)), discordgo.WithRestRetries(0)); err != nil {
		if selfTimeoutMemberGone(err) || isDiscordError(err, discordgo.ErrCodeMissingPermissions) ||
			isDiscordError(err, discordgo.ErrCodeUnknownRole) {
			if cleanupErr := b.db.DeleteAction(id); cleanupErr != nil {
				log.Printf("self-timeout: delete timer %d: %v", id, cleanupErr)
			}
		}
		log.Printf("self-timeout: timer %d: add role: %v", id, err)
		return errEmbed("I couldn't confirm that I added the MUTED role.")
	}
	return okEmbed(fmt.Sprintf("Enjoy your break! I added the MUTED role for **%d min**. Someone with permission can remove it sooner.", minutes))
}

func (b *Bot) cmdBan(c *Ctx) {
	m := c.targetMember()
	if m == nil {
		return
	}
	reason := c.reason()
	dm := b.dmPunishment(c.GuildID(), m.User.ID, "banned", "permanent", reason, colourRed)
	if err := b.s.GuildBanCreateWithReason(c.GuildID(), m.User.ID, reason, 0, auditReason(reason)); err != nil {
		b.undoDM(dm)
		c.actionFailed("ban "+m.User.String(), err)
		return
	}
	c.replyAndLog(dm.addTo(makeEmbed("🔨 Member Banned",
		fmt.Sprintf("**%s** was banned by %s.\n**Reason:** %s", m.User, userMention(c.UserID()), reason),
		colourRed)), true)
}

func (b *Bot) cmdKick(c *Ctx) {
	m := c.targetMember()
	if m == nil {
		return
	}
	reason := c.reason()
	dm := b.dmPunishment(c.GuildID(), m.User.ID, "kicked", "", reason, colourOrange)
	if err := b.s.GuildMemberDeleteWithReason(c.GuildID(), m.User.ID, reason, auditReason(reason)); err != nil {
		b.undoDM(dm)
		c.actionFailed("kick "+m.User.String(), err)
		return
	}
	c.replyAndLog(dm.addTo(makeEmbed("👢 Member Kicked",
		fmt.Sprintf("**%s** was kicked by %s.\n**Reason:** %s", m.User, userMention(c.UserID()), reason),
		colourOrange)), true)
}

func (b *Bot) cmdTempban(c *Ctx) {
	m := c.targetMember()
	if m == nil {
		return
	}
	duration := c.Int("duration", 60)
	reason := c.reason()
	banReason := fmt.Sprintf("[Temp-ban: %d min] %s", duration, reason)
	dm := b.dmPunishment(c.GuildID(), m.User.ID, "temporarily banned", lengthUntil(duration*60), reason, colourRed)
	if err := b.s.GuildBanCreateWithReason(c.GuildID(), m.User.ID, banReason, 0, auditReason(banReason)); err != nil {
		b.undoDM(dm)
		c.actionFailed("ban "+m.User.String(), err)
		return
	}
	c.replyAndLog(dm.addTo(makeEmbed("⏱️ Member Temp-Banned",
		fmt.Sprintf("**%s** was temp-banned by %s for **%d min**.\n**Reason:** %s",
			m.User, userMention(c.UserID()), duration, reason),
		colourRed)), true)

	// Stored so the unban survives a restart; runScheduledActions does it.
	if err := b.db.ScheduleAction(c.GuildID(), m.User.ID, m.User.String(), db.ActionUnban, "",
		time.Now().Add(time.Duration(duration)*time.Minute)); err != nil {
		c.logErr("schedule unban", err)
		c.Reply(true, errEmbed("I couldn't save the unban timer — unban them by hand when it's up."))
	}
}

func (b *Bot) cmdMute(c *Ctx) {
	m := c.targetMember()
	if m == nil {
		return
	}
	duration := c.Int("duration", 10)
	reason := c.reason()
	until := time.Now().Add(time.Duration(duration) * time.Minute)
	if err := b.s.GuildMemberTimeout(c.GuildID(), m.User.ID, &until, auditReason(reason)); err != nil {
		c.actionFailed("mute "+m.User.String(), err)
		return
	}
	dm := b.dmPunishment(c.GuildID(), m.User.ID, "muted", lengthUntil(duration*60), reason, colourDarkGrey)
	c.replyAndLog(dm.addTo(makeEmbed("🔇 Member Muted",
		fmt.Sprintf("**%s** was muted by %s for **%d min**.\n**Reason:** %s",
			m.User, userMention(c.UserID()), duration, reason),
		colourDarkGrey)), true)
}

func (b *Bot) cmdUnmute(c *Ctx) {
	m := c.targetMember()
	if m == nil {
		return
	}
	if err := b.s.GuildMemberTimeout(c.GuildID(), m.User.ID, nil); err != nil {
		c.actionFailed("unmute "+m.User.String(), err)
		return
	}
	c.replyAndLog(makeEmbed("🔊 Member Unmuted",
		fmt.Sprintf("**%s** was unmuted by %s.", m.User, userMention(c.UserID())), colourGreen), false)
}

func (b *Bot) cmdPurge(c *Ctx) {
	amount := int(min(c.Int("amount", 10), 100))
	channelID := c.i.ChannelID
	c.Defer(true)

	msgs, err := b.s.ChannelMessages(channelID, amount, "", "", "")
	if err != nil {
		c.actionFailed("read this channel's messages", err)
		return
	}

	// Bulk delete only accepts messages under 14 days old; older ones
	// must go one at a time.
	cutoff := time.Now().Add(-bulkDeleteLimit + time.Minute)
	var recent []string
	var deleted []*discordgo.Message
	for _, m := range msgs {
		if m.Timestamp.After(cutoff) {
			recent = append(recent, m.ID)
			deleted = append(deleted, m)
		} else if err := b.s.ChannelMessageDelete(channelID, m.ID); err == nil {
			deleted = append(deleted, m)
		}
	}
	switch {
	case len(recent) == 1:
		err = b.s.ChannelMessageDelete(channelID, recent[0])
	case len(recent) > 1:
		err = b.s.ChannelMessagesBulkDelete(channelID, recent)
	}
	if err != nil {
		c.actionFailed("delete those messages", err)
		return
	}

	var order []string
	tally := map[string]int{}
	for _, m := range deleted {
		name := m.Author.String()
		if tally[name] == 0 {
			order = append(order, name)
		}
		tally[name]++
	}
	var summary []string
	for _, name := range order {
		summary = append(summary, fmt.Sprintf("**%s**: %d", name, tally[name]))
	}
	b.modLog(makeEmbed("🗑️ Messages Purged",
		fmt.Sprintf("%s deleted **%d** messages in %s.\n\n%s",
			userMention(c.UserID()), len(deleted), channelMention(channelID), strings.Join(summary, "\n")),
		colourGreyple))

	c.Reply(true, okEmbed(fmt.Sprintf("Deleted **%d** messages.", len(deleted))))
	time.AfterFunc(5*time.Second, c.DeleteResponse)
}

func (b *Bot) cmdMotd(c *Ctx) {
	m := c.targetMember()
	if m == nil {
		return
	}
	guildID := c.GuildID()
	role := b.role(guildID, b.cfg.ID("MOTD_ROLE"))
	if role == nil {
		c.Reply(true, errEmbed("MOTD role not found. Set it with `/setup`."))
		return
	}
	if err := b.s.GuildMemberRoleAdd(guildID, m.User.ID, role.ID,
		auditReason("Member Of The Day")); err != nil {
		c.actionFailed("give "+m.User.String()+" the MOTD role", err)
		return
	}
	c.replyAndLog(makeEmbed("🌟 Member Of The Day",
		fmt.Sprintf("%s is today's **Member Of The Day**! Role removed in 24 h.", userMention(m.User.ID)),
		colourGold), false)

	// Stored so the removal survives a restart; runScheduledActions does it.
	if err := b.db.ScheduleAction(guildID, m.User.ID, m.User.String(), db.ActionRemoveRole, role.ID,
		time.Now().Add(24*time.Hour)); err != nil {
		c.logErr("schedule motd removal", err)
		c.Reply(true, errEmbed("I couldn't save the removal timer — remove the MOTD role by hand tomorrow."))
	}
}

func (b *Bot) cmdWarnAdd(c *Ctx) {
	m := c.targetMember()
	if m == nil {
		return
	}
	guildID := c.GuildID()
	reason := c.reason()
	total, err := b.db.AddWarning(m.User.ID, guildID, reason)
	if err != nil {
		c.logErr("add warning", err)
		c.Reply(true, errEmbed("Couldn't save the warning — check the bot's log."))
		return
	}
	dm := b.dmPunishment(guildID, m.User.ID, "warned", "", fmt.Sprintf("%s\n**Total warnings:** %d", reason, total), colourYellow)
	c.replyAndLog(dm.addTo(makeEmbed("⚠️ Member Warned",
		fmt.Sprintf("**%s** was warned by %s.\n**Reason:** %s\n**Total warnings:** %d",
			m.User, userMention(c.UserID()), reason, total),
		colourYellow)), true)

	// Warning thresholds
	var result *discordgo.MessageEmbed
	switch total {
	case b.cfg.Int("WARN_KICK_THRESHOLD"):
		kickReason := fmt.Sprintf("Auto-kick: reached %d warnings", total)
		dm := b.dmPunishment(guildID, m.User.ID, "kicked", "", kickReason, colourRed)
		if err := b.s.GuildMemberDeleteWithReason(guildID, m.User.ID, kickReason, auditReason(kickReason)); err != nil {
			b.undoDM(dm)
			c.logErr("auto-kick", err)
			result = makeEmbed("⚠️ Auto-Kick Failed",
				fmt.Sprintf("%s hit **%d warnings** but couldn't be kicked.", userMention(m.User.ID), total), colourRed)
		} else {
			result = dm.addTo(makeEmbed("👢 Auto-Kicked",
				fmt.Sprintf("%s was automatically kicked after reaching **%d warnings**.", userMention(m.User.ID), total),
				colourRed))
		}
	case b.cfg.Int("WARN_ARREST_THRESHOLD"):
		minutes := int64(b.cfg.Int("WARN_ARREST_DURATION"))
		arrestReason := fmt.Sprintf("Automatic arrest: reached %d warnings", total)
		ok, problem, sentenceID := b.arrestMember(guildID, m, b.s.State.User.ID, minutes*60, arrestReason)
		if ok {
			dm := b.dmPunishment(guildID, m.User.ID, "jailed", jailLength(minutes*60), arrestReason, colourDarkOrange)
			result = dm.addTo(makeEmbed("🚔 Auto-Arrested",
				fmt.Sprintf("%s was automatically jailed for **%s** after reaching **%d warnings**.\n**Sentence:** `#%d`",
					userMention(m.User.ID), humaniseDuration(minutes*60), total, sentenceID),
				colourDarkOrange))
		} else {
			result = makeEmbed("⚠️ Auto-Arrest Failed",
				fmt.Sprintf("%s hit **%d warnings** but couldn't be jailed: %s", userMention(m.User.ID), total, problem),
				colourRed)
		}
	default:
		return
	}
	c.Reply(false, result)
	b.modLog(result)
}

func (b *Bot) cmdRapsheet(c *Ctx) {
	m := c.targetMember()
	if m == nil {
		return
	}
	title := "📋 Rap Sheet — " + m.DisplayName()
	rows, err := b.db.Warnings(m.User.ID, c.GuildID())
	if err != nil {
		c.logErr("read warnings", err)
		c.Reply(true, errEmbed("Couldn't read warnings — check the bot's log."))
		return
	}
	if len(rows) == 0 {
		c.Reply(true, makeEmbed(title, "No warnings on record.", colourGreen))
		return
	}
	e := makeEmbed(title, fmt.Sprintf("**%d warning(s)** on record for %s", len(rows), userMention(m.User.ID)), colourOrange)
	e.Thumbnail = &discordgo.MessageEmbedThumbnail{URL: m.AvatarURL("")}
	// An embed holds at most 25 fields.
	if len(rows) > maxEmbedFields {
		e.Description += fmt.Sprintf(" (showing the oldest %d)", maxEmbedFields)
		rows = rows[:maxEmbedFields]
	}
	for _, w := range rows {
		reason := w.Reason
		if reason == "" {
			reason = noReason
		}
		e.Fields = append(e.Fields, &discordgo.MessageEmbedField{
			Name: fmt.Sprintf("#%d — %s", w.ID, w.Timestamp), Value: reason,
		})
	}
	c.Reply(true, e)
}

func (b *Bot) cmdWarnClear(c *Ctx) {
	m := c.targetMember()
	if m == nil {
		return
	}
	if err := b.db.ClearWarnings(m.User.ID, c.GuildID()); err != nil {
		c.logErr("clear warnings", err)
		c.Reply(true, errEmbed("Couldn't clear warnings — check the bot's log."))
		return
	}
	c.replyAndLog(makeEmbed("🗑️ Warnings Cleared",
		fmt.Sprintf("All warnings for %s have been cleared by %s.", userMention(m.User.ID), userMention(c.UserID())),
		colourGreen), false)
}

func (b *Bot) cmdWarnRemove(c *Ctx) {
	id := c.Int("warning_id", 0)
	deleted, err := b.db.RemoveWarning(id, c.GuildID())
	if err != nil {
		c.logErr("remove warning", err)
		c.Reply(true, errEmbed("Couldn't remove the warning — check the bot's log."))
		return
	}
	if !deleted {
		c.Reply(true, errEmbed(fmt.Sprintf("No warning with ID `%d` found for this server.", id)))
		return
	}
	c.replyAndLog(makeEmbed("🗑️ Warning Removed",
		fmt.Sprintf("Warning **#%d** was removed by %s.", id, userMention(c.UserID())), colourGreen), false)
}

func (b *Bot) cmdUserinfo(c *Ctx) {
	guildID := c.GuildID()
	var m *discordgo.Member
	if c.opt("member") != nil {
		if m = c.targetMember(); m == nil {
			return
		}
	} else {
		cp := *c.Member()
		cp.GuildID = guildID
		m = &cp
	}

	warnings, err := b.db.Warnings(m.User.ID, guildID)
	if err != nil {
		c.logErr("read warnings", err)
	}
	joined := "Unknown"
	if !m.JoinedAt.IsZero() {
		joined = discordTimestamp(m.JoinedAt.Unix(), "D")
	}
	created := "Unknown"
	if t, err := discordgo.SnowflakeTimestamp(m.User.ID); err == nil {
		created = discordTimestamp(t.Unix(), "D")
	}
	var roles []string
	for _, r := range b.memberRoles(guildID, m) {
		roles = append(roles, roleMention(r.ID))
	}
	rolesText := "None"
	if len(roles) > 0 {
		rolesText = truncate(strings.Join(roles, " "), 1024)
	}
	isBot := "No"
	if m.User.Bot {
		isBot = "Yes"
	}
	colour := b.memberColour(guildID, m)
	if colour == 0 {
		colour = colourBlurple
	}
	channelName := c.i.ChannelID
	if ch := b.channel(c.i.ChannelID); ch != nil {
		channelName = ch.Name
	}

	e := makeEmbed("👤 "+m.DisplayName(), "", colour)
	e.Thumbnail = &discordgo.MessageEmbedThumbnail{URL: m.AvatarURL("")}
	e.Fields = []*discordgo.MessageEmbedField{
		{Name: "Username", Value: m.User.String(), Inline: true},
		{Name: "ID", Value: m.User.ID, Inline: true},
		{Name: "Bot?", Value: isBot, Inline: true},
		{Name: "Joined Server", Value: joined, Inline: true},
		{Name: "Account Created", Value: created, Inline: true},
		{Name: "Warnings", Value: fmt.Sprint(len(warnings)), Inline: true},
		{Name: fmt.Sprintf("Roles (%d)", len(roles)), Value: rolesText},
	}
	e.Footer = &discordgo.MessageEmbedFooter{
		Text: fmt.Sprintf("Requested by %s in #%s", c.Member().User, channelName),
	}
	b.redirectSensitive(c, e)
}

// redirectSensitive posts a sensitive command's output to SENSITIVE_LOG
// (falling back to BIG_BROTHER) instead of the invoking channel, leaving
// only an ephemeral pointer behind.
func (b *Bot) redirectSensitive(c *Ctx, e *discordgo.MessageEmbed) {
	id := b.cfg.ID("SENSITIVE_LOG")
	if id == "" {
		id = b.cfg.ID("BIG_BROTHER")
	}
	ch := b.channel(id)
	if ch == nil {
		c.Reply(true, errEmbed("No sensitive-log channel is configured (set SENSITIVE_LOG in `/setup`) — showing it here instead."))
		c.Reply(true, e)
		return
	}
	if _, err := b.s.ChannelMessageSendEmbed(ch.ID, e); err != nil {
		c.logErr("sensitive log", err)
		c.Reply(true, errEmbed(fmt.Sprintf("Couldn't post to %s (missing permissions?) — showing it here instead.", channelMention(ch.ID))))
		c.Reply(true, e)
		return
	}
	c.Reply(true, okEmbed(fmt.Sprintf("Sent to %s — check there for the output.", channelMention(ch.ID))))
}

var verificationLevels = []string{"None", "Low", "Medium", "High", "Highest"}

func (b *Bot) cmdServerinfo(c *Ctx) {
	g, err := b.s.State.Guild(c.GuildID())
	if err != nil {
		c.logErr("guild state", err)
		c.Reply(true, errEmbed("I couldn't read this server's info."))
		return
	}
	created := "Unknown"
	if t, err := discordgo.SnowflakeTimestamp(g.ID); err == nil {
		created = discordTimestamp(t.Unix(), "D")
	}
	owner := "Unknown"
	if g.OwnerID != "" {
		owner = userMention(g.OwnerID)
	}
	verification := fmt.Sprint(g.VerificationLevel)
	if int(g.VerificationLevel) < len(verificationLevels) {
		verification = verificationLevels[g.VerificationLevel]
	}

	e := makeEmbed(g.Name, "", colourBlurple)
	if g.Icon != "" {
		e.Thumbnail = &discordgo.MessageEmbedThumbnail{URL: g.IconURL("")}
	}
	e.Fields = []*discordgo.MessageEmbedField{
		{Name: "Owner", Value: owner, Inline: true},
		{Name: "Created", Value: created, Inline: true},
		{Name: "Members", Value: fmt.Sprint(g.MemberCount), Inline: true},
		{Name: "Roles", Value: fmt.Sprint(len(g.Roles)), Inline: true},
		{Name: "Channels", Value: fmt.Sprint(len(g.Channels)), Inline: true},
		{Name: "Boost Level", Value: fmt.Sprint(int(g.PremiumTier)), Inline: true},
		{Name: "Boosts", Value: fmt.Sprint(g.PremiumSubscriptionCount), Inline: true},
		{Name: "Verification", Value: verification, Inline: true},
	}
	e.Footer = &discordgo.MessageEmbedFooter{Text: "Server ID: " + g.ID}
	c.Reply(true, e)
}
