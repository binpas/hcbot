package bot

import (
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/binpas/hcbot/internal/db"
	"github.com/binpas/hcbot/internal/richtext"
)

// The Triggers area of the web interface: triggers and autoreacts. Mods can
// do everything here, also removals: /trigger and /autoreact let them do the
// same. There is no trash, so the mod log keeps the start of a removed text.
//
// The names and the texts go in the body, not in the path: they can have any
// character.

const (
	webTriggerNameMax = 100
	webTriggerTextMax = 2000 // the limit of a Discord message
	webPhraseMax      = 200
	webAuditTextMax   = 1000

	webAutoreactsOff = "Autoreacts are off on this bot, because they must read all messages. An operator must set ENABLE_MESSAGE_CONTENT_FEATURES."
	webTriggerGone   = "This trigger or response is not there now. Another mod possibly changed it. Reload the page."
)

type webTrigger struct {
	db.Trigger
	Blocked string `json:"blocked,omitempty"` // why it can never fire
}

func (b *Bot) registerWebTriggers(route func(string, webLevel, func(http.ResponseWriter, *http.Request, *webSession))) {
	route("GET /api/triggers", webMod, func(w http.ResponseWriter, _ *http.Request, _ *webSession) { b.webTriggers(w) })
	route("POST /api/triggers/add", webMod, b.webTriggerAdd)
	route("POST /api/triggers/edit", webMod, b.webTriggerEdit)
	route("POST /api/triggers/remove", webMod, b.webTriggerRemove)
	route("POST /api/triggers/delete", webMod, b.webTriggerDelete)
	route("GET /api/triggers/export", webMod, b.webTriggerExport)
	route("POST /api/triggers/import", webMod, b.webTriggerImport)

	autoreacts := func(pattern string, h func(http.ResponseWriter, *http.Request, *webSession)) {
		route(pattern, webMod, func(w http.ResponseWriter, r *http.Request, s *webSession) {
			if !b.env.MessageContent {
				webFail(w, http.StatusServiceUnavailable, webAutoreactsOff)
				return
			}
			h(w, r, s)
		})
	}
	autoreacts("GET /api/autoreacts", func(w http.ResponseWriter, _ *http.Request, _ *webSession) { b.webAutoreacts(w) })
	autoreacts("POST /api/autoreacts/add", b.webAutoreactAdd)
	autoreacts("POST /api/autoreacts/edit", b.webAutoreactEdit)
	autoreacts("POST /api/autoreacts/remove", b.webAutoreactRemove)
}

func webDBFailed(w http.ResponseWriter, what string, err error) {
	log.Printf("web: %s: %v", what, err)
	webFail(w, http.StatusInternalServerError, "The database did not work. Try again. If this continues, tell an operator.")
}

// ---- Triggers. ----

// webTriggers answers with all the triggers. Each change also answers with
// them.
func (b *Bot) webTriggers(w http.ResponseWriter) {
	list, err := b.db.Triggers()
	if err != nil {
		webDBFailed(w, "list triggers", err)
		return
	}
	out := make([]webTrigger, len(list))
	for i, t := range list {
		out[i] = webTrigger{Trigger: t, Blocked: b.triggerBlocked(t.Name)}
	}
	webJSON(w, http.StatusOK, map[string]any{"triggers": out})
}

type webTriggerReq struct {
	Name  string `json:"name"`
	Old   string `json:"old"` // the response to change
	Value string `json:"value"`
}

// webTriggerRead reads a request about a trigger, and the responses that the
// trigger has now.
func (b *Bot) webTriggerRead(w http.ResponseWriter, r *http.Request) (req webTriggerReq, values []string, ok bool) {
	if !webReadJSON(w, r, &req) {
		return req, nil, false
	}
	req.Name = strings.ToLower(req.Name)
	values, err := b.db.TriggerValues(req.Name)
	if err != nil {
		webDBFailed(w, "read trigger", err)
		return req, nil, false
	}
	return req, values, true
}

// webTriggerText checks a new response.
func webTriggerText(w http.ResponseWriter, raw string, values []string) (string, bool) {
	text := strings.TrimSpace(raw)
	switch {
	case text == "":
		webFail(w, http.StatusBadRequest, "Type the response.")
	case utf8.RuneCountInString(text) > webTriggerTextMax:
		webFail(w, http.StatusBadRequest, fmt.Sprintf("The response can have at most %d characters.", webTriggerTextMax))
	case slices.Contains(values, text):
		webFail(w, http.StatusConflict, "This trigger already has that response.")
	default:
		return text, true
	}
	return "", false
}

