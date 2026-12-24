package bot

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

type triggersBody struct {
	Triggers []webTrigger `json:"triggers"`
}

func TestWebTriggers(t *testing.T) {
	w := newWebTest(t)
	mod := w.session(tMod)
	post := func(what string, body map[string]string) *httptest.ResponseRecorder {
		return w.json("POST", "/api/triggers/"+what, mod, body)
	}
	values := func(name string, want ...string) {
		t.Helper()
		if got, _ := w.db.TriggerValues(name); !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	wantStatus(t, w.do("GET", "/api/triggers", nil, nil, ""), http.StatusUnauthorized, "no login")
	if rec := w.do("GET", "/api/triggers", mod, nil, ""); !strings.Contains(rec.Body.String(), `"triggers":[]`) {
		t.Errorf("no triggers = %s", rec.Body)
	}

	// Add.
	wantStatus(t, post("add", map[string]string{"name": "Rules", "value": " Read #rules "}), 200, "new trigger")
	wantStatus(t, post("add", map[string]string{"name": "rules", "value": "No spam"}), 200, "second response")
	values("rules", "No spam", "Read #rules")
	if got := w.sent(tChModLog); !contains(got, "added the trigger `rules`") || !contains(got, "No spam") {
		t.Errorf("mod log = %v", got)
	}
	for what, body := range map[string]map[string]string{
		"no name":         {"name": "", "value": "x"},
		"a space":         {"name": "two words", "value": "x"},
		"a command":       {"name": "trigger", "value": "x"},
		"a long name":     {"name": strings.Repeat("x", 101), "value": "x"},
		"no response":     {"name": "new", "value": " \n"},
		"a long response": {"name": "new", "value": strings.Repeat("é", 2001)},
	} {
		wantStatus(t, post("add", body), 400, what)
	}
	wantStatus(t, post("add", map[string]string{"name": "rules", "value": "No spam"}), 409, "the same response")
	wantStatus(t, post("add", map[string]string{"name": "long", "value": strings.Repeat("é", 2000)}), 200, "2000 characters")

	// An old trigger that never fires is marked, and can still be changed.
	if _, err := w.db.AddTriggerValue("two words", "old"); err != nil {
		t.Fatal(err)
	}
	list := decode[triggersBody](t, w.do("GET", "/api/triggers", mod, nil, "")).Triggers
	if len(list) != 3 || list[1].Name != "rules" || list[1].Blocked != "" || len(list[1].Values) != 2 || list[2].Blocked == "" {
		t.Errorf("list = %+v", list)
	}

	// Edit.
	edit := func(old, value string) *httptest.ResponseRecorder {
		return post("edit", map[string]string{"name": "rules", "old": old, "value": value})
	}
	wantStatus(t, edit("No spam", "No spam, please"), 200, "edit")
	values("rules", "No spam, please", "Read #rules")
	wantStatus(t, edit("No spam", "again"), 404, "edit a response that is gone")
	wantStatus(t, edit("Read #rules", "No spam, please"), 409, "edit to a response that is there")
	wantStatus(t, edit("Read #rules", ""), 400, "edit to nothing")
	values("rules", "No spam, please", "Read #rules")

	// Remove a response, then the trigger.
	wantStatus(t, post("remove", map[string]string{"name": "rules", "old": "nope"}), 404, "remove an unknown response")
	wantStatus(t, post("remove", map[string]string{"name": "rules", "old": "Read #rules"}), 200, "a mod removes a response")
	values("rules", "No spam, please")
	w.api.reset()
	wantStatus(t, post("delete", map[string]string{"name": "rules"}), 200, "a mod deletes a trigger")
	values("rules")
	if got := w.sent(tChModLog); !contains(got, "No spam, please") {
		t.Errorf("the mod log does not keep the deleted text: %v", got)
	}
	wantStatus(t, post("delete", map[string]string{"name": "rules"}), 404, "delete it again")
}

func TestWebTriggerFile(t *testing.T) {
	w := newWebTest(t)
	mod := w.session(tMod)
	wantStatus(t, w.do("GET", "/api/triggers/export", mod, nil, ""), 404, "nothing to export")
	for _, kv := range [][2]string{{"a", "x <b>&"}, {"a", "y"}, {"b", "z"}} {
		if _, err := w.db.AddTriggerValue(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	rec := w.do("GET", "/api/triggers/export", mod, nil, "")
	wantStatus(t, rec, 200, "export")
	if !strings.Contains(rec.Header().Get("Content-Disposition"), "triggers-export.json") {
		t.Errorf("headers = %v", rec.Header())
	}
	file := strings.TrimSuffix(rec.Body.String(), "]\n") + `, {"name": "Two Words", "values": ["q"]}, {"name": ""}]`

	send := func(data, confirm string) *httptest.ResponseRecorder {
		return w.uploadNamed("/api/triggers/import", mod, "t.json", []byte(data), map[string]string{"confirm": confirm})
	}
	if err := w.db.DeleteTrigger("b"); err != nil {
		t.Fatal(err)
	}
	rec = send(file, "")
	wantStatus(t, rec, 200, "check a file")
	plan := decode[map[string]int](t, rec)
	if plan["responses"] != 2 || plan["names"] != 2 || plan["duplicates"] != 2 || plan["malformed"] != 1 || plan["blocked"] != 1 {
		t.Errorf("plan = %v", plan)
	}
	if v, _ := w.db.TriggerValues("b"); len(v) != 0 {
		t.Error("the check already imported the file")
	}
	wantStatus(t, send(file, "true"), 200, "import")
	if v, _ := w.db.TriggerValues("two words"); !slices.Equal(v, []string{"q"}) {
		t.Errorf("two words = %q", v)
	}
	wantStatus(t, send(file, "true"), 400, "nothing new")
	wantStatus(t, send("{nope", ""), 400, "not JSON")
	wantStatus(t, send(`{"name":"a"}`, ""), 400, "not a list")
	w.config(map[string]string{"TRIGGER_IMPORT_MAX_MB": "1"})
	wantStatus(t, send(strings.Repeat(" ", 1<<20+1), ""), http.StatusRequestEntityTooLarge, "a large file")
	wantStatus(t, send(strings.Repeat(" ", 3<<20), ""), http.StatusRequestEntityTooLarge, "a much larger file")
}

func TestWebAutoreacts(t *testing.T) {
	w := newWebTest(t)
	g, err := w.s.State.Guild(tGuild)
	if err != nil {
		t.Fatal(err)
	}
	g.Emojis = []*discordgo.Emoji{{ID: "123", Name: "blob", Available: true}, {ID: "124", Name: "dance", Animated: true, Available: true}, {ID: "125", Name: "lost"}}
	mod := w.session(tMod)
	post := func(what, phrase, emote string) *httptest.ResponseRecorder {
		return w.json("POST", "/api/autoreacts/"+what, mod, map[string]string{"phrase": phrase, "emote": emote})
	}
	type body struct {
		Autoreacts []webAutoreact `json:"autoreacts"`
		Emotes     []string       `json:"emotes"`
	}
	rec := post("add", "Pizza Time", " 🍕 ")
	wantStatus(t, rec, 200, "add")
	got := decode[body](t, rec)
	if len(got.Autoreacts) != 1 || got.Autoreacts[0] != (webAutoreact{"pizzatime", "🍕"}) {
		t.Errorf("autoreacts = %+v", got.Autoreacts)
	}
	if !slices.Equal(got.Emotes, []string{"<:blob:123>", "<a:dance:124>"}) {
		t.Errorf("emotes = %v", got.Emotes)
	}
	wantStatus(t, post("add", "pizza time", "🍕"), 409, "the same phrase")
	wantStatus(t, post("add", "  ", "🍕"), 400, "no phrase")
	wantStatus(t, post("add", strings.Repeat("x", 201), "🍕"), 400, "a long phrase")
	for _, emote := range []string{"", "pizza", "🍕🍕", "<:other:999>", ":other:", "1"} {
		wantStatus(t, post("add", "bad", emote), 400, "emote "+emote)
	}
	// Standard emojis with more than one code point.
	for i, emote := range []string{"❤️", "👍🏽", "1️⃣", "👩‍🚀", "🇫🇷"} {
		wantStatus(t, post("add", "emoji"+string(rune('a'+i)), emote), 200, "emote "+emote)
	}

	wantStatus(t, post("edit", "pizzatime", ":dance:"), 200, "edit by name")
	w.api.reset()
	w.say(tUser, tChGeneral, "is it PIZZA time yet", false)
	w.expectCall(1, "PUT", "/channels/"+tChGeneral+"/messages/[0-9]+/reactions/dance:124/@me")
	wantStatus(t, post("edit", "nothing", "🍕"), 404, "edit an unknown phrase")

	wantStatus(t, post("remove", "pizzatime", ""), 200, "remove")
	wantStatus(t, post("remove", "pizzatime", ""), 404, "remove it again")
	if got := w.sent(tChModLog); !contains(got, "removed the autoreact for `pizzatime`") {
		t.Errorf("mod log = %v", got)
	}

	// Without the Message Content option, only the triggers work.
	w.env.MessageContent = false
	wantStatus(t, w.do("GET", "/api/autoreacts", mod, nil, ""), http.StatusServiceUnavailable, "autoreacts off")
	wantStatus(t, post("add", "x", "🍕"), http.StatusServiceUnavailable, "autoreacts off")
	wantStatus(t, w.do("GET", "/api/triggers", mod, nil, ""), 200, "triggers stay on")
	me := decode[struct {
		Off map[string]string `json:"off"`
	}](t, w.do("GET", "/api/me", mod, nil, ""))
	if me.Off["autoreacts"] == "" || me.Off["triggers"] != "" {
		t.Errorf("off = %v", me.Off)
	}
}
