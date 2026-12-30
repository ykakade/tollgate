// Package preflight reads the few request fields that Tollgate needs, and
// makes small edits to the request body.
//
// The original body goes to the provider (ADR 0002). Decode does not decode
// the full body. It reads the tokens of the top-level object and skips the
// values that it does not need, such as the messages. Rewrite changes only
// the bytes of the fields that it edits (ADR 0017).
package preflight

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
)

// Errors of Decode.
var (
	ErrNotJSON   = errors.New("body is not valid json")
	ErrNotObject = errors.New("body is not a json object")
	ErrNoModel   = errors.New("model field is missing or not a string")
	ErrStream    = errors.New("stream field is not a boolean")
)

// span is a range of bytes in the body, from start to end.
type span struct {
	start, end int
}

// Request holds the fields of a request body that Tollgate reads.
type Request struct {
	// Model is the model name that the client sent.
	Model string
	// Stream is true if the client asked for a stream.
	Stream bool
	// MaxTokens is the output token limit of the request: max_tokens, or
	// max_completion_tokens of the Chat Completions API or
	// max_output_tokens of the Responses API, which have priority. It is 0
	// if the body has no limit, or a limit that is not a positive integer.
	MaxTokens int64

	body        []byte
	objectStart int // the offset after the "{" of the top-level object
	model       span
	// modelMember is the bytes to remove to remove the model member: its
	// name, its value and one comma.
	modelMember   span
	streamOptions span // zero if the body has no stream_options
	members       int
	// anthropicVersion is true if the body has an anthropic_version member.
	anthropicVersion bool
	// system and messages are the values of the system and messages
	// members, or zero.
	system, messages span
	// messageSpans holds one span for each element of the messages array.
	// It is empty if messages is not an array.
	messageSpans []span
	// inputSpans holds one span for each element of the input array of a
	// Responses API body. It is empty if input is not an array.
	inputSpans []span
	// instructions and input are the values of the instructions and input
	// members of a Responses API body, or zero.
	instructions, input span
	// promptCacheKey is the prompt_cache_key text of a Responses API body,
	// or "".
	promptCacheKey string
	// imageBytes is the number of body bytes of base64 image data, and
	// imageTokens the input token estimate of those images.
	imageBytes  int
	imageTokens int64
}

// Decode reads the fields of body. It returns an error that wraps one of
// the Err values if the body is not valid or has no model.
func Decode(body []byte) (*Request, error) {
	r := &Request{body: body}
	dec := jsontext.NewDecoder(bytes.NewBuffer(body))
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotJSON, err)
	}
	if tok.Kind() != '{' {
		return nil, ErrNotObject
	}
	r.objectStart = int(dec.InputOffset())
	hasModel := false
	var maxTokens, maxCompletion, maxOutput int64
	for dec.PeekKind() != '}' {
		// The offset is after the previous value and before its comma,
		// or after the "{" for the first member.
		memberStart := int(dec.InputOffset())
		tok, err := dec.ReadToken()
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotJSON, err)
		}
		r.members++
		// A token is valid only until the next read, so copy the name.
		name := tok.String()
		if name == "anthropic_version" {
			r.anthropicVersion = true
		}
		switch name {
		case "max_tokens", "max_completion_tokens", "max_output_tokens":
			v, err := dec.ReadValue()
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrNotJSON, err)
			}
			n := positiveInt(v)
			switch name {
			case "max_tokens":
				maxTokens = n
			case "max_completion_tokens":
				maxCompletion = n
			default:
				maxOutput = n
			}
		case "messages":
			var err error
			if r.messages, r.messageSpans, err = readList(dec); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrNotJSON, err)
			}
		case "input":
			var err error
			if r.input, r.inputSpans, err = readList(dec); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrNotJSON, err)
			}
		case "model", "stream", "stream_options", "system", "instructions", "prompt_cache_key":
			v, err := dec.ReadValue()
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrNotJSON, err)
			}
			end := int(dec.InputOffset())
			sp := span{end - len(v), end}
			switch name {
			case "model":
				if v.Kind() != '"' {
					return nil, ErrNoModel
				}
				m, err := jsontext.AppendUnquote(nil, v)
				if err != nil {
					return nil, fmt.Errorf("%w: %w", ErrNotJSON, err)
				}
				r.Model, r.model, hasModel = string(m), sp, true
				r.modelMember = span{memberStart, end}
				if memberStart == r.objectStart {
					// The first member has no comma before it, so remove
					// the comma after it.
					r.modelMember.end = commaAfter(body, end)
				}
			case "stream":
				switch v.Kind() {
				case 't':
					r.Stream = true
				case 'f', 'n':
					r.Stream = false
				default:
					return nil, ErrStream
				}
			case "stream_options":
				r.streamOptions = sp
			case "system":
				r.system = sp
			case "instructions":
				r.instructions = sp
			case "prompt_cache_key":
				if v.Kind() == '"' {
					if k, err := jsontext.AppendUnquote(nil, v); err == nil {
						r.promptCacheKey = string(k)
					}
				}
			}
		default:
			if err := dec.SkipValue(); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrNotJSON, err)
			}
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotJSON, err)
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: data after the object", ErrNotJSON)
	}
	if !hasModel || r.Model == "" {
		return nil, ErrNoModel
	}
	if bytes.Contains(body, []byte("base64")) {
		r.imageBytes, r.imageTokens = scanImages(body)
	}
	r.MaxTokens = maxTokens
	for _, n := range []int64{maxOutput, maxCompletion} {
		if n > 0 {
			r.MaxTokens = n
		}
	}
	return r, nil
}

