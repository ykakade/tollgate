package preflight

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"runtime"
	"strings"
	"testing"
	"weak"
)

func TestDecode(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantModel  string
		wantStream bool
		wantErr    error
	}{
		{"anthropic", `{"model":"claude-x","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`, "claude-x", false, nil},
		{"stream true", `{"stream":true,"model":"m"}`, "m", true, nil},
		{"stream null", `{"stream":null,"model":"m"}`, "m", false, nil},
		{"whitespace", " \n{ \"model\" : \"m\" , \"stream\" : false }\n", "m", false, nil},
		{"escaped model", `{"model":"a\u0062c"}`, "abc", false, nil},
		{"nested model is ignored", `{"metadata":{"model":"x"},"model":"m"}`, "m", false, nil},
		{"not JSON", `{"model":`, "", false, ErrNotJSON},
		{"trailing data", `{"model":"m"} {}`, "", false, ErrNotJSON},
		{"duplicate model", `{"model":"a","model":"b"}`, "", false, ErrNotJSON},
		{"array", `[1]`, "", false, ErrNotObject},
		{"no model", `{"messages":[]}`, "", false, ErrNoModel},
		{"empty model", `{"model":""}`, "", false, ErrNoModel},
		{"model number", `{"model":5}`, "", false, ErrNoModel},
		{"stream string", `{"model":"m","stream":"yes"}`, "", false, ErrStream},
		{"empty", ``, "", false, ErrNotJSON},
	}
	for _, tt := range tests {
		r, err := Decode([]byte(tt.body))
		if tt.wantErr != nil {
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("%s: err = %v, want %v", tt.name, err, tt.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if r.Model != tt.wantModel || r.Stream != tt.wantStream {
			t.Errorf("%s: got model %q stream %v, want %q %v", tt.name, r.Model, r.Stream, tt.wantModel, tt.wantStream)
		}
	}
}

func TestRewrite(t *testing.T) {
	tests := []struct {
		name         string
		body         string
		model        string
		includeUsage bool
		want         string
	}{
		{"no change", `{"model":"m","stream":true}`, "m", false, `{"model":"m","stream":true}`},
		{"model", `{"model": "m" ,"x":1}`, "provider-m", false, `{"model": "provider-m" ,"x":1}`},
		{"model with quote", `{"model":"m"}`, `a"b`, false, `{"model":"a\"b"}`},
		{"add stream_options", `{"model":"m","stream":true}`, "m", true, `{"stream_options":{"include_usage":true},"model":"m","stream":true}`},
		{"add stream_options with space", "{ \"model\":\"m\"}", "m", true, "{\"stream_options\":{\"include_usage\":true}, \"model\":\"m\"}"},
		{"null stream_options", `{"model":"m","stream_options":null}`, "m", true, `{"model":"m","stream_options":{"include_usage":true}}`},
		{"empty stream_options", `{"model":"m","stream_options":{ }}`, "m", true, `{"model":"m","stream_options":{"include_usage":true }}`},
		{"other option", `{"model":"m","stream_options":{"x":1}}`, "m", true, `{"model":"m","stream_options":{"include_usage":true,"x":1}}`},
		{"usage false", `{"model":"m","stream_options":{"include_usage": false}}`, "m", true, `{"model":"m","stream_options":{"include_usage": true}}`},
		{"usage true", `{"model":"m","stream_options":{"include_usage":true}}`, "m", true, `{"model":"m","stream_options":{"include_usage":true}}`},
		{"stream_options not object", `{"model":"m","stream_options":5}`, "m", true, `{"model":"m","stream_options":5}`},
		{"both edits", `{"stream_options":{},"model":"m"}`, "n", true, `{"stream_options":{"include_usage":true},"model":"n"}`},
		{"both edits model first", `{"model":"m","stream_options":{"a":true}}`, "longer-name", true, `{"model":"longer-name","stream_options":{"include_usage":true,"a":true}}`},
	}
	for _, tt := range tests {
		body := []byte(tt.body)
		r, err := Decode(body)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		got, err := r.Rewrite(tt.model, tt.includeUsage)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if string(got) != tt.want {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, got, tt.want)
		}
		if string(body) != tt.body {
			t.Errorf("%s: Rewrite changed the input body", tt.name)
		}
	}
}

