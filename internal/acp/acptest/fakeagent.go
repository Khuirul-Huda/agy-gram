// Package acptest has a scripted ACP agent for tests. A test binary turns itself
// into the agent by calling MaybeRunFakeAgent from TestMain, and tests start it
// with Command().
//
// What the agent does depends on the prompt text:
//
//	"edit"       thought, an edit tool call with a diff, then a reply
//	"ask"        asks permission to run "rm -rf build" and reports the choice
//	"safe-ask"   the same for "ls"
//	"risky-auto" starts "rm -rf /tmp/x" without asking, then waits to be cancelled
//	"slow"       waits until cancelled
//	"stuck-risky" starts "rm -rf /tmp/y" without asking and ignores cancel
//	"hang"       ignores cancel and never ends the turn
//	"crash"      exits in the middle of the turn
//	"needs-login" fails the prompt with "Authentication required" (-32000)
//	"read-file:<path>" asks permission to read <path> ("WS/x" means inside the session's cwd)
//	"leave-plan" switches its own mode to default, as an agent does when it leaves plan mode
//	"blind-ask"  asks to run a command whose request carries only the title "Terminal"
//	"garbage"    writes noise and malformed updates, then replies "survived"
//	"status"     replies with the current mode and model
//	anything     replies "you said: <prompt>"
package acptest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

const envFlag = "ACPTEST_FAKE_AGENT"

// MaybeRunFakeAgent runs the fake agent and exits when the test binary was started as one.
func MaybeRunFakeAgent() {
	if os.Getenv(envFlag) != "1" {
		return
	}
	newFakeAgent().run()
	os.Exit(0)
}

// Command returns the command and environment that start the fake agent.
func Command() (string, []string) {
	return os.Args[0], append(os.Environ(), envFlag+"=1")
}

type fakeAgent struct {
	out   *json.Encoder
	outMu sync.Mutex

	mu       sync.Mutex
	nextID   int
	waiting  map[int]chan json.RawMessage
	cancel   map[string]chan struct{}
	sessions map[string]*fakeSession
	counter  int
}

type fakeSession struct {
	mode  string
	model string
	cwd   string
}

func newFakeAgent() *fakeAgent {
	return &fakeAgent{
		out:      json.NewEncoder(os.Stdout),
		waiting:  map[int]chan json.RawMessage{},
		cancel:   map[string]chan struct{}{},
		sessions: map[string]*fakeSession{},
	}
}

type msg struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

func (a *fakeAgent) send(v interface{}) {
	a.outMu.Lock()
	defer a.outMu.Unlock()
	_ = a.out.Encode(v)
}

// write sends raw bytes, for malformed output.
func (a *fakeAgent) write(b []byte) {
	a.outMu.Lock()
	defer a.outMu.Unlock()
	_, _ = os.Stdout.Write(b)
}

func (a *fakeAgent) reply(id json.RawMessage, result interface{}) {
	a.send(map[string]interface{}{"jsonrpc": "2.0", "id": id, "result": result})
}

func (a *fakeAgent) fail(id json.RawMessage, code int, message string) {
	a.send(map[string]interface{}{"jsonrpc": "2.0", "id": id, "error": map[string]interface{}{"code": code, "message": message}})
}

func (a *fakeAgent) update(sessionID string, u map[string]interface{}) {
	a.send(map[string]interface{}{"jsonrpc": "2.0", "method": "session/update", "params": map[string]interface{}{"sessionId": sessionID, "update": u}})
}

func (a *fakeAgent) chunk(sessionID, kind, text string) {
	a.update(sessionID, map[string]interface{}{"sessionUpdate": kind, "content": map[string]string{"type": "text", "text": text}})
}

// request sends a request to the client and waits for its result.
func (a *fakeAgent) request(method string, params interface{}) json.RawMessage {
	a.mu.Lock()
	a.nextID++
	id := 1000 + a.nextID
	ch := make(chan json.RawMessage, 1)
	a.waiting[id] = ch
	a.mu.Unlock()
	a.send(map[string]interface{}{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	return <-ch
}

func (a *fakeAgent) run() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 1024*1024), 8*1024*1024)
	for scanner.Scan() {
		var m msg
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		if m.Method == "" {
			var id int
			_ = json.Unmarshal(m.ID, &id)
			a.mu.Lock()
			ch := a.waiting[id]
			delete(a.waiting, id)
			a.mu.Unlock()
			if ch != nil {
				ch <- m.Result
			}
			continue
		}
		a.handle(m)
	}
}

