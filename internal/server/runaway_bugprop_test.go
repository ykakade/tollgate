package server

import (
	"encoding/json/jsontext"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
)

// bugpropCall is one tool call of a generated agent conversation.
type bugpropCall struct {
	name, args, out string
}

// bugpropTurn is one step of a generated agent conversation: a tool turn
// with calls, or a person's message and an assistant text answer.
type bugpropTurn struct {
	calls []bugpropCall
	// user, if not "", is a message of a person before the turn.
	user string
	// answer, if not "", is an assistant text answer before user.
	answer string
}

// bugpropConversation returns a random agent conversation. Each agent has a
// favorite tool call that it sends again in most turns, so that some
// conversations are runaways and some are not.
func bugpropConversation(r *rand.Rand) []bugpropTurn {
	names := []string{"shell", "apply_patch"}
	args := []string{`{"cmd":"go test ./..."}`, `{"cmd":"make build","dir":"web"}`}
	outs := []string{
		"--- FAIL: TestX (0.01s)\nFAIL",
		"error: cannot find module\nexit status 1",
		"ok  \tpkg\t0.012s",
		"build 37% done",
		"Exit code: 2\nWall time: 1.2 seconds\nOutput:\nmake: *** [all] Error 2",
	}
	pick := func() bugpropCall {
		return bugpropCall{names[r.IntN(len(names))], args[r.IntN(len(args))], outs[r.IntN(len(outs))]}
	}
	favorite := pick()
	turns := make([]bugpropTurn, 1+r.IntN(12))
	for i := range turns {
		if r.IntN(10) == 0 {
			turns[i].user = "Try another way."
			if r.IntN(2) == 0 {
				turns[i].answer = "I will look at the error."
			}
		}
		for range 1 + r.IntN(2) {
			c := favorite
			if r.IntN(10) < 3 {
				c = pick()
			}
			turns[i].calls = append(turns[i].calls, c)
		}
	}
	return turns
}

func bugpropQuote(s string) string {
	b, err := jsontext.AppendQuote(nil, s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// chatBody returns the Chat Completions request of the conversation.
func chatBody(turns []bugpropTurn) string {
	msgs := []string{`{"role":"user","content":"Fix the failing test."}`}
	id := 0
	for _, t := range turns {
		if t.answer != "" {
			msgs = append(msgs, `{"role":"assistant","content":`+bugpropQuote(t.answer)+`}`)
		}
		if t.user != "" {
			msgs = append(msgs, `{"role":"user","content":`+bugpropQuote(t.user)+`}`)
		}
		var calls, results []string
		for _, c := range t.calls {
			id++
			cid := fmt.Sprintf("call_%d", id)
			calls = append(calls, fmt.Sprintf(`{"id":%q,"type":"function","function":{"name":%q,"arguments":%s}}`, cid, c.name, bugpropQuote(c.args)))
			results = append(results, fmt.Sprintf(`{"role":"tool","tool_call_id":%q,"content":%s}`, cid, bugpropQuote(c.out)))
		}
		msgs = append(msgs, `{"role":"assistant","content":null,"tool_calls":[`+strings.Join(calls, ",")+`]}`)
		msgs = append(msgs, results...)
	}
	return `{"model":"gpt-test","max_tokens":10,"messages":[` + strings.Join(msgs, ",") + `]}`
}

// responsesBody returns the Responses API request of the conversation, as
// Codex CLI sends it.
func responsesBody(turns []bugpropTurn) string {
	items := []string{`{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix the failing test."}]}`}
	id := 0
	for _, t := range turns {
		if t.answer != "" {
			items = append(items, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":`+bugpropQuote(t.answer)+`}]}`)
		}
		if t.user != "" {
			items = append(items, `{"type":"message","role":"user","content":[{"type":"input_text","text":`+bugpropQuote(t.user)+`}]}`)
		}
		items = append(items, `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"gAAAA"}`)
		var outs []string
		for _, c := range t.calls {
			id++
			cid := fmt.Sprintf("call_%d", id)
			items = append(items, fmt.Sprintf(`{"type":"function_call","call_id":%q,"name":%q,"arguments":%s}`, cid, c.name, bugpropQuote(c.args)))
			outs = append(outs, fmt.Sprintf(`{"type":"function_call_output","call_id":%q,"output":%s}`, cid, bugpropQuote(c.out)))
		}
		items = append(items, outs...)
	}
	return `{"model":"gpt-test","max_output_tokens":10,"input":[` + strings.Join(items, ",") + `]}`
}

// TestRunawaySameForChatAndResponses checks that runaway agent detection
// gives the same answer for a conversation in the Chat Completions API and
// the same conversation in the Responses API. Before b911fb4, Responses
// API requests were not checked, so the detection was off for Codex CLI.
func TestRunawaySameForChatAndResponses(t *testing.T) {
	const chatReply = `{"id":"c","object":"chat.completion","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`
	const responsesReply = `{"id":"resp_1","object":"response","status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}`
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/responses") {
			_, _ = w.Write([]byte(responsesReply))
			return
		}
		_, _ = w.Write([]byte(chatReply))
	})
	e := newEnv(t, up, setup{})
	r := rand.New(rand.NewPCG(0xb911fb4, 3))
	var stopped, passed int
	for i := range 150 {
		turns := bugpropConversation(r)
		if i == 0 {
			turns = make([]bugpropTurn, 5)
			for j := range turns {
				turns[j].calls = []bugpropCall{{"shell", `{"cmd":"go test ./..."}`, "Exit code: 1\n--- FAIL: TestX"}}
			}
		}
		chat, _ := e.postSession("/v1/chat/completions", fmt.Sprintf("chat-%d", i), chatBody(turns))
		resp, _ := e.postSession("/v1/responses", fmt.Sprintf("responses-%d", i), responsesBody(turns))
		if chat.StatusCode != resp.StatusCode {
			t.Fatalf("conversation %d: Chat Completions status %d, Responses API status %d; want the same (turns: %+v)",
				i, chat.StatusCode, resp.StatusCode, turns)
		}
		switch chat.StatusCode {
		case http.StatusUnprocessableEntity:
			stopped++
		case http.StatusOK:
			passed++
		default:
			t.Fatalf("conversation %d: status %d", i, chat.StatusCode)
		}
	}
	// The generator must make both kinds of conversations.
	if stopped == 0 || passed == 0 {
		t.Fatalf("%d conversations stopped and %d passed; the generator must make both", stopped, passed)
	}
	t.Logf("%d conversations stopped, %d passed", stopped, passed)
}