// ReleaseBody drops the reference of r to the request body. After
// ReleaseBody, the fields Model, Stream, MaxTokens and EstimateInputTokens
// remain valid. The methods that read the request bytes, such as Message and
// Rewrite, are not valid.
func (r *Request) ReleaseBody() {
	r.body = nil
	r.messageSpans = nil
	r.inputSpans = nil
}

// readList reads the value of a member that can be an array, such as
// messages or input. It returns the span of the value and, if it is an
// array, the span of each element, so that later reads do not decode the
// body again.
func readList(dec *jsontext.Decoder) (span, []span, error) {
	if dec.PeekKind() != '[' {
		v, err := dec.ReadValue()
		if err != nil {
			return span{}, nil, err
		}
		end := int(dec.InputOffset())
		return span{end - len(v), end}, nil, nil
	}
	if _, err := dec.ReadToken(); err != nil {
		return span{}, nil, err
	}
	// The "[" is one byte, so it starts one byte before the offset.
	start := int(dec.InputOffset()) - 1
	var elems []span
	for dec.PeekKind() != ']' {
		v, err := dec.ReadValue()
		if err != nil {
			return span{}, nil, err
		}
		end := int(dec.InputOffset())
		elems = append(elems, span{end - len(v), end})
	}
	if _, err := dec.ReadToken(); err != nil {
		return span{}, nil, err
	}
	return span{start, int(dec.InputOffset())}, elems, nil
}

// MessageCount returns the number of elements of the messages array, or 0
// if the body has no messages array.
func (r *Request) MessageCount() int { return len(r.messageSpans) }

// Message returns the raw JSON of element i of the messages array. The
// result is part of the body: do not change it.
func (r *Request) Message(i int) []byte {
	sp := r.messageSpans[i]
	return r.body[sp.start:sp.end]
}

// Items is the input array of a Responses API body. Its methods have the
// same form as MessageCount and Message.
type Items struct{ r *Request }

// InputItems returns the elements of the input array of a Responses API
// body. It has no items if the body has no input array.
func (r *Request) InputItems() Items { return Items{r} }

// MessageCount returns the number of input items.
func (it Items) MessageCount() int { return len(it.r.inputSpans) }

// Message returns the raw JSON of input item i. The result is part of the
// body: do not change it.
func (it Items) Message(i int) []byte {
	sp := it.r.inputSpans[i]
	return it.r.body[sp.start:sp.end]
}

// PrefixHash returns a hash of the start of the prompt: the system member
// and the messages up to the first message with the role "user". Requests
// of one agent session share this prefix, and the provider prompt cache
// depends on it too (ADR 0027). PrefixHash returns "" if the body has no
// message with the role "user".
//
// A Responses API body has no messages member. For such a body, PrefixHash
// uses the prompt_cache_key member, if the body has one, because agents
// such as Codex CLI set it to the ID of the conversation. Otherwise it uses
// the instructions member and the input items up to the first item with
// the role "user", or the input text (ADR 0036).
//
// The result is 32 lowercase hex digits.
func (r *Request) PrefixHash() string {
	switch {
	case r.messages != (span{}):
		return r.listHash("system", r.system, "messages", r.messages)
	case r.promptCacheKey != "":
		sum := sha256.Sum256([]byte("prompt_cache_key\x00" + r.promptCacheKey))
		return hex.EncodeToString(sum[:16])
	case r.input != (span{}) && r.body[r.input.start] == '"':
		h := sha256.New()
		h.Write([]byte("instructions\x00"))
		h.Write(r.body[r.instructions.start:r.instructions.end])
		h.Write([]byte("\x00input\x00"))
		h.Write(r.body[r.input.start:r.input.end])
		return hex.EncodeToString(h.Sum(nil)[:16])
	case r.input != (span{}):
		return r.listHash("instructions", r.instructions, "input", r.input)
	}
	return ""
}

