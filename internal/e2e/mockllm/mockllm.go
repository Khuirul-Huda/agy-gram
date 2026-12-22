// Package mockllm is a fake model server for end-to-end tests. It speaks just
// enough of the Anthropic Messages API, the OpenAI Chat Completions API and the
// OpenAI Responses API (all streaming) for real agent CLIs (Claude Code, Codex,
// OpenCode) to run a turn against it.
//
// The script is driven by markers in the user's prompt:
//
//	E2E-RUN:<command>   first answer is a shell tool call running <command>;
//	                    once the tool result comes back, the answer is
//	                    "E2E-DONE <first line of the result>"
//	anything else       a plain text answer "E2E-HELLO"
//
// Requests with no tools (titles, summaries) get a short text answer.
package mockllm

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
)

// Server is a running mock model server.
type Server struct {
	*httptest.Server
	mu  sync.Mutex
	Log []string // one line per request: "<path> tools=[...] marker=..."
	n   int
}

var reRun = regexp.MustCompile(`E2E-RUN:([^\n"\\]+)`)

// Start starts the server on a free local port.
func Start() *Server {
	s := &Server{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/messages", s.anthropic)
	mux.HandleFunc("/v1/chat/completions", s.chat)
	mux.HandleFunc("/chat/completions", s.chat)
	mux.HandleFunc("/v1/responses", s.responses)
	mux.HandleFunc("/responses", s.responses)
	mux.HandleFunc("/v1/models", s.models)
	mux.HandleFunc("/models", s.models)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.record(r.Method+" "+r.URL.Path, nil, "")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"type":"not_found","message":"mock: not found"}}`)
	})
	s.Server = httptest.NewServer(mux)
	return s
}

func (s *Server) record(path string, tools []string, marker string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Log = append(s.Log, fmt.Sprintf("%s tools=%v marker=%q", path, tools, marker))
}

// Requests returns a copy of the request log.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.Log...)
}

func (s *Server) nextID(prefix string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	return fmt.Sprintf("%s_%d", prefix, s.n)
}

// plan decides the answer from the whole request body.
type plan struct {
	tool       bool   // answer with a shell tool call
	command    string // the command to run
	toolResult string // set when the request already holds a tool result
	text       string // plain text answer otherwise
}

func decide(body string, hasTools bool, toolResult string, seenResult bool) plan {
	// The newest marker wins: earlier turns of the conversation are in the body too.
	var m []string
	if all := reRun.FindAllStringSubmatch(body, -1); len(all) > 0 {
		m = all[len(all)-1]
	}
	switch {
	case !hasTools:
		return plan{text: "E2E title"}
	case m == nil:
		return plan{text: "E2E-HELLO"}
	case seenResult:
		// Codex prefixes command output with a header that ends in "Output:".
		if i := strings.Index(toolResult, "Output:\n"); i >= 0 {
			toolResult = toolResult[i+len("Output:\n"):]
		}
		line := strings.TrimSpace(toolResult)
		if i := strings.IndexByte(line, '\n'); i >= 0 {
			line = line[:i]
		}
		return plan{text: "E2E-DONE " + line}
	default:
		return plan{tool: true, command: strings.TrimSpace(m[1])}
	}
}

func sse(w http.ResponseWriter) func(event string, data interface{}) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	return func(event string, data interface{}) {
		b, _ := json.Marshal(data)
		if event != "" {
			fmt.Fprintf(w, "event: %s\n", event)
		}
		fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// ---------- Anthropic Messages ----------

func (s *Server) anthropic(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var req struct {
		Model    string                  `json:"model"`
		Stream   bool                    `json:"stream"`
		Tools    []struct{ Name string } `json:"tools"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(raw, &req)

	var tools []string
	shell := ""
	for _, t := range req.Tools {
		tools = append(tools, t.Name)
		if t.Name == "Bash" {
			shell = "Bash"
		}
	}

	// A tool result in the last user message means our tool call ran.
	seen, result := false, ""
	if n := len(req.Messages); n > 0 && req.Messages[n-1].Role == "user" {
		var blocks []map[string]interface{}
		if json.Unmarshal(req.Messages[n-1].Content, &blocks) == nil {
			for _, b := range blocks {
				if b["type"] == "tool_result" {
					seen = true
					result = flattenContent(b["content"])
				}
			}
		}
	}
	p := decide(string(raw), shell != "", result, seen)
	auth := "x-api-key"
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		auth = "bearer:" + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	s.record(r.URL.Path+" model="+req.Model+" auth="+auth, tools, markerOf(p))

	msgID := s.nextID("msg")
	usage := map[string]int{"input_tokens": 10, "output_tokens": 5}
	if !req.Stream {
		w.Header().Set("Content-Type", "application/json")
		content := []interface{}{map[string]string{"type": "text", "text": p.text}}
		stop := "end_turn"
		if p.tool {
			content = []interface{}{map[string]interface{}{"type": "tool_use", "id": s.nextID("toolu"), "name": shell, "input": map[string]string{"command": p.command, "description": "e2e command"}}}
			stop = "tool_use"
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id": msgID, "type": "message", "role": "assistant", "model": req.Model,
			"content": content, "stop_reason": stop, "usage": usage,
		})
		return
	}

	send := sse(w)
	send("message_start", map[string]interface{}{"type": "message_start", "message": map[string]interface{}{
		"id": msgID, "type": "message", "role": "assistant", "model": req.Model, "content": []interface{}{},
		"stop_reason": nil, "usage": usage,
	}})
	stop := "end_turn"
	if p.tool {
		input, _ := json.Marshal(map[string]string{"command": p.command, "description": "e2e command"})
		send("content_block_start", map[string]interface{}{"type": "content_block_start", "index": 0,
			"content_block": map[string]interface{}{"type": "tool_use", "id": s.nextID("toolu"), "name": shell, "input": map[string]interface{}{}}})
		send("content_block_delta", map[string]interface{}{"type": "content_block_delta", "index": 0,
			"delta": map[string]string{"type": "input_json_delta", "partial_json": string(input)}})
		stop = "tool_use"
	} else {
		send("content_block_start", map[string]interface{}{"type": "content_block_start", "index": 0,
			"content_block": map[string]string{"type": "text", "text": ""}})
		send("content_block_delta", map[string]interface{}{"type": "content_block_delta", "index": 0,
			"delta": map[string]string{"type": "text_delta", "text": p.text}})
	}
	send("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": 0})
	send("message_delta", map[string]interface{}{"type": "message_delta",
		"delta": map[string]interface{}{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 5}})
	send("message_stop", map[string]string{"type": "message_stop"})
}