func (b *Bot) webTriggerAdd(w http.ResponseWriter, r *http.Request, s *webSession) {
	req, values, ok := b.webTriggerRead(w, r)
	if !ok {
		return
	}
	did := "added a response to the trigger"
	if len(values) == 0 {
		did = "added the trigger"
		problem := ""
		switch {
		case req.Name == "":
			problem = "Type the name of the trigger."
		case utf8.RuneCountInString(req.Name) > webTriggerNameMax:
			problem = fmt.Sprintf("The name can have at most %d characters.", webTriggerNameMax)
		default:
			problem = b.triggerBlocked(req.Name)
		}
		if problem != "" {
			webFail(w, http.StatusBadRequest, problem)
			return
		}
	}
	text, ok := webTriggerText(w, req.Value, values)
	if !ok {
		return
	}
	if _, err := b.db.AddTriggerValue(req.Name, text); err != nil {
		webDBFailed(w, "add trigger value", err)
		return
	}
	b.webAudit(s, fmt.Sprintf("%s `%s`: %s", did, req.Name, cutText(text, webAuditTextMax)))
	b.webTriggers(w)
}

func (b *Bot) webTriggerEdit(w http.ResponseWriter, r *http.Request, s *webSession) {
	req, values, ok := b.webTriggerRead(w, r)
	if !ok {
		return
	}
	if !slices.Contains(values, req.Old) {
		webFail(w, http.StatusNotFound, webTriggerGone)
		return
	}
	text, ok := webTriggerText(w, req.Value, values)
	if !ok {
		return
	}
	changed, err := b.db.EditTriggerValue(req.Name, req.Old, text)
	if err != nil {
		webDBFailed(w, "edit trigger value", err)
		return
	}
	if !changed { // another change came between the read and the write
		webFail(w, http.StatusConflict, webTriggerGone)
		return
	}
	b.webAudit(s, fmt.Sprintf("changed a response of the trigger `%s`\n**From:** %s\n**To:** %s", req.Name,
		cutText(req.Old, webAuditTextMax), cutText(text, webAuditTextMax)))
	b.webTriggers(w)
}

func (b *Bot) webTriggerRemove(w http.ResponseWriter, r *http.Request, s *webSession) {
	req, _, ok := b.webTriggerRead(w, r)
	if !ok {
		return
	}
	removed, err := b.db.RemoveTriggerValue(req.Name, req.Old)
	if err != nil {
		webDBFailed(w, "remove trigger value", err)
		return
	}
	if !removed {
		webFail(w, http.StatusNotFound, webTriggerGone)
		return
	}
	b.webAudit(s, fmt.Sprintf("removed a response of the trigger `%s`: %s", req.Name, cutText(req.Old, webAuditTextMax)))
	b.webTriggers(w)
}

func (b *Bot) webTriggerDelete(w http.ResponseWriter, r *http.Request, s *webSession) {
	req, values, ok := b.webTriggerRead(w, r)
	if !ok {
		return
	}
	if len(values) == 0 {
		webFail(w, http.StatusNotFound, webTriggerGone)
		return
	}
	if err := b.db.DeleteTrigger(req.Name); err != nil {
		webDBFailed(w, "delete trigger", err)
		return
	}
	b.webAudit(s, fmt.Sprintf("deleted the trigger `%s`, with %d response(s): %s", req.Name, len(values),
		cutText(strings.Join(values, " | "), webAuditTextMax)))
	b.webTriggers(w)
}

func (b *Bot) webTriggerExport(w http.ResponseWriter, _ *http.Request, _ *webSession) {
	list, err := b.db.Triggers()
	if err != nil {
		webDBFailed(w, "list triggers", err)
		return
	}
	if len(list) == 0 {
		webFail(w, http.StatusNotFound, "There are no triggers yet.")
		return
	}
	buf, err := triggerExport(list)
	if err != nil {
		log.Printf("web: encode export: %v", err)
		webFail(w, http.StatusInternalServerError, "I could not make the file.")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="`+triggerExportName+`"`)
	_, _ = w.Write(buf.Bytes())
}

// webTriggerImport reads an export file. Without "confirm", it only answers
// with what the import would do. The page then sends the file again.
func (b *Bot) webTriggerImport(w http.ResponseWriter, r *http.Request, s *webSession) {
	maxMB := max(b.cfg.Int("TRIGGER_IMPORT_MAX_MB"), 1)
	data, ok := webFile(w, r, maxMB)
	if !ok {
		return
	}
	if len(data) > maxMB<<20 {
		webFail(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("The file is larger than %d MB.", maxMB))
		return
	}
	job, malformed, problem, err := b.planTriggerImport(data)
	if err != nil {
		webDBFailed(w, "read trigger", err)
		return
	}
	if problem != "" {
		webFail(w, http.StatusBadRequest, strings.ReplaceAll(problem, "`", ""))
		return
	}
	if r.FormValue("confirm") != "true" {
		blocked := 0
		for _, t := range job.Entries {
			if b.triggerBlocked(strings.ToLower(t.Name)) != "" {
				blocked++
			}
		}
		webJSON(w, http.StatusOK, map[string]int{"responses": countResponses(job.Entries), "names": len(job.Entries),
			"duplicates": job.Duplicates, "malformed": malformed, "blocked": blocked})
		return
	}
	n, err := b.db.AddTriggers(job.Entries)
	if err != nil {
		webDBFailed(w, "import triggers", err)
		return
	}
	b.webAudit(s, fmt.Sprintf("imported %d trigger response(s) from a file, for %d trigger(s)", n, len(job.Entries)))
	b.webTriggers(w)
}