func TestDecodeMaxTokens(t *testing.T) {
	for _, tt := range []struct {
		body string
		want int64
	}{
		{`{"model":"m","max_tokens":1024}`, 1024},
		{`{"model":"m"}`, 0},
		{`{"model":"m","max_completion_tokens":300,"max_tokens":20}`, 300},
		{`{"max_tokens":20,"max_completion_tokens":null,"model":"m"}`, 20},
		{`{"model":"m","max_tokens":1.5}`, 0},
		{`{"model":"m","max_tokens":-4}`, 0},
		{`{"model":"m","max_tokens":"9"}`, 0},
		{`{"model":"m","max_tokens":1e3}`, 0},
		{`{"model":"m","max_tokens":99999999999999999999}`, 0},
		{`{"model":"m","metadata":{"max_tokens":7}}`, 0},
		{`{"model":"m","max_output_tokens":512}`, 512},
		{`{"model":"m","max_output_tokens":0,"max_tokens":20}`, 20},
	} {
		r, err := Decode([]byte(tt.body))
		if err != nil {
			t.Errorf("Decode(%s): %v", tt.body, err)
			continue
		}
		if r.MaxTokens != tt.want {
			t.Errorf("Decode(%s).MaxTokens = %d, want %d", tt.body, r.MaxTokens, tt.want)
		}
	}
	if _, err := Decode([]byte(`{"model":"m","max_tokens":[}`)); !errors.Is(err, ErrNotJSON) {
		t.Errorf("Decode() of a bad max_tokens: err = %v, want ErrNotJSON", err)
	}
}

func TestEstimateInputTokens(t *testing.T) {
	for n, want := range map[int]int64{0: 0, 1: 1, 4: 1, 5: 2, 4000: 1000} {
		if got := EstimateInputTokens(n); got != want {
			t.Errorf("EstimateInputTokens(%d) = %d, want %d", n, got, want)
		}
	}
}