// listHash returns the hash of the head member and the items of the list
// member up to the first item with the role "user", or "" if the list has
// no such item.
func (r *Request) listHash(headName string, head span, listName string, list span) string {
	h := sha256.New()
	h.Write([]byte(headName + "\x00"))
	h.Write(r.body[head.start:head.end])
	h.Write([]byte("\x00" + listName + "\x00"))
	dec := jsontext.NewDecoder(bytes.NewBuffer(r.body[list.start:list.end]))
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '[' {
		return ""
	}
	for dec.PeekKind() == '{' {
		v, err := dec.ReadValue()
		if err != nil {
			return ""
		}
		h.Write(v)
		h.Write([]byte{0})
		var m struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(v, &m) == nil && m.Role == "user" {
			return hex.EncodeToString(h.Sum(nil)[:16])
		}
	}
	return ""
}

// commaAfter returns the offset after the comma that follows offset i,
// with only white space before it. If there is no such comma, it returns i.
func commaAfter(body []byte, i int) int {
	for j := i; j < len(body); j++ {
		switch body[j] {
		case ' ', '\t', '\n', '\r':
		case ',':
			return j + 1
		default:
			return i
		}
	}
	return i
}

// positiveInt returns the value of a JSON number that is a positive
// integer, or 0.
func positiveInt(v jsontext.Value) int64 {
	if v.Kind() != '0' {
		return 0
	}
	n, err := strconv.ParseInt(string(v), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// edit replaces the bytes of a span with text. An insert has start == end.
type edit struct {
	span
	text string
}

// Rewrite returns the body with the model changed to model, if it is
// different. If includeUsage is true, it also makes sure that
// stream_options.include_usage is true (ADR 0009). It never changes the body
// that Decode got: if there is no edit, it returns that body; else it
// returns a new slice.
func (r *Request) Rewrite(model string, includeUsage bool) ([]byte, error) {
	var edits []edit
	if model != r.Model {
		q, err := jsontext.AppendQuote(nil, model)
		if err != nil {
			return nil, fmt.Errorf("quote model: %w", err)
		}
		edits = append(edits, edit{r.model, string(q)})
	}
	if includeUsage {
		e, ok, err := r.includeUsageEdit()
		if err != nil {
			return nil, err
		}
		if ok {
			edits = append(edits, e)
		}
	}
	if len(edits) == 0 {
		return r.body, nil
	}
	return r.apply(edits), nil
}

// apply returns a copy of the body with the edits. Edits must not overlap.
// At the same offset, an insert comes before a replacement.
func (r *Request) apply(edits []edit) []byte {
	slices.SortStableFunc(edits, func(a, b edit) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return (a.end - a.start) - (b.end - b.start)
	})
	out := make([]byte, 0, len(r.body)+64)
	pos := 0
	for _, e := range edits {
		out = append(out, r.body[pos:e.start]...)
		out = append(out, e.text...)
		pos = e.end
	}
	return append(out, r.body[pos:]...)
}

// VertexBody returns the body for Claude on Vertex AI (ADR 0024): without
// the model member, because the URL names the model, and with an
// anthropic_version member with the value version, if the body has no
// anthropic_version member. Other bytes do not change.
func (r *Request) VertexBody(version string) ([]byte, error) {
	var edits []edit
	if !r.anthropicVersion {
		q, err := jsontext.AppendQuote(nil, version)
		if err != nil {
			return nil, fmt.Errorf("quote anthropic_version: %w", err)
		}
		text := `"anthropic_version":` + string(q)
		if r.members > 1 {
			text += ","
		}
		edits = append(edits, edit{span{r.objectStart, r.objectStart}, text})
	}
	edits = append(edits, edit{r.modelMember, ""})
	return r.apply(edits), nil
}

const includeUsageMember = `"include_usage":true`

// includeUsageEdit returns the edit that sets include_usage to true. The
// bool is false if no edit is necessary, or if stream_options has a type
// that the provider will refuse anyway.
func (r *Request) includeUsageEdit() (edit, bool, error) {
	so := r.streamOptions
	if so == (span{}) {
		return edit{span{r.objectStart, r.objectStart}, `"stream_options":{` + includeUsageMember + `},`}, true, nil
	}
	v := jsontext.Value(r.body[so.start:so.end])
	switch v.Kind() {
	case 'n':
		return edit{so, "{" + includeUsageMember + "}"}, true, nil
	case '{':
	default:
		return edit{}, false, nil
	}
	dec := jsontext.NewDecoder(bytes.NewBuffer(v))
	if _, err := dec.ReadToken(); err != nil {
		return edit{}, false, fmt.Errorf("read stream_options: %w", err)
	}
	inner := so.start + int(dec.InputOffset())
	empty := dec.PeekKind() == '}'
	for dec.PeekKind() != '}' {
		tok, err := dec.ReadToken()
		if err != nil {
			return edit{}, false, fmt.Errorf("read stream_options: %w", err)
		}
		name := tok.String()
		val, err := dec.ReadValue()
		if err != nil {
			return edit{}, false, fmt.Errorf("read stream_options: %w", err)
		}
		if name != "include_usage" {
			continue
		}
		if val.Kind() == 't' {
			return edit{}, false, nil
		}
		end := so.start + int(dec.InputOffset())
		return edit{span{end - len(val), end}, "true"}, true, nil
	}
	text := includeUsageMember
	if !empty {
		text += ","
	}
	return edit{span{inner, inner}, text}, true, nil
}

// bytesPerToken is the ratio that EstimateInputTokens uses. ADR 0003 asks
// for one ratio for each provider. Both providers use this value until
// measurements give better ratios.
const bytesPerToken = 4

// MaxImageTokens is the input token estimate of one base64 image. The
// providers count an image by its pixels, not by its bytes. Claude models
// use at most about 4,784 tokens for one image, and OpenAI models fewer.
// An image with less data counts its bytes as text (ADR 0038).
const MaxImageTokens = 4800

// EstimateInputTokens returns an estimate of the input tokens of a body
// with n bytes. Tollgate uses it when the provider reports no usage.
func EstimateInputTokens(n int) int64 {
	return int64((n + bytesPerToken - 1) / bytesPerToken)
}

// EstimateInputTokens returns an estimate of the input tokens of the body
// of r, sent with n bytes. n can differ from the size of the decoded body,
// for example after a change of the model name. The bytes of base64 image
// data do not count as text: each image counts at most MaxImageTokens.
func (r *Request) EstimateInputTokens(n int) int64 {
	return EstimateInputTokens(max(n-r.imageBytes, 0)) + r.imageTokens
}

// scanImages returns the number of bytes of base64 image data in body, and
// the token estimate of those images. An image is an object with "type":
// "base64", a media_type that starts with "image/" and a data string (the
// Messages API), or a string that is a data URL of an image (the OpenAI
// APIs). A document, such as a PDF, is not an image: the provider reads
// its text, so its bytes stay in the estimate. On a decode error, the
// result is what scanImages found before the error.
func scanImages(body []byte) (int, int64) {
	var sum int
	var tokens int64
	add := func(n int) {
		sum += n
		tokens += min(EstimateInputTokens(n), MaxImageTokens)
	}
	dec := jsontext.NewDecoder(bytes.NewBuffer(body))
	var walk func() error
	walk = func() error {
		switch dec.PeekKind() {
		case '{':
			if _, err := dec.ReadToken(); err != nil {
				return err
			}
			var base64Source, image bool
			data := 0
			for dec.PeekKind() != '}' {
				tok, err := dec.ReadToken()
				if err != nil {
					return err
				}
				name := tok.String()
				if dec.PeekKind() != '"' {
					if err := walk(); err != nil {
						return err
					}
					continue
				}
				v, err := dec.ReadValue()
				if err != nil {
					return err
				}
				switch {
				case name == "type":
					base64Source = string(v) == `"base64"`
				case name == "media_type":
					image = bytes.HasPrefix(v, []byte(`"image/`))
				case name == "data":
					data = len(v)
				case isImageURL(v):
					add(len(v))
				}
			}
			if _, err := dec.ReadToken(); err != nil {
				return err
			}
			if base64Source && image && data > 0 {
				add(data)
			}
		case '[':
			if _, err := dec.ReadToken(); err != nil {
				return err
			}
			for dec.PeekKind() != ']' {
				if err := walk(); err != nil {
					return err
				}
			}
			if _, err := dec.ReadToken(); err != nil {
				return err
			}
		case '"':
			v, err := dec.ReadValue()
			if err != nil {
				return err
			}
			if isImageURL(v) {
				add(len(v))
			}
		default:
			if err := dec.SkipValue(); err != nil {
				return err
			}
		}
		return nil
	}
	_ = walk()
	return sum, tokens
}

// isImageURL reports whether the JSON string v is a base64 data URL of an
// image, for example "data:image/png;base64,iVBOR...".
func isImageURL(v jsontext.Value) bool {
	const prefix = `"data:image/`
	if !bytes.HasPrefix(v, []byte(prefix)) {
		return false
	}
	head := v[:min(len(v), 128)]
	return bytes.Contains(head, []byte(";base64,"))
}
