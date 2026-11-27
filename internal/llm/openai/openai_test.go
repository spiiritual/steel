package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spiiritual/steel/internal/llm"
)

func TestStreamAccumulatesDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test" {
			t.Errorf("Authorization = %q", got)
		}
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Model != "m" || !req.Stream || len(req.Messages) != 1 || req.Messages[0].Role != llm.RoleUser {
			t.Errorf("unexpected request: %+v", req)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": keep-alive\n\n")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"role":"assistant"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"Hel"}}]}`+"\n\n")
		fmt.Fprint(w, `data:{"choices":[{"delta":{"content":"lo"}}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	var deltas []string
	msg, err := New(srv.URL+"/v1/", "sk-test").Stream(context.Background(), llm.Request{
		Model:    "m",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}},
	}, func(d string) error { deltas = append(deltas, d); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if msg.Role != llm.RoleAssistant || msg.Content != "Hello" {
		t.Errorf("msg = %+v", msg)
	}
	if strings.Join(deltas, "|") != "Hel|lo" {
		t.Errorf("deltas = %q", deltas)
	}
}

func TestStreamErrors(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{"http status", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"message":"bad key"}}`)
		}, "/chat/completions: 401 Unauthorized: bad key"},
		{"in-stream error", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, `data: {"error":{"message":"overloaded"}}`+"\n\n")
		}, "api error: overloaded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			defer srv.Close()
			_, err := New(srv.URL, "").Stream(context.Background(), llm.Request{Model: "m"}, func(string) error { return nil })
			if err == nil || !strings.HasSuffix(err.Error(), tt.want) {
				t.Errorf("err = %v, want suffix %q", err, tt.want)
			}
		})
	}
}

func TestStreamToolCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		msgs := req["messages"].([]any)
		asst := msgs[1].(map[string]any)
		if c, ok := asst["content"]; !ok || c != nil {
			t.Errorf("tool-call-only assistant content = %#v, want null", c)
		}
		call := asst["tool_calls"].([]any)[0].(map[string]any)
		fn := call["function"].(map[string]any)
		if call["id"] != "c0" || call["type"] != "function" || fn["name"] != "bash" || fn["arguments"] != `{"cmd":"ls"}` {
			t.Errorf("assistant tool_call = %#v", call)
		}
		toolMsg := msgs[2].(map[string]any)
		if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "c0" || toolMsg["content"] != "a.go" {
			t.Errorf("tool message = %#v", toolMsg)
		}
		tools := req["tools"].([]any)
		if tf := tools[0].(map[string]any)["function"].(map[string]any); tf["name"] != "bash" || tf["parameters"] == nil {
			t.Errorf("tools = %#v", tools)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// Two parallel calls; names and ids arrive once, arguments are split.
		for _, c := range []string{
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"x1","type":"function","function":{"name":"read_file","arguments":""}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"x2","type":"function","function":{"name":"bash","arguments":"{\"cmd\":\"pwd\"}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"go.mod\"}"}}]}}]}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", c)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	params := json.RawMessage(`{"type":"object"}`)
	msg, err := New(srv.URL, "").Stream(context.Background(), llm.Request{
		Model: "m",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: "list"},
			{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c0", Name: "bash", Arguments: `{"cmd":"ls"}`}}},
			{Role: llm.RoleTool, ToolCallID: "c0", Content: "a.go"},
		},
		Tools: []llm.ToolDef{{Name: "bash", Parameters: params}},
	}, func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	want := []llm.ToolCall{
		{ID: "x1", Name: "read_file", Arguments: `{"path":"go.mod"}`},
		{ID: "x2", Name: "bash", Arguments: `{"cmd":"pwd"}`},
	}
	if len(msg.ToolCalls) != len(want) {
		t.Fatalf("tool calls = %+v", msg.ToolCalls)
	}
	for i, w := range want {
		got := msg.ToolCalls[i]
		if got != w {
			t.Errorf("call %d = %+v, want %+v", i, got, w)
		}
	}
}

// sse serves the given data lines as an event stream.
func sse(lines ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		for _, l := range lines {
			fmt.Fprintf(w, "data: %s\n\n", l)
		}
	}
}

func stream(t *testing.T, h http.Handler, req llm.Request) (llm.Message, error) {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	if req.Model == "" {
		req.Model = "m"
	}
	return New(srv.URL, "").Stream(context.Background(), req, func(string) error { return nil })
}

func TestStreamInvalidArgumentsInHistory(t *testing.T) {
	const bad = `{"cmd":"ls`
	var gotArgs any
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		call := req["messages"].([]any)[0].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
		gotArgs = call["function"].(map[string]any)["arguments"]
		sse(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`, "[DONE]")(w, r)
	})
	history := []llm.Message{{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c0", Name: "bash", Arguments: bad}}}}
	raw, err := json.Marshal(history)
	if err != nil {
		t.Fatalf("marshal history: %v", err)
	}
	var back []llm.Message
	if err := json.Unmarshal(raw, &back); err != nil || back[0].ToolCalls[0].Arguments != bad {
		t.Fatalf("round trip = %+v, %v", back, err)
	}
	if _, err := stream(t, h, llm.Request{Messages: back}); err != nil {
		t.Fatal(err)
	}
	if gotArgs != bad {
		t.Errorf("wire arguments = %#v, want %q", gotArgs, bad)
	}
}

func TestStreamFinishWithoutDone(t *testing.T) {
	msg, err := stream(t, sse(`{"choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}`), llm.Request{})
	if err != nil || msg.Content != "hi" {
		t.Fatalf("msg = %+v, err = %v", msg, err)
	}
}

func TestStreamUnexpectedEOF(t *testing.T) {
	_, err := stream(t, sse(`{"choices":[{"delta":{"content":"partial"}}]}`), llm.Request{})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestStreamNonSSE(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"hi"}}]}`)
	})
	_, err := stream(t, h, llm.Request{})
	if err == nil || !strings.Contains(err.Error(), "application/json") || !strings.Contains(err.Error(), `"content":"hi"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamTruncated(t *testing.T) {
	msg, err := stream(t, sse(
		`{"choices":[{"delta":{"content":"cut","tool_calls":[{"index":0,"id":"x","function":{"name":"bash","arguments":"{\"cmd\":"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"length"}]}`,
		"[DONE]",
	), llm.Request{})
	if !errors.Is(err, llm.ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", err)
	}
	if msg.Content != "cut" || len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Arguments != `{"cmd":` {
		t.Errorf("msg = %+v", msg)
	}
}

func TestStreamReportsUsageWithCachedTokens(t *testing.T) {
	tests := []struct{ name, usage string }{
		{"openai", `{"prompt_tokens":2048,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":1920}}`},
		{"deepseek", `{"prompt_tokens":2048,"completion_tokens":7,"prompt_cache_hit_tokens":1920,"prompt_cache_miss_tokens":128}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var asked bool
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req chatRequest
				json.NewDecoder(r.Body).Decode(&req)
				asked = req.StreamOptions != nil && req.StreamOptions.IncludeUsage
				sse(`{"choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}`,
					`{"choices":[],"usage":`+tt.usage+`}`, "[DONE]")(w, r)
			})
			msg, err := stream(t, h, llm.Request{})
			if err != nil {
				t.Fatal(err)
			}
			if !asked {
				t.Error("request didn't ask for usage")
			}
			if msg.Usage == nil || *msg.Usage != (llm.Usage{Input: 2048, Cached: 1920, Output: 7}) {
				t.Errorf("usage = %+v", msg.Usage)
			}
		})
	}
}