func (a *fakeAgent) handle(m msg) {
	var p map[string]interface{}
	_ = json.Unmarshal(m.Params, &p)
	sid, _ := p["sessionId"].(string)

	switch m.Method {
	case "initialize":
		a.reply(m.ID, map[string]interface{}{
			"protocolVersion": 1,
			"agentCapabilities": map[string]interface{}{
				"loadSession":         true,
				"promptCapabilities":  map[string]bool{"image": true},
				"sessionCapabilities": map[string]interface{}{"resume": map[string]interface{}{}},
			},
			"agentInfo": map[string]string{"name": "fake-agent", "version": "0.0.1"},
		})
	case "session/new":
		a.mu.Lock()
		a.counter++
		id := fmt.Sprintf("s-%d", a.counter)
		cwd, _ := p["cwd"].(string)
		a.sessions[id] = &fakeSession{mode: "default", model: "fake-small", cwd: cwd}
		a.mu.Unlock()
		a.reply(m.ID, a.setup(id))
	case "session/resume", "session/load":
		if !strings.HasPrefix(sid, "s-") {
			a.fail(m.ID, -32002, "session not found")
			return
		}
		a.mu.Lock()
		if a.sessions[sid] == nil {
			a.sessions[sid] = &fakeSession{mode: "default", model: "fake-small"}
		}
		a.mu.Unlock()
		if m.Method == "session/load" {
			a.chunk(sid, "user_message_chunk", "old history")
		}
		a.reply(m.ID, a.setup(""))
	case "session/set_mode":
		a.withSession(sid, func(s *fakeSession) { s.mode, _ = p["modeId"].(string) })
		a.reply(m.ID, map[string]interface{}{})
	case "session/set_model":
		a.withSession(sid, func(s *fakeSession) { s.model, _ = p["modelId"].(string) })
		a.reply(m.ID, map[string]interface{}{})
	case "session/cancel":
		a.mu.Lock()
		if ch := a.cancel[sid]; ch != nil {
			close(ch)
			delete(a.cancel, sid)
		}
		a.mu.Unlock()
	case "session/prompt":
		go a.prompt(m.ID, sid, p)
	default:
		if len(m.ID) > 0 {
			a.fail(m.ID, -32601, "method not found")
		}
	}
}

func (a *fakeAgent) withSession(id string, f func(*fakeSession)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s := a.sessions[id]; s != nil {
		f(s)
	}
}

func (a *fakeAgent) setup(id string) map[string]interface{} {
	out := map[string]interface{}{
		"modes": map[string]interface{}{
			"currentModeId": "default",
			"availableModes": []map[string]string{
				{"id": "default", "name": "Default"},
				{"id": "acceptEdits", "name": "Accept Edits"},
				{"id": "plan", "name": "Plan"},
			},
		},
		"models": map[string]interface{}{
			"currentModelId": "fake-small",
			"availableModels": []map[string]string{
				{"modelId": "fake-small", "name": "Fake Small"},
				{"modelId": "fake-large", "name": "Fake Large"},
			},
		},
	}
	if id != "" {
		out["sessionId"] = id
	}
	return out
}

