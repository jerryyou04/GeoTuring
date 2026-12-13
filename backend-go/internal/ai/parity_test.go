package ai

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"reflect"
	"testing"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
	"github.com/jerryyou04/GeoTuring/backend-go/internal/realtime"
)

// Compare the complete JSON bodies sent by both adapters for the same round.
func TestNodeOpenRouterParity(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js unavailable")
	}
	raw, err := exec.CommandContext(t.Context(), node, "testdata/requests.cjs").CombinedOutput()
	if err != nil {
		t.Fatalf("reference adapter: %v %s", err, raw)
	}
	var want, got []map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	tr := transport(func(req *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		got = append(got, body)
		if body["session_id"] == nil {
			return content(`{"verdict":"human"}`), nil
		}
		return content("hello"), nil
	})
	cfg, err := load(env(map[string]string{
		"OPENROUTER_API_KEY":      "test",
		"OPENROUTER_CHAT_PROMPT":  "chat {{#OPENING}}first{{/OPENING}}{{#REPLY}}next{{/REPLY}}",
		"OPENROUTER_GUESS_PROMPT": "judge",
	}))
	if err != nil {
		t.Fatal(err)
	}
	r := router{cfg, &http.Client{Transport: tr}}
	for _, family := range []game.ModelFamily{game.ChatGPT, game.Gemini, game.Claude, game.Grok} {
		j := realtime.AIJob{MatchKey: "key", Model: family}
		if _, err = r.reply(t.Context(), j); err != nil {
			t.Fatal(err)
		}
		j.Messages = []realtime.Line{{Author: game.AI, Text: "hey"}, {Author: game.Human, Text: "howdy"}}
		if _, err = r.reply(t.Context(), j); err != nil {
			t.Fatal(err)
		}
		if _, err = r.guess(t.Context(), j); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("Go sent %d requests, Node sent %d", len(got), len(want))
	}
	for i := range got {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("request %d: Go %+v, Node %+v", i, got[i], want[i])
		}
	}
}