func TestEstimateInputTokensImages(t *testing.T) {
	big := strings.Repeat("iVBORw0K", 50_000) // 400,000 bytes of base64
	small := strings.Repeat("iVBORw0K", 100)  // 800 bytes
	for _, tt := range []struct {
		name string
		body string
		// images is the token estimate of the images, and data the
		// bytes of their JSON strings with the quotes.
		images int64
		data   int
	}{
		{"text only", `{"model":"m","messages":[{"role":"user","content":"base64 is a word here"}]}`, 0, 0},
		{
			"anthropic image",
			`{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + big + `"}},{"type":"text","text":"what is this?"}]}]}`,
			MaxImageTokens, len(big) + 2,
		},
		{
			"anthropic image, data first, with spaces",
			`{"model":"m","messages":[{"role":"user","content":[{"type": "image", "source": {"data": "` + big + `", "media_type": "image/jpeg", "type": "base64"}}]}]}`,
			MaxImageTokens, len(big) + 2,
		},
		{
			"two images in a tool result",
			`{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + big + `"}},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + big + `"}}]}]}]}`,
			2 * MaxImageTokens, 2 * (len(big) + 2),
		},
		{
			"small image counts its bytes",
			`{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + small + `"}}]}]}`,
			EstimateInputTokens(len(small) + 2), len(small) + 2,
		},
		{
			"a PDF stays in the estimate",
			`{"model":"m","messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"` + big + `"}}]}]}`,
			0, 0,
		},
		{
			"chat completions data URL",
			`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + big + `","detail":"high"}}]}]}`,
			MaxImageTokens, len(big) + len("data:image/png;base64,") + 2,
		},
		{
			"responses input_image",
			`{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/webp;base64,` + big + `"}]}]}`,
			MaxImageTokens, len(big) + len("data:image/webp;base64,") + 2,
		},
		{
			"an image URL is text",
			`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png?base64"}}]}]}`,
			0, 0,
		},
	} {
		r, err := Decode([]byte(tt.body))
		if err != nil {
			t.Fatalf("%s: Decode() error: %v", tt.name, err)
		}
		n := len(tt.body)
		want := EstimateInputTokens(n-tt.data) + tt.images
		if got := r.EstimateInputTokens(n); got != want {
			t.Errorf("%s: EstimateInputTokens() = %d, want %d", tt.name, got, want)
		}
		if got := r.EstimateInputTokens(n); got > EstimateInputTokens(n) {
			t.Errorf("%s: EstimateInputTokens() = %d is more than the byte estimate %d", tt.name, got, EstimateInputTokens(n))
		}
	}
	// A body size below the image bytes does not go below the images.
	r, err := Decode([]byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + big + `"}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := r.EstimateInputTokens(10); got != MaxImageTokens {
		t.Errorf("EstimateInputTokens(10) = %d, want %d", got, MaxImageTokens)
	}
}

func TestVertexBody(t *testing.T) {
	const v = "vertex-2023-10-16"
	for _, tt := range []struct{ name, body, want string }{
		{"model first", `{"model":"m","max_tokens":5}`, `{"anthropic_version":"vertex-2023-10-16","max_tokens":5}`},
		{"model first with space", "{ \"model\" : \"m\" ,\n \"max_tokens\":5}", "{\"anthropic_version\":\"vertex-2023-10-16\",\n \"max_tokens\":5}"},
		{"model last", `{"max_tokens":5, "model":"m"}`, `{"anthropic_version":"vertex-2023-10-16","max_tokens":5}`},
		{"model in the middle", `{"a":1,"model":"m","b":2}`, `{"anthropic_version":"vertex-2023-10-16","a":1,"b":2}`},
		{"only model", `{"model":"m"}`, `{"anthropic_version":"vertex-2023-10-16"}`},
		{"version in body", `{"anthropic_version":"x","model":"m"}`, `{"anthropic_version":"x"}`},
		{"nested model stays", `{"model":"m","metadata":{"model":"keep"}}`, `{"anthropic_version":"vertex-2023-10-16","metadata":{"model":"keep"}}`},
	} {
		body := []byte(tt.body)
		r, err := Decode(body)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		got, err := r.VertexBody(v)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if string(got) != tt.want {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, got, tt.want)
		}
		if string(body) != tt.body {
			t.Errorf("%s: VertexBody changed the input body", tt.name)
		}
	}
}

func TestMessages(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		want []string
	}{
		{"array", `{"model":"m","messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b"}]}`, []string{`{"role":"user","content":"a"}`, `{"role":"assistant","content":"b"}`}},
		{"white space", "{\"messages\" : [ \n{\"a\":1} ,\t[2] ] ,\"model\":\"m\"}", []string{`{"a":1}`, `[2]`}},
		{"empty array", `{"model":"m","messages":[]}`, nil},
		{"not an array", `{"model":"m","messages":"text"}`, nil},
		{"no messages", `{"model":"m"}`, nil},
	} {
		r, err := Decode([]byte(tt.body))
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		var got []string
		for i := range r.MessageCount() {
			got = append(got, string(r.Message(i)))
		}
		if len(got) != len(tt.want) {
			t.Fatalf("%s: messages %q, want %q", tt.name, got, tt.want)
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("%s: message %d = %s, want %s", tt.name, i, got[i], tt.want[i])
			}
		}
	}
	if _, err := Decode([]byte(`{"model":"m","messages":[{"a":}]}`)); !errors.Is(err, ErrNotJSON) {
		t.Errorf("Decode() of bad messages: err = %v, want ErrNotJSON", err)
	}
}

func FuzzPreflightDecode(f *testing.F) {
	f.Add([]byte(`{"model":"m","stream":true,"messages":[]}`))
	f.Add([]byte(`{"model":"m","stream_options":{"include_usage":false,"x":[1,{"y":null}]}}`))
	f.Add([]byte(`{"stream_options":null,"model":"\u00e9"}`))
	f.Add([]byte(`[{"model":"m"}]`))
	f.Fuzz(func(t *testing.T, body []byte) {
		r, err := Decode(body)
		if err != nil {
			return
		}
		if h := r.PrefixHash(); h != "" && len(h) != 32 {
			t.Fatalf("PrefixHash = %q, want 32 hex digits", h)
		}
		for i := range r.MessageCount() {
			if !jsontext.Value(r.Message(i)).IsValid() {
				t.Fatalf("Message(%d) = %q, not a JSON value", i, r.Message(i))
			}
		}
		out, err := r.Rewrite("new-model", true)
		if err != nil {
			t.Fatalf("Rewrite: %v", err)
		}
		if !jsontext.Value(out).IsValid() {
			t.Fatalf("Rewrite made JSON that is not valid: %s", out)
		}
		vb, err := r.VertexBody("vertex-2023-10-16")
		if err != nil {
			t.Fatalf("VertexBody: %v", err)
		}
		var top map[string]jsontext.Value
		if err := json.Unmarshal(vb, &top); err != nil {
			t.Fatalf("VertexBody made JSON that is not valid: %v\nbody: %s", err, vb)
		}
		if _, ok := top["model"]; ok || top["anthropic_version"] == nil {
			t.Fatalf("VertexBody: model or anthropic_version is wrong: %s", vb)
		}
		r2, err := Decode(out)
		if err != nil {
			t.Fatalf("Decode after Rewrite: %v\nbody: %s", err, out)
		}
		if r2.Model != "new-model" || r2.Stream != r.Stream {
			t.Fatalf("after Rewrite: model %q stream %v, want new-model %v", r2.Model, r2.Stream, r.Stream)
		}
		var opts struct {
			StreamOptions jsontext.Value `json:"stream_options"`
		}
		if err := json.Unmarshal(out, &opts); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if opts.StreamOptions.Kind() == '{' {
			var so struct {
				IncludeUsage bool `json:"include_usage"`
			}
			if err := json.Unmarshal(opts.StreamOptions, &so); err == nil && !so.IncludeUsage {
				t.Fatalf("include_usage is not true: %s", out)
			}
		}
	})
}

func TestPrefixHash(t *testing.T) {
	hash := func(body string) string {
		t.Helper()
		r, err := Decode([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		return r.PrefixHash()
	}
	turn1 := `{"model":"m","system":"Be brief.","messages":[{"role":"user","content":"Fix the bug."}]}`
	turn2 := `{"model":"m2","max_tokens":9,"system":"Be brief.","messages":[{"role":"user","content":"Fix the bug."},{"role":"assistant","content":"Done."},{"role":"user","content":"Thanks."}]}`
	h := hash(turn1)
	if len(h) != 32 || h != hash(turn2) {
		t.Errorf("two turns of one session have the hashes %q and %q", h, hash(turn2))
	}
	for _, other := range []string{
		`{"model":"m","system":"Be long.","messages":[{"role":"user","content":"Fix the bug."}]}`,
		`{"model":"m","system":"Be brief.","messages":[{"role":"user","content":"Fix the test."}]}`,
		`{"model":"m","messages":[{"role":"user","content":"Fix the bug."}]}`,
	} {
		if hash(other) == h {
			t.Errorf("a different session has the same hash: %s", other)
		}
	}
	openai1 := `{"model":"g","messages":[{"role":"system","content":"S"},{"role":"user","content":"U"}]}`
	openai2 := `{"model":"g","messages":[{"role":"system","content":"S"},{"role":"user","content":"U"},{"role":"assistant","content":"A"}]}`
	if hash(openai1) == "" || hash(openai1) != hash(openai2) {
		t.Errorf("OpenAI turns have the hashes %q and %q", hash(openai1), hash(openai2))
	}
	for _, none := range []string{
		`{"model":"m"}`,
		`{"model":"m","messages":[]}`,
		`{"model":"m","messages":[{"role":"system","content":"S"}]}`,
		`{"model":"m","messages":"text"}`,
	} {
		if got := hash(none); got != "" {
			t.Errorf("PrefixHash(%s) = %q, want empty", none, got)
		}
	}
}

func TestPrefixHashResponses(t *testing.T) {
	hash := func(body string) string {
		t.Helper()
		r, err := Decode([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		return r.PrefixHash()
	}
	turn1 := `{"model":"g","instructions":"Be brief.","input":[{"type":"message","role":"developer","content":"D"},{"type":"message","role":"user","content":"U"}]}`
	turn2 := `{"model":"g","instructions":"Be brief.","input":[{"type":"message","role":"developer","content":"D"},{"type":"message","role":"user","content":"U"},{"type":"function_call_output","call_id":"c","output":"ok"}]}`
	h := hash(turn1)
	if len(h) != 32 || h != hash(turn2) {
		t.Errorf("two turns of one session have the hashes %q and %q", h, hash(turn2))
	}
	if other := `{"model":"g","instructions":"Be long.","input":[{"type":"message","role":"developer","content":"D"},{"type":"message","role":"user","content":"U"}]}`; hash(other) == h {
		t.Errorf("a different session has the same hash: %s", other)
	}
	if text := hash(`{"model":"g","input":"Say hello."}`); len(text) != 32 || text == hash(`{"model":"g","input":"Say bye."}`) {
		t.Errorf("text input hash = %q", text)
	}

	// The prompt_cache_key member names the conversation, so it has
	// priority over the input.
	key1 := hash(`{"model":"g","prompt_cache_key":"conv-1","input":[{"role":"user","content":"U"}]}`)
	key1b := hash(`{"model":"g","input":[{"role":"user","content":"V"}],"prompt_cache_key":"conv-1"}`)
	key2 := hash(`{"model":"g","prompt_cache_key":"conv-2","input":[{"role":"user","content":"U"}]}`)
	if len(key1) != 32 || key1 != key1b || key1 == key2 || key1 == hash(`{"model":"g","input":[{"role":"user","content":"U"}]}`) {
		t.Errorf("prompt_cache_key hashes: %q %q %q", key1, key1b, key2)
	}
	// A Chat Completions body keeps the hash of its messages.
	chat := `{"model":"g","messages":[{"role":"user","content":"U"}]}`
	if hash(chat) != hash(`{"model":"g","prompt_cache_key":"conv-1","messages":[{"role":"user","content":"U"}]}`) {
		t.Error("prompt_cache_key changed the hash of a Chat Completions body")
	}
	for _, none := range []string{
		`{"model":"g","input":[]}`,
		`{"model":"g","input":[{"role":"developer","content":"D"}]}`,
		`{"model":"g","prompt_cache_key":"","input":[]}`,
	} {
		if got := hash(none); got != "" {
			t.Errorf("PrefixHash(%s) = %q, want empty", none, got)
		}
	}
}

func TestReleaseBody(t *testing.T) {
	body := []byte(`{"model":"m","stream":true,"max_tokens":7,"system":"` + strings.Repeat("x", 64<<10) + `"}`)
	size := len(body)
	r, err := Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	p := weak.Make(&body[0])
	body = nil
	if r.Model != "m" || !r.Stream || r.MaxTokens != 7 {
		t.Fatalf("fields = %q %v %d", r.Model, r.Stream, r.MaxTokens)
	}
	want := r.EstimateInputTokens(size)
	r.ReleaseBody()
	for range 5 {
		runtime.GC()
		if p.Value() == nil {
			break
		}
		runtime.Gosched()
	}
	if p.Value() != nil {
		t.Fatal("ReleaseBody kept the request body")
	}
	if r.Model != "m" || !r.Stream || r.MaxTokens != 7 || r.EstimateInputTokens(size) != want {
		t.Fatal("ReleaseBody changed the fields that later steps read")
	}
	runtime.KeepAlive(r)
}