func TestServerRejectingStreamOptionsStillWorks(t *testing.T) {
	var withOptions, without int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		json.NewDecoder(r.Body).Decode(&req)
		if _, ok := req["stream_options"]; ok {
			withOptions++
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"Unrecognized request argument supplied: stream_options"}}`)
			return
		}
		without++
		sse(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)(w, r)
	}))
	defer srv.Close()
	c := New(srv.URL, "")
	for range 2 {
		msg, err := c.Stream(context.Background(), llm.Request{Model: "m"}, func(string) error { return nil })
		if err != nil || msg.Content != "ok" || msg.Usage != nil {
			t.Fatalf("msg = %+v, err = %v", msg, err)
		}
	}
	if withOptions != 1 || without != 2 {
		t.Errorf("%d requests with stream_options, %d without; want 1 then none", withOptions, without)
	}
}

func TestNoToolCallsSendsToolsWithChoiceNone(t *testing.T) {
	var got map[string]json.RawMessage
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = nil
		json.NewDecoder(r.Body).Decode(&got)
		sse(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)(w, r)
	})
	tools := []llm.ToolDef{{Name: "run_code", Parameters: json.RawMessage(`{"type":"object"}`)}}
	if _, err := stream(t, h, llm.Request{Tools: tools, NoToolCalls: true}); err != nil {
		t.Fatal(err)
	}
	if string(got["tool_choice"]) != `"none"` || len(got["tools"]) == 0 {
		t.Errorf("tool_choice = %s, tools = %s", got["tool_choice"], got["tools"])
	}
	if _, err := stream(t, h, llm.Request{Tools: tools}); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["tool_choice"]; ok {
		t.Errorf("tool_choice sent without NoToolCalls: %s", got["tool_choice"])
	}
}

// A user's images go in their message; a tool's images, which tool
// messages can't carry, follow the tool results in a user message.
func TestImagesAreSent(t *testing.T) {
	var got struct {
		Messages []struct {
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			ToolCallID string          `json:"tool_call_id"`
		} `json:"messages"`
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		sse(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)(w, r)
	})
	png := llm.Image{MediaType: "image/png", Data: []byte("PNG")}
	req := llm.Request{Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "what's this?", Images: []llm.Image{png}},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "a", Name: "run_code", Arguments: `{}`}, {ID: "b", Name: "run_code", Arguments: `{}`}}},
		{Role: llm.RoleTool, ToolCallID: "a", Content: "shot", Images: []llm.Image{png}},
		{Role: llm.RoleTool, ToolCallID: "b", Content: "plain"},
		{Role: llm.RoleUser, Content: "thanks"},
	}}
	if _, err := stream(t, h, req); err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, m := range got.Messages {
		roles = append(roles, m.Role+":"+m.ToolCallID)
	}
	if g, w := strings.Join(roles, " "), "user: assistant: tool:a tool:b user: user:"; g != w {
		t.Fatalf("messages = %s, want %s", g, w)
	}
	url := `{"type":"image_url","image_url":{"url":"data:image/png;base64,UE5H"}}`
	if g, w := string(got.Messages[0].Content), `[{"type":"text","text":"what's this?"},`+url+`]`; g != w {
		t.Errorf("user content = %s\nwant %s", g, w)
	}
	if g := string(got.Messages[2].Content); g != `"shot"` {
		t.Errorf("tool content = %s", g)
	}
	if g, w := string(got.Messages[4].Content), `[{"type":"text","text":"Images from tool call a:"},`+url+`]`; g != w {
		t.Errorf("tool images = %s\nwant %s", g, w)
	}
}

// A model the server says can't take images gets a note in their place,
// at once and from then on, rather than failing every request.
func TestModelWithoutVisionGetsNotes(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if strings.Contains(string(raw), "image_url") {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"image input is not supported - hint: you may need to provide the mmproj"}}`)
			return
		}
		sse(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)(w, r)
	}))
	defer srv.Close()
	c := New(srv.URL, "")
	req := llm.Request{Model: "text-model", Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "what's this?", Images: []llm.Image{{MediaType: "image/png", Data: []byte("PNG")}}},
	}}
	for range 2 {
		if _, err := c.Stream(context.Background(), req, func(string) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if len(bodies) != 3 { // refused once, then notes every time
		t.Fatalf("%d requests, want 3", len(bodies))
	}
	if !strings.Contains(bodies[2], `"what's this?\n[1 image(s) not shown: this model can't see images]"`) {
		t.Errorf("request = %s", bodies[2])
	}
}

// Any other refusal over an image is the caller's to handle.
func TestRejectedImageIsReported(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"Invalid image data"}}`)
	})
	req := llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Images: []llm.Image{{MediaType: "image/png", Data: []byte("x")}}}}}
	if _, err := stream(t, h, req); !errors.Is(err, llm.ErrImageRejected) {
		t.Errorf("err = %v, want ErrImageRejected", err)
	}
}