// ---- Autoreacts. ----

type webAutoreact struct {
	Phrase string `json:"phrase"`
	Emote  string `json:"emote"`
}

func (b *Bot) webServerEmotes() ([]*discordgo.Emoji, error) {
	g, err := b.s.State.Guild(b.env.GuildID)
	if err != nil {
		return nil, err
	}
	return g.Emojis, nil
}

func (b *Bot) webAutoreacts(w http.ResponseWriter) {
	rows, err := b.db.Autoreacts(b.env.GuildID)
	if err != nil {
		webDBFailed(w, "list autoreacts", err)
		return
	}
	server, err := b.webServerEmotes()
	if err != nil {
		webFail(w, http.StatusBadGateway, "I could not read the server from Discord. Try again.")
		return
	}
	list := make([]webAutoreact, len(rows))
	for i, a := range rows {
		list[i] = webAutoreact{Phrase: a.Phrase, Emote: a.Emote}
	}
	emotes := []string{}
	for _, e := range server {
		if e.Available {
			emotes = append(emotes, e.MessageFormat())
		}
	}
	webJSON(w, http.StatusOK, map[string]any{"autoreacts": list, "emotes": emotes})
}

// webEmote checks an emote without a test reaction (/autoreact reacts to its
// own reply): it must be a standard emoji or an emote of the server. ":name:"
// also works for an emote of the server.
func (b *Bot) webEmote(w http.ResponseWriter, raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if richtext.IsEmoji(raw) {
		return raw, true
	}
	server, err := b.webServerEmotes()
	if err != nil {
		webFail(w, http.StatusBadGateway, "I could not read the server from Discord. Try again.")
		return "", false
	}
	custom := customEmojiRE.FindStringSubmatch(raw)
	for _, e := range server {
		if (custom != nil && e.ID == custom[2]) || raw == ":"+e.Name+":" {
			return e.MessageFormat(), true
		}
	}
	webFail(w, http.StatusBadRequest, "That is not a standard emoji or an emote of this server.")
	return "", false
}

// webAutoreactRead reads a request about an autoreact, and tells if its
// phrase has one now.
func (b *Bot) webAutoreactRead(w http.ResponseWriter, r *http.Request) (req webAutoreact, exists, ok bool) {
	if !webReadJSON(w, r, &req) {
		return req, false, false
	}
	req.Phrase = normalise(req.Phrase)
	exists, err := b.db.AutoreactExists(b.env.GuildID, req.Phrase)
	if err != nil {
		webDBFailed(w, "find autoreact", err)
		return req, false, false
	}
	return req, exists, true
}

func (b *Bot) webAutoreactAdd(w http.ResponseWriter, r *http.Request, s *webSession) {
	req, exists, ok := b.webAutoreactRead(w, r)
	if !ok {
		return
	}
	switch {
	case req.Phrase == "":
		webFail(w, http.StatusBadRequest, "Type the word or phrase.")
		return
	case utf8.RuneCountInString(req.Phrase) > webPhraseMax:
		webFail(w, http.StatusBadRequest, fmt.Sprintf("The phrase can have at most %d characters.", webPhraseMax))
		return
	case exists:
		webFail(w, http.StatusConflict, "This phrase already has an autoreact. Open it in the list to change its emote.")
		return
	}
	emote, ok := b.webEmote(w, req.Emote)
	if !ok {
		return
	}
	if err := b.db.AddAutoreact(b.env.GuildID, emote, req.Phrase, s.userID); err != nil {
		webDBFailed(w, "add autoreact", err)
		return
	}
	b.webAudit(s, fmt.Sprintf("added the autoreact %s for `%s`", emote, req.Phrase))
	b.webAutoreacts(w)
}

func (b *Bot) webAutoreactEdit(w http.ResponseWriter, r *http.Request, s *webSession) {
	req, exists, ok := b.webAutoreactRead(w, r)
	if !ok {
		return
	}
	if !exists {
		webFail(w, http.StatusNotFound, "This autoreact is not there now. Reload the page.")
		return
	}
	emote, ok := b.webEmote(w, req.Emote)
	if !ok {
		return
	}
	if err := b.db.SetAutoreactEmote(b.env.GuildID, req.Phrase, emote); err != nil {
		webDBFailed(w, "edit autoreact", err)
		return
	}
	b.webAudit(s, fmt.Sprintf("changed the autoreact for `%s` to %s", req.Phrase, emote))
	b.webAutoreacts(w)
}

func (b *Bot) webAutoreactRemove(w http.ResponseWriter, r *http.Request, s *webSession) {
	req, _, ok := b.webAutoreactRead(w, r)
	if !ok {
		return
	}
	removed, err := b.db.RemoveAutoreact(b.env.GuildID, req.Phrase)
	if err != nil {
		webDBFailed(w, "remove autoreact", err)
		return
	}
	if !removed {
		webFail(w, http.StatusNotFound, "This autoreact is not there now. Reload the page.")
		return
	}
	b.webAudit(s, fmt.Sprintf("removed the autoreact for `%s`", req.Phrase))
	b.webAutoreacts(w)
}
