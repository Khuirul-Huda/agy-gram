// Package faketg is a fake Telegram Bot API server for end-to-end tests. The bot
// under test long-polls it like api.telegram.org; tests push updates and read
// back what the bot sent.
package faketg

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Call is one Bot API call the bot made.
type Call struct {
	Method string
	Params map[string]interface{}
}

// Str returns a parameter as a string.
func (c Call) Str(key string) string {
	switch v := c.Params[key].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case nil:
		return ""
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// Button is an inline keyboard button of a sent message.
type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

// Buttons returns the inline keyboard of a sendMessage or editMessageText call.
func (c Call) Buttons() []Button {
	var markup struct {
		InlineKeyboard [][]Button `json:"inline_keyboard"`
	}
	_ = json.Unmarshal([]byte(c.Str("reply_markup")), &markup)
	var out []Button
	for _, row := range markup.InlineKeyboard {
		out = append(out, row...)
	}
	return out
}

// Server is the fake Bot API.
type Server struct {
	*httptest.Server

	mu       sync.Mutex
	calls    []Call
	updates  []map[string]interface{}
	updateID int
	msgID    int
	wake     chan struct{}
}

// Start runs the fake server.
func Start() *Server {
	s := &Server{wake: make(chan struct{}, 1)}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/")
	method := parts[len(parts)-1]
	params := map[string]interface{}{}
	body, _ := io.ReadAll(r.Body)
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		_ = json.Unmarshal(body, &params)
	}

	var result interface{} = true
	switch method {
	case "getMe":
		result = map[string]interface{}{"id": 1, "is_bot": true, "first_name": "agent-gram", "username": "agent_gram_bot"}
	case "getUpdates":
		result = s.nextUpdates()
	case "sendMessage", "editMessageText":
		s.mu.Lock()
		s.msgID++
		id := s.msgID
		s.mu.Unlock()
		if v, ok := params["message_id"]; ok {
			if n, err := strconv.Atoi(fmt.Sprint(v)); err == nil {
				id = n
			}
		}
		params["_message_id"] = float64(id)
		result = map[string]interface{}{
			"message_id": id, "date": time.Now().Unix(),
			"chat": map[string]interface{}{"id": toInt(params["chat_id"]), "type": "supergroup", "is_forum": true},
			"text": params["text"],
		}
	}
	if method != "getUpdates" {
		s.mu.Lock()
		s.calls = append(s.calls, Call{Method: method, Params: params})
		s.mu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
}

func toInt(v interface{}) int64 {
	n, _ := strconv.ParseInt(fmt.Sprint(v), 10, 64)
	return n
}

func (s *Server) nextUpdates() []map[string]interface{} {
	deadline := time.After(500 * time.Millisecond)
	for {
		s.mu.Lock()
		if len(s.updates) > 0 {
			out := s.updates
			s.updates = nil
			s.mu.Unlock()
			return out
		}
		s.mu.Unlock()
		select {
		case <-s.wake:
		case <-deadline:
			return []map[string]interface{}{}
		}
	}
}

func (s *Server) push(u map[string]interface{}) {
	s.mu.Lock()
	s.updateID++
	u["update_id"] = s.updateID
	s.updates = append(s.updates, u)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func chatMessage(chatID int64, thread, id int) map[string]interface{} {
	msg := map[string]interface{}{
		"message_id": id, "date": time.Now().Unix(),
		"chat": map[string]interface{}{"id": chatID, "type": "supergroup", "is_forum": true},
	}
	if thread != 0 {
		msg["message_thread_id"] = thread
		msg["is_topic_message"] = true
	}
	return msg
}

// SendText pushes a text message from a user in a forum topic (thread 0 = no topic).
func (s *Server) SendText(chatID, userID int64, thread int, text string) {
	s.mu.Lock()
	s.msgID++
	id := s.msgID
	s.mu.Unlock()
	msg := chatMessage(chatID, thread, id)
	msg["text"] = text
	msg["from"] = map[string]interface{}{"id": userID, "is_bot": false, "first_name": "Tester"}
	if strings.HasPrefix(text, "/") {
		cmd := strings.Fields(text)[0]
		msg["entities"] = []interface{}{map[string]interface{}{"type": "bot_command", "offset": 0, "length": len(cmd)}}
	}
	s.push(map[string]interface{}{"message": msg})
}

// Press pushes a button press on a message the bot sent.
func (s *Server) Press(chatID, userID int64, thread int, messageID int, data string) {
	s.push(map[string]interface{}{"callback_query": map[string]interface{}{
		"id": strconv.Itoa(messageID) + "-press", "data": data, "chat_instance": "x",
		"from":    map[string]interface{}{"id": userID, "is_bot": false, "first_name": "Tester"},
		"message": chatMessage(chatID, thread, messageID),
	}})
}

// MessageID returns the id the fake gave the message a call sent or edited.
func (c Call) MessageID() int { return int(toInt(c.Params["_message_id"])) }

// Calls returns every call so far.
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call(nil), s.calls...)
}

// WaitFor polls until match returns true for some call, or the timeout passes.
func (s *Server) WaitFor(timeout time.Duration, match func(Call) bool) (Call, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, c := range s.Calls() {
			if match(c) {
				return c, true
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return Call{}, false
}
