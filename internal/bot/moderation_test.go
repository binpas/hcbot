package bot

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/binpas/hcbot/internal/db"
)

const (
	selfTimeoutTestMember = "/guilds/" + tGuild + "/members/" + tUser
	selfTimeoutTestRoles  = "/guilds/" + tGuild + "/members/[^/]+/roles/[^/]+"
	selfTimeoutTestRole   = selfTimeoutTestMember + "/roles/" + tRoleMuted
	selfTimeoutTestAudit  = "/guilds/" + tGuild + "/audit-logs"
)

type selfTimeoutTestTimer struct {
	id    int64
	runAt time.Time
}

func (tb *testBot) selfTimeoutTimers(want int) []selfTimeoutTestTimer {
	tb.t.Helper()
	conn, err := sql.Open("sqlite", tb.dbPath)
	if err != nil {
		tb.t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	rows, err := conn.Query("SELECT id, run_at FROM scheduled_actions WHERE action = ? ORDER BY id", db.ActionSelfTimeout)
	if err != nil {
		tb.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var timers []selfTimeoutTestTimer
	for rows.Next() {
		var timer selfTimeoutTestTimer
		var runAt string
		if err := rows.Scan(&timer.id, &runAt); err != nil {
			tb.t.Fatal(err)
		}
		timer.runAt, err = time.Parse(db.SentenceTimeFormat, runAt)
		if err != nil {
			tb.t.Fatal(err)
		}
		timers = append(timers, timer)
	}
	if err := rows.Err(); err != nil {
		tb.t.Fatal(err)
	}
	if len(timers) != want {
		tb.t.Fatalf("self-timeout timers = %+v, want %d", timers, want)
	}
	return timers
}

func (tb *testBot) makeSelfTimeoutDue(id int64) {
	tb.t.Helper()
	tb.sqlExec("UPDATE scheduled_actions SET run_at = datetime('now', '-1 minute') WHERE id = ?", id)
}

func (tb *testBot) expectSelfTimeoutAuditQueries(limit string, cursors ...string) {
	tb.t.Helper()
	for i, call := range tb.expectCall(len(cursors), http.MethodGet, selfTimeoutTestAudit) {
		if i >= len(cursors) {
			break
		}
		want := url.Values{"action_type": {"25"}, "limit": {limit}} // MEMBER_ROLE_UPDATE
		if cursors[i] != "" {
			want.Set("before", cursors[i])
		}
		if call.Query != want.Encode() {
			tb.t.Errorf("audit query %d = %q, want %q", i, call.Query, want.Encode())
		}
	}
}

func TestSelfTimeout(t *testing.T) {
	t.Setenv("MUTED_ROLE_ID", "")
	for _, tc := range []struct {
		name    string
		minutes int
	}{
		{"explicit", 15},
		{"default", 10},
		{"minimum", 1},
		{"maximum", 1440},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb := newTestBot(t)
			tb.config(map[string]string{"MUTED_ROLE": tRoleMuted})
			tb.setMemberRoles(tUser, tRoleKeep)
			duration := time.Duration(tc.minutes) * time.Minute
			earliest := time.Now().Add(duration).Truncate(time.Second)
			if tc.name == "default" {
				tb.run(tUser, "timeout")
			} else {
				tb.run(tUser, "timeout", intOpt("minutes", tc.minutes))
			}
			latest := time.Now().Add(duration)
			tb.expect(true, "Enjoy your break", fmt.Sprintf("%d min", tc.minutes), "can remove it sooner")
			if replies := tb.replies(); len(replies) != 2 || replies[0].Kind != "defer" || !replies[0].Ephemeral {
				t.Fatalf("expected an ephemeral defer and the final edit, got %+v", replies)
			}
			tb.expectCall(1, http.MethodGet, selfTimeoutTestMember)
			tb.expectSelfTimeoutAuditQueries("1", "")
			tb.expectCall(0, http.MethodPatch, "/guilds/"+tGuild+"/members/.*")
			tb.expectCall(0, http.MethodDelete, selfTimeoutTestRoles)
			timer := tb.selfTimeoutTimers(1)[0]
			if timer.runAt.Before(earliest) || timer.runAt.After(latest) {
				t.Errorf("deadline = %s, want %s to %s", timer.runAt, earliest, latest)
			}
			wantReason := fmt.Sprintf("Self-requested break (timer %d)", timer.id)
			if calls := tb.expectCall(1, http.MethodPut, selfTimeoutTestRoles); len(calls) == 1 &&
				(calls[0].Path != selfTimeoutTestRole || calls[0].Reason != wantReason) {
				t.Errorf("role grant = %+v, want %s with reason %q", calls[0], selfTimeoutTestRole, wantReason)
			}
			if tc.name != "explicit" {
				return
			}

			tb.api.reset()
			tb.setMemberRoles(tUser, tRoleKeep, tRoleMuted)
			tb.run(tUser, "timeout", intOpt("minutes", 5))
			tb.expect(true, "You already have the MUTED role.")
			tb.expectCall(0, http.MethodPut, selfTimeoutTestRoles)
			tb.expectCall(0, http.MethodGet, selfTimeoutTestAudit)
			if got := tb.selfTimeoutTimers(1)[0]; got != timer {
				t.Errorf("second request changed timer from %+v to %+v", timer, got)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		role  string
		opts  []*discordgo.ApplicationCommandInteractionDataOption
		setup func(*testBot)
		want  string
	}{
		{name: "zero", role: tRoleMuted, opts: []*discordgo.ApplicationCommandInteractionDataOption{intOpt("minutes", 0)}, want: "between 1 and 1440"},
		{name: "over maximum", role: tRoleMuted, opts: []*discordgo.ApplicationCommandInteractionDataOption{intOpt("minutes", 1441)}, want: "between 1 and 1440"},
		{name: "unset role", want: "The MUTED role is not set."},
		{name: "stale role", role: "424242", want: "The MUTED role is not set."},
		{name: "everyone", role: tGuild, want: "The configured MUTED role cannot be assigned."},
		{name: "managed role", role: tRoleBoost, want: "The configured MUTED role cannot be assigned."},
		{name: "member lookup failed", role: tRoleMuted, setup: func(tb *testBot) {
			tb.api.fail(http.MethodGet, selfTimeoutTestMember)
		}, want: "I couldn't check your roles."},
		{name: "existing staff mute", role: tRoleMuted, setup: func(tb *testBot) {
			// The role was set outside this bot, so it is absent from the cache.
			tb.api.on(http.MethodGet, selfTimeoutTestMember, http.StatusOK, fmt.Sprintf(`{"roles":[%q]}`, tRoleMuted))
		}, want: "You already have the MUTED role."},
		{name: "audit denied", role: tRoleMuted, setup: func(tb *testBot) {
			tb.api.fail(http.MethodGet, selfTimeoutTestAudit)
		}, want: "I couldn't read the server audit log."},
		{name: "insert failed", role: tRoleMuted, setup: func(tb *testBot) {
			tb.sqlExec(`CREATE TRIGGER reject_self_timeout BEFORE INSERT ON scheduled_actions
				WHEN NEW.action = 'self_timeout' BEGIN SELECT RAISE(FAIL, 'test insert failure'); END`)
		}, want: "I couldn't save your self-timeout timer. The MUTED role was not added."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb := newTestBot(t)
			if tc.role != "" {
				tb.config(map[string]string{"MUTED_ROLE": tc.role})
			}
			if tc.setup != nil {
				tc.setup(tb)
			}
			tb.run(tUser, "timeout", tc.opts...)
			tb.expect(true, tc.want)
			tb.expectCall(0, http.MethodPut, selfTimeoutTestRoles)
			tb.expectCall(0, http.MethodPatch, "/guilds/"+tGuild+"/members/.*")
			tb.selfTimeoutTimers(0)
		})
	}

	for _, tc := range []struct {
		name   string
		status int
		body   string
		keep   int
	}{
		{"role write denied", http.StatusForbidden, `{"code":50013}`, 0},
		{"unknown guild", http.StatusNotFound, `{"code":10004}`, 0},
		{"unknown member", http.StatusNotFound, `{"code":10007}`, 0},
		{"unknown role", http.StatusNotFound, `{"code":10011}`, 0},
		{"ambiguous role write", http.StatusBadGateway, `{}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb := newTestBot(t)
			tb.config(map[string]string{"MUTED_ROLE": tRoleMuted})
			tb.api.on(http.MethodPut, selfTimeoutTestRole, tc.status, tc.body)
			tb.run(tUser, "timeout")
			tb.expect(true, "I couldn't confirm that I added the MUTED role.")
			tb.expectCall(1, http.MethodPut, selfTimeoutTestRole)
			tb.expectCall(0, http.MethodDelete, selfTimeoutTestRoles)
			tb.expectCall(0, http.MethodPatch, "/guilds/"+tGuild+"/members/.*")
			if tc.keep == 0 {
				tb.sqlExec("UPDATE scheduled_actions SET run_at = datetime('now', '-1 minute') WHERE action = ?", db.ActionSelfTimeout)
				if due, err := tb.db.DueActions(); err != nil || len(due) != 0 {
					t.Errorf("rejected grant left a due timer: %+v, %v", due, err)
				}
			}
			tb.selfTimeoutTimers(tc.keep)
		})
	}
}

func TestSelfTimeoutExpiry(t *testing.T) {
	type grant struct {
		*selfTimeoutTestTimer
		stamp  time.Time
		reason string
	}
	snowflake := func(stamp time.Time, seq int) string {
		return fmt.Sprint(((stamp.UnixMilli() - 1420070400000) << 22) + int64(seq))
	}
	entry := func(id, target, actor, change, role, reason string) string {
		return fmt.Sprintf(`{"id":%q,"target_id":%q,"user_id":%q,"action_type":25,"reason":%q,"changes":[{"key":%q,"new_value":[{"id":%q}]}]}`,
			id, target, actor, reason, change, role)
	}
	audit := func(entries ...string) string {
		return `{"audit_log_entries":[` + strings.Join(entries, ",") + `]}`
	}
	firstEntry := func(g grant) string {
		return entry(snowflake(g.stamp, 0), tUser, tBot, "$add", tRoleMuted, g.reason)
	}
	start := func(t *testing.T) (*testBot, grant) {
		t.Helper()
		tb := newTestBot(t)
		tb.config(map[string]string{"MUTED_ROLE": tRoleMuted})
		tb.run(tUser, "timeout", intOpt("minutes", 15))
		calls := tb.expectCall(1, http.MethodPut, selfTimeoutTestRole)
		if len(calls) != 1 {
			t.FailNow()
		}
		timer := tb.selfTimeoutTimers(1)[0]
		tb.setMemberRoles(tUser, tRoleKeep, tRoleMuted)
		tb.api.reset()
		return tb, grant{&timer, time.Now(), calls[0].Reason}
	}
	expectRemoval := func(tb *testBot) {
		tb.t.Helper()
		calls := tb.expectCall(1, http.MethodDelete, selfTimeoutTestRoles)
		if len(calls) == 1 && (calls[0].Path != selfTimeoutTestRole || calls[0].Reason != "Self-timeout expired") {
			tb.t.Errorf("role removal = %+v", calls[0])
		}
		tb.expectCall(0, http.MethodPatch, "/guilds/"+tGuild+"/members/.*")
		tb.selfTimeoutTimers(0)
	}

	t.Run("persisted assignment", func(t *testing.T) {
		tb, g := start(t)
		tb.api.on(http.MethodGet, selfTimeoutTestAudit, http.StatusOK, audit(firstEntry(g)))
		tb.runScheduledActions()
		tb.expectCall(0, http.MethodDelete, selfTimeoutTestRoles)
		tb.expectCall(0, http.MethodGet, selfTimeoutTestMember)
		if got := tb.selfTimeoutTimers(1)[0]; got != *g.selfTimeoutTestTimer {
			t.Fatalf("timer changed before its deadline: %+v", got)
		}

		tb.config(map[string]string{"MUTED_ROLE": tRoleMOTD})
		tb.makeSelfTimeoutDue(g.id)
		reopened, err := db.Open(tb.dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reopened.Close() })
		tb.db = reopened
		tb.runScheduledActions()
		tb.expectCall(1, http.MethodGet, selfTimeoutTestMember)
		tb.expectSelfTimeoutAuditQueries("100", "")
		expectRemoval(tb)
		tb.api.reset()
		tb.runScheduledActions()
		tb.expectCall(0, http.MethodDelete, selfTimeoutTestRoles)
		tb.expectCall(0, http.MethodGet, selfTimeoutTestMember)
	})

	t.Run("early removal", func(t *testing.T) {
		tb, g := start(t)
		tb.setMemberRoles(tUser, tRoleKeep)
		tb.makeSelfTimeoutDue(g.id)
		tb.runScheduledActions()
		tb.expectCall(1, http.MethodGet, selfTimeoutTestMember)
		tb.expectCall(0, http.MethodGet, selfTimeoutTestAudit)
		tb.expectCall(0, http.MethodDelete, selfTimeoutTestRoles)
		tb.selfTimeoutTimers(0)
	})

	for _, tc := range []struct {
		name, actor, key string
	}{
		{"new staff grant", tMod, "$add"},
		{"new role removal", tBot, "$remove"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb, g := start(t)
			newer := entry(snowflake(g.stamp, 1), tUser, tc.actor, tc.key, tRoleMuted, g.reason)
			tb.api.on(http.MethodGet, selfTimeoutTestAudit, http.StatusOK, audit(newer, firstEntry(g)))
			tb.makeSelfTimeoutDue(g.id)
			tb.runScheduledActions()
			tb.expectSelfTimeoutAuditQueries("100", "")
			tb.expectCall(0, http.MethodDelete, selfTimeoutTestRoles)
			tb.selfTimeoutTimers(0)
		})
	}

	t.Run("later self-timeout", func(t *testing.T) {
		tb, old := start(t)
		tb.setMemberRoles(tUser, tRoleKeep)
		tb.run(tUser, "timeout")
		timers := tb.selfTimeoutTimers(2)
		calls := tb.expectCall(1, http.MethodPut, selfTimeoutTestRole)
		if len(calls) != 1 || timers[0].id != old.id || timers[1].id == old.id || calls[0].Reason == old.reason {
			t.Fatalf("second assignment did not get a distinct timer: %+v, %+v", timers, calls)
		}
		later := entry(snowflake(time.Now(), 1), tUser, tBot, "$add", tRoleMuted, calls[0].Reason)
		tb.setMemberRoles(tUser, tRoleKeep, tRoleMuted)
		tb.api.on(http.MethodGet, selfTimeoutTestAudit, http.StatusOK, audit(later, firstEntry(old)))
		tb.makeSelfTimeoutDue(old.id)
		tb.runScheduledActions()
		tb.expectCall(0, http.MethodDelete, selfTimeoutTestRoles)
		if got := tb.selfTimeoutTimers(1)[0]; got != timers[1] {
			t.Errorf("remaining timer = %+v, want %+v", got, timers[1])
		}
	})

	t.Run("audit pagination", func(t *testing.T) {
		tb, g := start(t)
		page := make([]string, 100)
		for i := range page {
			id := snowflake(g.stamp, len(page)-i)
			if i%2 == 0 {
				page[i] = entry(id, tUser, tMod, "$add", tRoleKeep, "unrelated role")
			} else {
				page[i] = entry(id, tTarget, tMod, "$add", tRoleMuted, "unrelated member")
			}
		}
		cursor := snowflake(g.stamp, 1)
		first, next := audit(page...), audit(firstEntry(g))
		fallback := tb.api.dynamic
		requests := 0
		tb.api.dynamic = func(call apiCall) (int, string, bool) {
			if call.Method == http.MethodGet && call.Path == selfTimeoutTestAudit {
				requests++
				q, _ := url.ParseQuery(call.Query)
				switch {
				case requests == 1 && q.Get("before") == "":
					return http.StatusOK, first, true
				case requests == 2 && q.Get("before") == cursor:
					return http.StatusOK, next, true
				default:
					return http.StatusBadRequest, `{}`, true
				}
			}
			return fallback(call)
		}
		tb.makeSelfTimeoutDue(g.id)
		tb.runScheduledActions()
		tb.expectSelfTimeoutAuditQueries("100", "", cursor)
		expectRemoval(tb)
	})

	for _, tc := range []struct {
		name, method, path string
		status, deletes    int
	}{
		{"audit entry not visible", http.MethodGet, selfTimeoutTestAudit, http.StatusOK, 0},
		{"audit read failed", http.MethodGet, selfTimeoutTestAudit, http.StatusForbidden, 0},
		{"member read failed", http.MethodGet, selfTimeoutTestMember, http.StatusForbidden, 0},
		{"role delete failed", http.MethodDelete, selfTimeoutTestRole, http.StatusBadGateway, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb, g := start(t)
			tb.api.on(http.MethodGet, selfTimeoutTestAudit, http.StatusOK, audit(firstEntry(g)))
			tb.api.onBody(tc.method, tc.path, "", 1, tc.status, `{}`)
			tb.makeSelfTimeoutDue(g.id)
			tb.runScheduledActions()
			tb.expectCall(tc.deletes, http.MethodDelete, selfTimeoutTestRoles)
			if pending := tb.selfTimeoutTimers(1)[0]; pending.id != g.id {
				t.Fatalf("pending timer = %+v, want ID %d", pending, g.id)
			}
			tb.api.reset()
			tb.runScheduledActions()
			tb.expectSelfTimeoutAuditQueries("100", "")
			expectRemoval(tb)
		})
	}

	t.Run("audit stops at creation time", func(t *testing.T) {
		tb, g := start(t)
		createdAt := g.stamp.UTC().Truncate(time.Second)
		tb.sqlExec("UPDATE scheduled_actions SET created_at = ? WHERE id = ?", createdAt.Format(db.SentenceTimeFormat), g.id)
		old := entry(snowflake(createdAt.Add(-time.Millisecond), 0), tUser, tBot, "$add", tRoleMuted, g.reason)
		tb.api.on(http.MethodGet, selfTimeoutTestAudit, http.StatusOK, audit(old))
		tb.makeSelfTimeoutDue(g.id)
		tb.runScheduledActions()
		tb.expectSelfTimeoutAuditQueries("100", "")
		tb.expectCall(0, http.MethodDelete, selfTimeoutTestRoles)
		tb.selfTimeoutTimers(1)
	})

	for _, tc := range []struct {
		name, createdAt string
	}{
		{"retention cutoff", time.Now().UTC().Add(-45 * 24 * time.Hour).Format(db.SentenceTimeFormat)},
		{"invalid creation time", "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb, g := start(t)
			tb.sqlExec("UPDATE scheduled_actions SET created_at = ? WHERE id = ?", tc.createdAt, g.id)
			tb.makeSelfTimeoutDue(g.id)
			tb.runScheduledActions()
			tb.expectCall(0, http.MethodGet, selfTimeoutTestMember)
			tb.expectCall(0, http.MethodGet, selfTimeoutTestAudit)
			tb.expectCall(0, http.MethodDelete, selfTimeoutTestRoles)
			tb.selfTimeoutTimers(0)
		})
	}

	t.Run("member rejoined", func(t *testing.T) {
		tb, g := start(t)
		createdAt := g.stamp.UTC().Truncate(time.Second)
		tb.sqlExec("UPDATE scheduled_actions SET created_at = ? WHERE id = ?", createdAt.Format(db.SentenceTimeFormat), g.id)
		tb.api.on(http.MethodGet, selfTimeoutTestMember, http.StatusOK, fmt.Sprintf(`{"roles":[%q,%q],"joined_at":%q}`,
			tRoleKeep, tRoleMuted, createdAt.Add(time.Second).Format(time.RFC3339)))
		tb.makeSelfTimeoutDue(g.id)
		tb.runScheduledActions()
		tb.expectCall(1, http.MethodGet, selfTimeoutTestMember)
		tb.expectCall(0, http.MethodGet, selfTimeoutTestAudit)
		tb.expectCall(0, http.MethodDelete, selfTimeoutTestRoles)
		tb.selfTimeoutTimers(0)
	})

	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"unknown member", `{"code":10007}`, http.StatusNotFound},
		{"unknown guild", `{"code":10004}`, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb, g := start(t)
			tb.api.on(http.MethodGet, selfTimeoutTestMember, tc.status, tc.body)
			tb.makeSelfTimeoutDue(g.id)
			tb.runScheduledActions()
			tb.expectCall(1, http.MethodGet, selfTimeoutTestMember)
			tb.expectCall(0, http.MethodGet, selfTimeoutTestAudit)
			tb.expectCall(0, http.MethodDelete, selfTimeoutTestRoles)
			tb.selfTimeoutTimers(0)
		})
	}

	for _, code := range []int{10004, 10007, 10011} {
		t.Run(fmt.Sprintf("role delete returns %d", code), func(t *testing.T) {
			tb, g := start(t)
			tb.api.on(http.MethodGet, selfTimeoutTestAudit, http.StatusOK, audit(firstEntry(g)))
			tb.api.on(http.MethodDelete, selfTimeoutTestRole, http.StatusNotFound, fmt.Sprintf(`{"code":%d}`, code))
			tb.makeSelfTimeoutDue(g.id)
			tb.runScheduledActions()
			expectRemoval(tb)
		})
	}
}

func TestBanKick(t *testing.T) {
	tb := newTestBot(t)
	tb.run(tMod, "ban", userOpt("member", tTarget), strOpt("reason", "spam"))
	tb.expect(false, "Member Banned", "target", "spam")
	if c := tb.expectCall(1, "PUT", "/guilds/100/bans/"+tTarget); len(c) == 1 && c[0].Reason != "spam" {
		t.Errorf("ban reason not sent: %+v", c[0])
	}
	if log := tb.sent(tChModLog); !contains(log, "Member Banned") || !contains(log, "Jump to context") {
		t.Errorf("mod log = %v", log)
	}

	tb.run(tMod, "kick", userOpt("member", tTarget))
	tb.expect(false, "Member Kicked", noReason)
	if c := tb.expectCall(1, "DELETE", "/guilds/100/members/"+tTarget); len(c) == 1 && c[0].Reason != noReason {
		t.Errorf("kick audit reason = %q", c[0].Reason)
	}

	tb.run(tMod, "kick", userOpt("member", "999999"))
	tb.expect(true, memberNotFound)

	tb.api.fail("PUT", "/guilds/100/bans/.*")
	tb.run(tMod, "ban", userOpt("member", tTarget))
	tb.expect(true, "I couldn't ban target")
}

func TestTempbanSchedulesUnban(t *testing.T) {
	tb := newTestBot(t)
	tb.run(tMod, "tempban", userOpt("member", tTarget), intOpt("duration", 30), strOpt("reason", "cool off"))
	tb.expect(false, "Temp-Banned", "30 min", "cool off")
	if c := tb.expectCall(1, "PUT", "/guilds/100/bans/"+tTarget); len(c) == 1 &&
		c[0].Reason != "[Temp-ban: 30 min] cool off" {
		t.Errorf("tempban reason missing: %+v", c[0])
	}
	if due, _ := tb.db.DueActions(); len(due) != 0 {
		t.Fatalf("unban due too early: %+v", due)
	}

	// A zero-minute tempban is due at once; the loop unbans and logs it.
	tb.run(tMod, "tempban", userOpt("member", tVIPUser), intOpt("duration", 0))
	tb.runScheduledActions()
	tb.expectCall(1, "DELETE", "/guilds/100/bans/"+tVIPUser)
	if !contains(tb.sent(tChModLog), "Temp-Ban Expired") {
		t.Error("expiry not logged")
	}
	if due, _ := tb.db.DueActions(); len(due) != 0 {
		t.Error("action not removed after running")
	}

	// A failed unban is still removed, so it can't retry forever.
	tb.api.fail("DELETE", "/guilds/100/bans/.*")
	if err := tb.db.ScheduleAction(tGuild, tUser, "user", db.ActionUnban, "", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	tb.runScheduledActions()
	if due, _ := tb.db.DueActions(); len(due) != 0 {
		t.Error("failed action not removed")
	}
}

func TestMuteUnmute(t *testing.T) {
	tb := newTestBot(t)
	tb.run(tMod, "mute", userOpt("member", tTarget), intOpt("duration", 5))
	tb.expect(false, "Member Muted", "5 min")
	c := tb.expectCall(1, "PATCH", "/guilds/100/members/"+tTarget)
	if len(c) == 1 && c[0].JSON()["communication_disabled_until"] == nil {
		t.Error("mute sent no timeout")
	}

	tb.api.reset()
	tb.run(tMod, "unmute", userOpt("member", tTarget))
	tb.expect(false, "Member Unmuted")
	c = tb.expectCall(1, "PATCH", "/guilds/100/members/"+tTarget)
	if len(c) == 1 {
		if v, ok := c[0].JSON()["communication_disabled_until"]; !ok || v != nil {
			t.Errorf("unmute body = %s", c[0].Body)
		}
	}
	if log := tb.sent(tChModLog); !contains(log, "Member Unmuted") || contains(log, "Jump to context") {
		t.Errorf("unmute mod log = %v", log)
	}

	tb.api.fail("PATCH", "/guilds/100/members/.*")
	tb.run(tMod, "mute", userOpt("member", tTarget))
	tb.expect(true, "I couldn't mute")
}

func TestPurge(t *testing.T) {
	tb := newTestBot(t)
	now := time.Now().UTC()
	old := now.Add(-20 * 24 * time.Hour)
	msg := func(id, author string, ts time.Time) string {
		return fmt.Sprintf(`{"id":%q,"channel_id":%q,"timestamp":%q,"author":{"id":"1%s","username":%q,"discriminator":"0"}}`,
			id, tChGeneral, ts.Format(time.RFC3339), id, author)
	}
	tb.api.on("GET", "/channels/"+tChGeneral+"/messages", 200,
		"["+msg("1", "alice", now)+","+msg("2", "alice", now)+","+msg("3", "bob", now)+","+msg("4", "carol", old)+"]")

	tb.run(tMod, "purge", intOpt("amount", 4))
	tb.expect(true, "Deleted **4** messages")
	if r := tb.replies(); r[0].Kind != "defer" || !r[0].Ephemeral {
		t.Errorf("purge did not defer ephemerally: %+v", r[0])
	}
	if get := tb.api.find("GET", "/channels/"+tChGeneral+"/messages"); len(get) != 1 || !strings.Contains(get[0].Query, "limit=4") {
		t.Errorf("fetch = %+v", get)
	}
	bulk := tb.expectCall(1, "POST", "/channels/"+tChGeneral+"/messages/bulk-delete")
	if len(bulk) == 1 && !strings.Contains(string(bulk[0].Body), `"1","2","3"`) {
		t.Errorf("bulk delete body = %s", bulk[0].Body)
	}
	tb.expectCall(1, "DELETE", "/channels/"+tChGeneral+"/messages/4")
	if log := tb.sent(tChModLog); !contains(log, "**alice**: 2") || !contains(log, "**carol**: 1") {
		t.Errorf("purge mod log = %v", log)
	}

	tb.api.fail("GET", "/channels/"+tChGeneral+"/messages")
	tb.run(tMod, "purge")
	tb.expect(true, "couldn't read this channel's messages")
}

func TestMotd(t *testing.T) {
	tb := newTestBot(t)
	tb.run(tMod, "motd", userOpt("member", tTarget))
	tb.expect(false, "Member Of The Day")
	tb.expectCall(1, "PUT", "/guilds/100/members/"+tTarget+"/roles/"+tRoleMOTD)
	if err := tb.db.ScheduleAction(tGuild, tTarget, "target", db.ActionRemoveRole, tRoleMOTD, time.Now()); err != nil {
		t.Fatal(err)
	}
	tb.runScheduledActions()
	tb.expectCall(1, "DELETE", "/guilds/100/members/"+tTarget+"/roles/"+tRoleMOTD)
	if !contains(tb.sent(tChModLog), "MOTD Expired") {
		t.Error("MOTD expiry not logged")
	}

	tb.config(map[string]string{"MOTD_ROLE": "424242"})
	tb.run(tMod, "motd", userOpt("member", tTarget))
	tb.expect(true, "MOTD role not found")
}

func TestWarnFlow(t *testing.T) {
	tb := newTestBot(t)
	tb.config(map[string]string{"WARN_ARREST_THRESHOLD": "2", "WARN_KICK_THRESHOLD": "3", "WARN_ARREST_DURATION": "30"})

	tb.run(tMod, "warn add", userOpt("member", tTarget), strOpt("reason", "first"))
	tb.expect(false, "Member Warned", "first", "Total warnings:** 1")
	tb.expectCall(0, "PATCH", "/guilds/100/members/"+tTarget)

	tb.run(tMod, "warn add", userOpt("member", tTarget))
	tb.expect(false, "Auto-Arrested", "30m", "2 warnings")
	edit := tb.expectCall(1, "PATCH", "/guilds/100/members/"+tTarget)
	if len(edit) == 1 && strings.Join(rolesIn(edit[0]), ",") != tRoleKeep+","+tRoleJail {
		t.Errorf("auto-arrest roles = %v", rolesIn(edit[0]))
	}
	if s, _ := tb.db.ActiveSentence(tGuild, tTarget); s == nil || s.ReleaseAt == "" {
		t.Errorf("auto-arrest sentence = %+v", s)
	}

	tb.run(tMod, "warn add", userOpt("member", tTarget))
	tb.expect(false, "Auto-Kicked", "3 warnings")
	if c := tb.expectCall(1, "DELETE", "/guilds/100/members/"+tTarget); len(c) == 1 && c[0].Reason != "Auto-kick: reached 3 warnings" {
		t.Errorf("auto-kick reason = %q", c[0].Reason)
	}

	tb.run(tMod, "warn history", userOpt("member", tTarget))
	r := tb.expect(true, "Rap Sheet", "3 warning(s)", "first", noReason)
	if len(r.Embeds[0].Fields) != 3 {
		t.Errorf("rap sheet fields = %d", len(r.Embeds[0].Fields))
	}

	rows, _ := tb.db.Warnings(tTarget, tGuild)
	tb.run(tMod, "warn remove", intOpt("warning_id", int(rows[0].ID)))
	tb.expect(false, "Warning Removed")
	tb.run(tMod, "warn remove", intOpt("warning_id", int(rows[0].ID)))
	tb.expect(true, "No warning with ID")

	tb.run(tMod, "warn clear", userOpt("member", tTarget))
	tb.expect(false, "Warnings Cleared")
	tb.run(tMod, "rapsheet", userOpt("member", tTarget))
	tb.expect(true, "No warnings on record")
}

func TestWarnAutoArrestFailure(t *testing.T) {
	tb := newTestBot(t)
	tb.config(map[string]string{"WARN_ARREST_THRESHOLD": "1"})
	tb.api.fail("PATCH", "/guilds/100/members/.*")
	tb.run(tMod, "warn add", userOpt("member", tTarget))
	tb.expect(false, "Auto-Arrest Failed", "couldn't update")
	if s, _ := tb.db.ActiveSentence(tGuild, tTarget); s != nil {
		t.Error("sentence saved although the role change failed")
	}
}

func TestRapsheetCapsFields(t *testing.T) {
	tb := newTestBot(t)
	for i := 0; i < 30; i++ {
		if _, err := tb.db.AddWarning(tTarget, tGuild, fmt.Sprint("w", i)); err != nil {
			t.Fatal(err)
		}
	}
	tb.run(tMod, "rapsheet", userOpt("member", tTarget))
	r := tb.expect(true, "30 warning(s)", "showing the oldest 25")
	if len(r.Embeds[0].Fields) != 25 {
		t.Errorf("fields = %d", len(r.Embeds[0].Fields))
	}
}

func TestUserinfoRedirects(t *testing.T) {
	tb := newTestBot(t)
	tb.run(tMod, "userinfo", userOpt("member", tTarget))
	tb.expect(true, "Sent to "+channelMention(tChSens))
	if log := tb.sent(tChSens); !contains(log, "target") || !contains(log, "Roles (2)") {
		t.Errorf("sensitive log = %v", log)
	}

	tb.api.reset()
	tb.config(map[string]string{"SENSITIVE_LOG": "", "BIG_BROTHER": ""})
	tb.run(tMod, "userinfo")
	r := tb.replies()
	if len(r) != 2 || !strings.Contains(r[0].text(), "No sensitive-log channel") ||
		!strings.Contains(r[1].text(), "moddy") || !r[1].Ephemeral {
		t.Errorf("fallback replies = %+v", r)
	}
}

func TestServerinfo(t *testing.T) {
	tb := newTestBot(t)
	tb.run(tMod, "serverinfo")
	tb.expect(true, "Test Guild", userMention(tOwner), "Server ID: "+tGuild)
}

func TestHelp(t *testing.T) {
	tb := newTestBot(t)
	tb.run(tUser, "help")
	r := tb.expect(true, "Command Reference", "/timeout", "Give yourself the MUTED role")
	if strings.Contains(r.text(), "/ban") {
		t.Error("non-mod sees mod commands")
	}

	tb.config(map[string]string{"WARN_ARREST_THRESHOLD": "4"})
	text := tb.helpText(tMod)
	for _, want := range []string{"/timeout", "/ban", "/jail audit", "Auto-arrests at **4** warnings", "/markov reset"} {
		if !strings.Contains(text, want) {
			t.Errorf("mod help misses %q", want)
		}
	}
}

func TestAuditReasonEncoding(t *testing.T) {
	tb := newTestBot(t)
	reason := "100% spam — ünïcode 🚨 a/b"
	tb.run(tMod, "ban", userOpt("member", tTarget), strOpt("reason", reason))
	c := tb.expectCall(1, "PUT", "/guilds/100/bans/"+tTarget)
	if len(c) == 1 && c[0].Reason != reason {
		t.Errorf("decoded reason = %q, want %q", c[0].Reason, reason)
	}
}

// dmText returns the punishment DMs sent to the fake DM channel.
func dmText(tb *testBot) string { return strings.Join(tb.sent("7000"), "\n") }

func TestPunishmentDMs(t *testing.T) {
	tb := newTestBot(t)

	// Ban: the DM goes out before the ban, and does not name the mod.
	tb.run(tMod, "ban", userOpt("member", tTarget), strOpt("reason", "spam"))
	tb.expect(false, "Member Banned", "DM sent")
	dm := dmText(tb)
	for _, want := range []string{"banned", "Test Guild", "permanent", "spam"} {
		if !strings.Contains(dm, want) {
			t.Errorf("ban DM missing %q: %s", want, dm)
		}
	}
	if strings.Contains(dm, tMod) || strings.Contains(dm, "moddy") {
		t.Errorf("ban DM names the moderator: %s", dm)
	}
	calls := strings.Join(tb.callList(), "\n")
	if i, j := strings.Index(calls, "POST /channels/7000/messages"), strings.Index(calls, "PUT /guilds/100/bans/"); i < 0 || j < i {
		t.Errorf("DM not sent before the ban:\n%s", calls)
	}
	if !contains(tb.sent(tChModLog), "DM sent") {
		t.Error("mod log has no DM result")
	}

	// Tempban and mute: the length and end time.
	for _, cmd := range []string{"tempban", "mute"} {
		tb.api.reset()
		tb.run(tMod, cmd, userOpt("member", tTarget), intOpt("duration", 90), strOpt("reason", "cool off"))
		if dm := dmText(tb); !strings.Contains(dm, "1h 30m") || !strings.Contains(dm, "<t:") || !strings.Contains(dm, "cool off") {
			t.Errorf("%s DM = %s", cmd, dm)
		}
	}

	// Kick: no length.
	tb.api.reset()
	tb.run(tMod, "kick", userOpt("member", tTarget))
	if dm := dmText(tb); !strings.Contains(dm, "kicked") || strings.Contains(dm, "Length") || !strings.Contains(dm, noReason) {
		t.Errorf("kick DM = %s", dm)
	}

	// Jail: indefinite and timed.
	tb.api.reset()
	tb.run(tMod, "jail arrest", userOpt("member", tTarget), strOpt("reason", "rude"))
	tb.expect(false, "Member Arrested", "DM sent")
	if dm := dmText(tb); !strings.Contains(dm, "jailed") || !strings.Contains(dm, "indefinite") || !strings.Contains(dm, "rude") {
		t.Errorf("jail DM = %s", dm)
	}

	// Warn: the reason and the total.
	tb.api.reset()
	tb.run(tMod, "warn add", userOpt("member", tVIPUser), strOpt("reason", "noise"))
	if dm := dmText(tb); !strings.Contains(dm, "warned") || !strings.Contains(dm, "noise") || !strings.Contains(dm, "Total warnings:** 1") {
		t.Errorf("warn DM = %s", dm)
	}
}

func TestPunishmentDMFailures(t *testing.T) {
	tb := newTestBot(t)

	// The member does not accept DMs: the action still happens.
	tb.api.fail("POST", "/channels/7000/messages")
	tb.run(tMod, "mute", userOpt("member", tTarget), intOpt("duration", 5))
	tb.expect(false, "Member Muted", "DM failed")
	tb.expectCall(1, "PATCH", "/guilds/100/members/"+tTarget)

	// The ban fails after the DM: the DM is deleted.
	tb = newTestBot(t)
	tb.api.fail("PUT", "/guilds/100/bans/.*")
	tb.run(tMod, "ban", userOpt("member", tTarget))
	tb.expect(true, "I couldn't ban target")
	tb.expectCall(1, "DELETE", "/channels/7000/messages/8000")

	// The setting is off: no DM.
	tb = newTestBot(t)
	tb.config(map[string]string{"MOD_DM_PUNISHMENT": "off"})
	tb.run(tMod, "kick", userOpt("member", tTarget))
	r := tb.expect(false, "Member Kicked")
	if strings.Contains(r.Embeds[0].Description, "DM") {
		t.Errorf("kick reply has a DM note with the setting off: %s", r.Embeds[0].Description)
	}
	tb.expectCall(0, "POST", "/users/@me/channels")
}

func TestWarnAutoActionDMs(t *testing.T) {
	tb := newTestBot(t)
	tb.config(map[string]string{"WARN_ARREST_THRESHOLD": "1", "WARN_KICK_THRESHOLD": "2", "WARN_ARREST_DURATION": "30"})

	tb.run(tMod, "warn add", userOpt("member", tTarget))
	tb.expect(false, "Auto-Arrested", "DM sent")
	if dm := dmText(tb); !strings.Contains(dm, "jailed") || !strings.Contains(dm, "30m") || !strings.Contains(dm, "reached 1 warnings") {
		t.Errorf("auto-arrest DM = %s", dm)
	}

	tb.api.reset()
	tb.run(tMod, "warn add", userOpt("member", tTarget))
	tb.expect(false, "Auto-Kicked", "DM sent")
	if dm := dmText(tb); !strings.Contains(dm, "kicked") || !strings.Contains(dm, "Auto-kick: reached 2 warnings") {
		t.Errorf("auto-kick DM = %s", dm)
	}
}
