package bot

import (
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/binpas/hcbot/internal/db"
)

// runScheduledActions runs every stored timer that has come due. Only
// self-timeouts can retry: role ownership may not be visible on the first pass.
func (b *Bot) runScheduledActions() {
	if err := b.db.DeleteExpiredPending(); err != nil {
		log.Printf("pending actions: %v", err)
	}
	due, err := b.db.DueActions()
	if err != nil {
		log.Printf("scheduled actions: %v", err)
		return
	}
	for _, a := range due {
		switch a.Action {
		case db.ActionUnban:
			if err := b.s.GuildBanDelete(a.GuildID, a.UserID, auditReason("Temp-ban expired")); err != nil {
				log.Printf("tempban: unban %s: %v", a.Username, err)
			} else {
				b.modLog(makeEmbed("✅ Temp-Ban Expired",
					fmt.Sprintf("**%s** has been automatically unbanned.", a.Username), colourGreen))
			}
		case db.ActionRemoveRole:
			if err := b.s.GuildMemberRoleRemove(a.GuildID, a.UserID, a.RoleID,
				auditReason("MOTD expired")); err != nil {
				log.Printf("motd: remove role from %s: %v", a.Username, err)
			} else {
				b.modLog(makeEmbed("🌟 MOTD Expired",
					fmt.Sprintf("Removed MOTD role from %s.", userMention(a.UserID)), colourLightGrey))
			}
		case db.ActionSelfTimeout:
			if err := b.expireSelfTimeout(a); err != nil {
				log.Printf("self-timeout: timer %d: %v", a.ID, err)
				continue
			}
		default:
			log.Printf("scheduled actions: unknown action %q (id %d)", a.Action, a.ID)
		}
		if err := b.db.DeleteAction(a.ID); err != nil {
			log.Printf("scheduled actions: delete %d: %v", a.ID, err)
		}
	}
}

const selfTimeoutAuditAction = int(discordgo.AuditLogActionMemberRoleUpdate)

func selfTimeoutReason(id int64) string {
	return fmt.Sprintf("Self-requested break (timer %d)", id)
}

func selfTimeoutMemberGone(err error) bool {
	return isDiscordError(err, discordgo.ErrCodeUnknownMember) || isDiscordError(err, discordgo.ErrCodeUnknownGuild)
}

func (b *Bot) expireSelfTimeout(a db.ScheduledAction) error {
	createdAt, err := time.ParseInLocation(db.SentenceTimeFormat, a.CreatedAt, time.UTC)
	if err != nil {
		log.Printf("self-timeout: timer %d: invalid creation time; check the MUTED role manually: %v", a.ID, err)
		return nil
	}
	if time.Since(createdAt) >= 45*24*time.Hour {
		log.Printf("self-timeout: timer %d: audit evidence expired; check the MUTED role manually", a.ID)
		return nil
	}

	b.selfTimeoutMu.Lock()
	defer b.selfTimeoutMu.Unlock()

	member, err := b.s.GuildMember(a.GuildID, a.UserID)
	if selfTimeoutMemberGone(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check member: %w", err)
	}
	// SQLite stores whole seconds. A join in the same second does not prove a rejoin.
	if !slices.Contains(member.Roles, a.RoleID) || !member.JoinedAt.Before(createdAt.Add(time.Second)) {
		return nil
	}

	owned, err := b.ownsSelfTimeoutRole(a, createdAt)
	if err != nil || !owned {
		return err
	}
	// Discord has no conditional role delete. This acts on published audit evidence.
	// Retry on the next worker pass, after checking ownership again.
	err = b.s.GuildMemberRoleRemove(a.GuildID, a.UserID, a.RoleID,
		auditReason("Self-timeout expired"), discordgo.WithRestRetries(0))
	if err == nil || selfTimeoutMemberGone(err) || isDiscordError(err, discordgo.ErrCodeUnknownRole) {
		return nil
	}
	return fmt.Errorf("remove role: %w", err)
}

func (b *Bot) ownsSelfTimeoutRole(a db.ScheduledAction, createdAt time.Time) (bool, error) {
	const limit = 100
	reason := selfTimeoutReason(a.ID)
	botID := b.s.State.User.ID
	before := ""
	for {
		audit, err := b.s.GuildAuditLog(a.GuildID, "", before, selfTimeoutAuditAction, limit)
		if err != nil {
			return false, fmt.Errorf("read audit log: %w", err)
		}
		entries := audit.AuditLogEntries
		for _, entry := range entries {
			at, err := discordgo.SnowflakeTimestamp(entry.ID)
			if err != nil {
				return false, fmt.Errorf("read audit entry timestamp: %w", err)
			}
			if at.Before(createdAt) {
				return false, fmt.Errorf("role change not visible in audit log")
			}
			if entry.TargetID != a.UserID {
				continue
			}
			for _, change := range entry.Changes {
				if change.Key == nil {
					continue
				}
				key := *change.Key
				if key != discordgo.AuditLogChangeKeyRoleAdd && key != discordgo.AuditLogChangeKeyRoleRemove {
					continue
				}
				roles, _ := change.NewValue.([]any)
				for _, value := range roles {
					role, _ := value.(map[string]any)
					if role["id"] == a.RoleID {
						return key == discordgo.AuditLogChangeKeyRoleAdd && entry.UserID == botID && entry.Reason == reason, nil
					}
				}
			}
		}
		if len(entries) < limit {
			return false, fmt.Errorf("role change not visible in audit log")
		}
		before = entries[len(entries)-1].ID
	}
}