// ---------- OpenAI Chat Completions ----------

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
		Tools  []struct {
			Function struct {
				Name       string          `json:"name"`
				Parameters json.RawMessage `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(raw, &req)

	var tools []string
	shell := ""
	for _, t := range req.Tools {
		tools = append(tools, t.Function.Name)
		if t.Function.Name == "bash" || t.Function.Name == "shell" {
			shell = t.Function.Name
		}
	}
	seen, result := false, ""
	if n := len(req.Messages); n > 0 && req.Messages[n-1].Role == "tool" {
		seen = true
		result = flattenContent(rawToAny(req.Messages[n-1].Content))
	}
	p := decide(string(raw), shell != "", result, seen)
	s.record(r.URL.Path, tools, markerOf(p))

	id := s.nextID("chatcmpl")
	finish := "stop"
	var delta map[string]interface{}
	if p.tool {
		args, _ := json.Marshal(map[string]string{"command": p.command, "description": "e2e command"})
		delta = map[string]interface{}{"role": "assistant", "tool_calls": []interface{}{map[string]interface{}{
			"index": 0, "id": s.nextID("call"), "type": "function",
			"function": map[string]string{"name": shell, "arguments": string(args)},
		}}}
		finish = "tool_calls"
	} else {
		delta = map[string]interface{}{"role": "assistant", "content": p.text}
	}

	if !req.Stream {
		w.Header().Set("Content-Type", "application/json")
		msg := map[string]interface{}{"role": "assistant", "content": delta["content"]}
		if p.tool {
			msg["tool_calls"] = delta["tool_calls"]
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id": id, "object": "chat.completion", "model": req.Model,
			"choices": []interface{}{map[string]interface{}{"index": 0, "message": msg, "finish_reason": finish}},
			"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
		return
	}
	send := sse(w)
	send("", map[string]interface{}{"id": id, "object": "chat.completion.chunk", "model": req.Model,
		"choices": []interface{}{map[string]interface{}{"index": 0, "delta": delta, "finish_reason": nil}}})
	send("", map[string]interface{}{"id": id, "object": "chat.completion.chunk", "model": req.Model,
		"choices": []interface{}{map[string]interface{}{"index": 0, "delta": map[string]interface{}{}, "finish_reason": finish}},
		"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}})
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// ---------- OpenAI Responses ----------

func (s *Server) responses(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var req struct {
		Model string            `json:"model"`
		Tools []json.RawMessage `json:"tools"`
		Input []json.RawMessage `json:"input"`
	}
	_ = json.Unmarshal(raw, &req)

	var tools []string
	shell := ""
	for _, t := range req.Tools {
		var tool struct {
			Type string `json:"type"`
			Name string `json:"name"`
		}
		_ = json.Unmarshal(t, &tool)
		name := tool.Name
		if name == "" {
			name = tool.Type
		}
		tools = append(tools, name)
		switch name {
		case "exec_command", "shell", "shell_command":
			if shell == "" || name == "exec_command" {
				shell = name
			}
		}
	}
	seen, result := false, ""
	if n := len(req.Input); n > 0 {
		var last map[string]interface{}
		if json.Unmarshal(req.Input[n-1], &last) == nil && strings.HasSuffix(fmt.Sprint(last["type"]), "_call_output") {
			seen = true
			result = flattenContent(last["output"])
		}
	}
	p := decide(string(raw), shell != "", result, seen)
	s.record(r.URL.Path, tools, markerOf(p)+" result="+result)

	respID := s.nextID("resp")
	send := sse(w)
	seq := 0
	ev := func(typ string, fields map[string]interface{}) {
		fields["type"] = typ
		fields["sequence_number"] = seq
		seq++
		send(typ, fields)
	}
	base := map[string]interface{}{"id": respID, "object": "response", "model": req.Model, "status": "in_progress", "output": []interface{}{}}
	ev("response.created", map[string]interface{}{"response": base})

	var item map[string]interface{}
	if p.tool {
		var args []byte
		switch shell {
		case "exec_command":
			// Ask to leave the sandbox, as a model does for a write, so Codex asks for approval.
			args, _ = json.Marshal(map[string]string{"cmd": p.command,
				"sandbox_permissions": "require_escalated", "justification": "The e2e test writes a file."})
		case "shell_command":
			args, _ = json.Marshal(map[string]string{"command": p.command})
		default:
			args, _ = json.Marshal(map[string]interface{}{"command": []string{"bash", "-lc", p.command}})
		}
		item = map[string]interface{}{"type": "function_call", "id": s.nextID("fc"), "call_id": s.nextID("call"),
			"name": shell, "arguments": string(args), "status": "completed"}
	} else {
		item = map[string]interface{}{"type": "message", "id": s.nextID("msg"), "role": "assistant", "status": "completed",
			"content": []interface{}{map[string]interface{}{"type": "output_text", "text": p.text, "annotations": []interface{}{}}}}
		ev("response.output_item.added", map[string]interface{}{"output_index": 0, "item": map[string]interface{}{
			"type": "message", "id": item["id"], "role": "assistant", "status": "in_progress", "content": []interface{}{}}})
		ev("response.output_text.delta", map[string]interface{}{"item_id": item["id"], "output_index": 0, "content_index": 0, "delta": p.text})
	}
	if p.tool {
		ev("response.output_item.added", map[string]interface{}{"output_index": 0, "item": item})
	}
	ev("response.output_item.done", map[string]interface{}{"output_index": 0, "item": item})
	done := map[string]interface{}{"id": respID, "object": "response", "model": req.Model, "status": "completed",
		"output": []interface{}{item},
		"usage": map[string]interface{}{"input_tokens": 10, "output_tokens": 5, "total_tokens": 15,
			"input_tokens_details": map[string]int{"cached_tokens": 0}, "output_tokens_details": map[string]int{"reasoning_tokens": 0}}}
	ev("response.completed", map[string]interface{}{"response": done})
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	s.record(r.URL.Path, nil, "")
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"mock-model","object":"model","created":0,"owned_by":"mock","type":"model","display_name":"Mock Model"}],"models":[{"slug":"mock-model","display_name":"Mock Model"}]}`)
}

func markerOf(p plan) string {
	if p.tool {
		return "tool:" + p.command
	}
	return "text:" + p.text
}

func rawToAny(raw json.RawMessage) interface{} {
	var v interface{}
	_ = json.Unmarshal(raw, &v)
	return v
}

// flattenContent turns a tool result (string, or list of text blocks) into text.
func flattenContent(v interface{}) string {
	switch c := v.(type) {
	case string:
		// Codex wraps output in JSON sometimes: {"output":"...","metadata":...}
		var wrapped struct {
			Output string `json:"output"`
		}
		if json.Unmarshal([]byte(c), &wrapped) == nil && wrapped.Output != "" {
			return wrapped.Output
		}
		return c
	case []interface{}:
		var sb strings.Builder
		for _, item := range c {
			if m, ok := item.(map[string]interface{}); ok {
				if t, ok := m["text"].(string); ok {
					sb.WriteString(t)
				}
			}
		}
		return sb.String()
	}
	return ""
}

var _ = log.Printf