func (a *fakeAgent) prompt(id json.RawMessage, sid string, p map[string]interface{}) {
	var text string
	if blocks, ok := p["prompt"].([]interface{}); ok {
		for _, b := range blocks {
			if bm, ok := b.(map[string]interface{}); ok && bm["type"] == "text" {
				text += bm["text"].(string)
			}
		}
	}

	cancelled := make(chan struct{})
	a.mu.Lock()
	a.cancel[sid] = cancelled
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.cancel, sid)
		a.mu.Unlock()
	}()

	done := func(reason string) { a.reply(id, map[string]string{"stopReason": reason}) }

	switch {
	case strings.Contains(text, "edit"):
		a.chunk(sid, "agent_thought_chunk", "I should ")
		a.chunk(sid, "agent_thought_chunk", "change the greeting.")
		a.update(sid, map[string]interface{}{
			"sessionUpdate": "tool_call", "toolCallId": "t1", "title": "Edit main.go", "kind": "edit", "status": "pending",
			"locations": []map[string]string{{"path": "/w/main.go"}},
		})
		a.update(sid, map[string]interface{}{
			"sessionUpdate": "tool_call_update", "toolCallId": "t1", "status": "completed",
			"content": []map[string]interface{}{{"type": "diff", "path": "/w/main.go", "oldText": "hello", "newText": "halo"}},
		})
		a.chunk(sid, "agent_message_chunk", "Changed the ")
		a.chunk(sid, "agent_message_chunk", "greeting.")
		done("end_turn")

	case strings.Contains(text, "stuck-risky"):
		a.update(sid, map[string]interface{}{
			"sessionUpdate": "tool_call", "toolCallId": "t4", "title": "Run rm", "kind": "execute", "status": "in_progress",
			"rawInput": map[string]string{"command": "rm -rf /tmp/y"},
		})
		select {} // ignores cancel; only killing the process ends it

	case strings.Contains(text, "hang"):
		select {}

	case strings.Contains(text, "crash"):
		a.chunk(sid, "agent_message_chunk", "about to crash")
		os.Exit(2)

	case strings.HasPrefix(text, "read-file:"):
		path := strings.TrimPrefix(text, "read-file:")
		a.mu.Lock()
		if s := a.sessions[sid]; s != nil {
			path = strings.Replace(path, "WS", s.cwd, 1)
		}
		a.mu.Unlock()
		result := a.request("session/request_permission", map[string]interface{}{
			"sessionId": sid,
			"toolCall":  map[string]interface{}{"toolCallId": "t5", "title": "Read " + path, "kind": "read", "locations": []map[string]string{{"path": path}}},
			"options": []map[string]string{
				{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
				{"optionId": "reject", "name": "Reject", "kind": "reject_once"},
			},
		})
		var res struct {
			Outcome struct {
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		}
		_ = json.Unmarshal(result, &res)
		a.chunk(sid, "agent_message_chunk", "read: "+res.Outcome.OptionID)
		done("end_turn")

	case strings.Contains(text, "blind-ask"):
		result := a.request("session/request_permission", map[string]interface{}{
			"sessionId": sid,
			"toolCall":  map[string]interface{}{"toolCallId": "t6", "title": "Terminal", "kind": "execute"},
			"options": []map[string]string{
				{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
				{"optionId": "reject", "name": "Reject", "kind": "reject_once"},
			},
		})
		var res struct {
			Outcome struct {
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		}
		_ = json.Unmarshal(result, &res)
		a.chunk(sid, "agent_message_chunk", "blind: "+res.Outcome.OptionID)
		done("end_turn")

	case strings.Contains(text, "leave-plan"):
		a.withSession(sid, func(s *fakeSession) { s.mode = "default" })
		a.update(sid, map[string]interface{}{"sessionUpdate": "current_mode_update", "currentModeId": "default"})
		a.chunk(sid, "agent_message_chunk", "left plan mode")
		done("end_turn")

	case strings.Contains(text, "needs-login"):
		a.fail(id, -32000, "Authentication required")

	case strings.Contains(text, "garbage"):
		a.write([]byte("this is not json\n"))
		a.write([]byte("{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":\"not an object\"}\n"))
		a.update("some-other-session", map[string]interface{}{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": "LEAK"}})
		a.update(sid, map[string]interface{}{"sessionUpdate": "tool_call_update"}) // no id
		a.update(sid, map[string]interface{}{"sessionUpdate": "brand_new_update_kind", "x": 1})
		a.update(sid, map[string]interface{}{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "image", "data": "AAAA"}})
		a.chunk(sid, "agent_message_chunk", "survived")
		done("end_turn")

	case strings.Contains(text, "risky-auto"):
		a.update(sid, map[string]interface{}{
			"sessionUpdate": "tool_call", "toolCallId": "t2", "title": "Run rm", "kind": "execute", "status": "in_progress",
			"rawInput": map[string]string{"command": "rm -rf /tmp/x"},
		})
		select {
		case <-cancelled:
			a.update(sid, map[string]interface{}{"sessionUpdate": "tool_call_update", "toolCallId": "t2", "status": "failed"})
			done("cancelled")
		case <-time.After(20 * time.Second):
			a.chunk(sid, "agent_message_chunk", "deleted everything")
			done("end_turn")
		}

	case strings.Contains(text, "ask"):
		command := "rm -rf build"
		if strings.Contains(text, "safe-ask") {
			command = "ls"
		}
		a.update(sid, map[string]interface{}{
			"sessionUpdate": "tool_call", "toolCallId": "t3", "title": "`" + command + "`", "kind": "execute", "status": "pending",
			"rawInput": map[string]string{"command": command},
		})
		result := a.request("session/request_permission", map[string]interface{}{
			"sessionId": sid,
			"toolCall":  map[string]interface{}{"toolCallId": "t3", "title": "`" + command + "`", "kind": "execute", "rawInput": map[string]string{"command": command}},
			"options": []map[string]string{
				{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
				{"optionId": "always", "name": "Always allow", "kind": "allow_always"},
				{"optionId": "reject", "name": "Reject", "kind": "reject_once"},
			},
		})
		var res struct {
			Outcome struct {
				Outcome  string `json:"outcome"`
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		}
		_ = json.Unmarshal(result, &res)
		select {
		case <-cancelled:
			done("cancelled")
			return
		default:
		}
		if res.Outcome.Outcome == "selected" && (res.Outcome.OptionID == "allow" || res.Outcome.OptionID == "always") {
			a.update(sid, map[string]interface{}{"sessionUpdate": "tool_call_update", "toolCallId": "t3", "status": "completed"})
			a.chunk(sid, "agent_message_chunk", "ran it ("+res.Outcome.OptionID+")")
		} else {
			a.update(sid, map[string]interface{}{"sessionUpdate": "tool_call_update", "toolCallId": "t3", "status": "failed"})
			a.chunk(sid, "agent_message_chunk", "skipped ("+res.Outcome.Outcome+")")
		}
		done("end_turn")

	case strings.Contains(text, "slow"):
		<-cancelled
		done("cancelled")

	case strings.Contains(text, "status"):
		a.mu.Lock()
		s := a.sessions[sid]
		reply := "no session"
		if s != nil {
			reply = fmt.Sprintf("session=%s mode=%s model=%s", sid, s.mode, s.model)
		}
		a.mu.Unlock()
		a.chunk(sid, "agent_message_chunk", reply)
		done("end_turn")

	default:
		a.chunk(sid, "agent_message_chunk", "you said: ")
		a.chunk(sid, "agent_message_chunk", text)
		done("end_turn")
	}
}
