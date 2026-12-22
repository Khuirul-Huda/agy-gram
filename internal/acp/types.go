// Package acp is a small client for the Agent Client Protocol (ACP): JSON-RPC 2.0
// over an agent's stdin and stdout, one JSON message per line.
//
// It covers what a chat bridge needs: initialize, session/new, session/load,
// session/resume, session/prompt, session/cancel, session/set_mode,
// session/set_model, session/set_config_option, session/update notifications and
// session/request_permission requests. Spec: https://agentclientprotocol.com
package acp

import "encoding/json"

// ProtocolVersion is the ACP major version this client speaks.
const ProtocolVersion = 1

// TextBlock is a text content block.
type TextBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ContentBlock is any content block. Only Text is read by this client; the rest
// is kept raw.
type ContentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"`
	URI      string `json:"uri,omitempty"`
}

// Implementation names a client or agent.
type Implementation struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version,omitempty"`
}

// InitializeResult is the agent's answer to initialize.
type InitializeResult struct {
	ProtocolVersion   int             `json:"protocolVersion"`
	AgentCapabilities json.RawMessage `json:"agentCapabilities,omitempty"`
	AgentInfo         *Implementation `json:"agentInfo,omitempty"`
	AuthMethods       json.RawMessage `json:"authMethods,omitempty"`
}

// SessionMode is one mode a session offers (such as default, plan, acceptEdits).
type SessionMode struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SessionModeState lists a session's modes.
type SessionModeState struct {
	CurrentModeID  string        `json:"currentModeId"`
	AvailableModes []SessionMode `json:"availableModes"`
}

// ModelInfo is one model a session offers (unstable session/set_model API).
type ModelInfo struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SessionModelState lists a session's models.
type SessionModelState struct {
	CurrentModelID  string      `json:"currentModelId"`
	AvailableModels []ModelInfo `json:"availableModels"`
}

// ConfigSelectOption is one value of a select config option.
type ConfigSelectOption struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ConfigOption is a session config option (ACP v1 way of exposing mode, model, effort).
type ConfigOption struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Category     string          `json:"category,omitempty"`
	Type         string          `json:"type"`
	CurrentValue json.RawMessage `json:"currentValue,omitempty"`
	Options      json.RawMessage `json:"options,omitempty"`
}

// SelectValues flattens the options of a select config option (plain list or groups).
func (o ConfigOption) SelectValues() []ConfigSelectOption {
	var flat []ConfigSelectOption
	if json.Unmarshal(o.Options, &flat) == nil && len(flat) > 0 && flat[0].Value != "" {
		return flat
	}
	var groups []struct {
		Options []ConfigSelectOption `json:"options"`
	}
	if json.Unmarshal(o.Options, &groups) == nil {
		flat = flat[:0]
		for _, g := range groups {
			flat = append(flat, g.Options...)
		}
	}
	return flat
}

// SessionSetup is what session/new, session/load and session/resume return.
type SessionSetup struct {
	SessionID     string             `json:"sessionId,omitempty"`
	Modes         *SessionModeState  `json:"modes,omitempty"`
	ModelState    *SessionModelState `json:"models,omitempty"`
	ConfigOptions []ConfigOption     `json:"configOptions,omitempty"`
}

// ToolCallLocation is a file a tool call touches.
type ToolCallLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line,omitempty"`
}

// ToolCallContent is content produced by a tool call: plain content, a diff or a terminal.
type ToolCallContent struct {
	Type       string        `json:"type"`
	Content    *ContentBlock `json:"content,omitempty"`
	Path       string        `json:"path,omitempty"`
	OldText    *string       `json:"oldText,omitempty"`
	NewText    string        `json:"newText,omitempty"`
	TerminalID string        `json:"terminalId,omitempty"`
}

// ToolCall describes a tool call or an update to one. Every field but ToolCallID
// may be empty in an update.
type ToolCall struct {
	ToolCallID string             `json:"toolCallId"`
	Title      string             `json:"title,omitempty"`
	Kind       string             `json:"kind,omitempty"`
	Status     string             `json:"status,omitempty"`
	Content    []ToolCallContent  `json:"content,omitempty"`
	Locations  []ToolCallLocation `json:"locations,omitempty"`
	RawInput   json.RawMessage    `json:"rawInput,omitempty"`
	RawOutput  json.RawMessage    `json:"rawOutput,omitempty"`
	Meta       json.RawMessage    `json:"_meta,omitempty"`
}

// PlanEntry is one step of an agent plan.
type PlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority,omitempty"`
	Status   string `json:"status,omitempty"`
}

// SessionUpdate is the payload of a session/update notification. SessionUpdate
// names the kind: agent_message_chunk, agent_thought_chunk, user_message_chunk,
// tool_call, tool_call_update, plan, current_mode_update, available_commands_update...
type SessionUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`

	// agent_message_chunk, agent_thought_chunk, user_message_chunk
	Content   json.RawMessage `json:"content,omitempty"`
	MessageID string          `json:"messageId,omitempty"`

	// tool_call, tool_call_update
	ToolCall

	// plan
	Entries []PlanEntry `json:"entries,omitempty"`

	// current_mode_update
	CurrentModeID string `json:"currentModeId,omitempty"`
}

// ChunkText returns the text of a message or thought chunk.
func (u SessionUpdate) ChunkText() string {
	var block ContentBlock
	if json.Unmarshal(u.Content, &block) == nil && block.Type == "text" {
		return block.Text
	}
	return ""
}

// ToolContent returns the tool call content of a tool_call or tool_call_update
// (the same "content" key holds a single block in message chunks).
func (u SessionUpdate) ToolContent() []ToolCallContent {
	var items []ToolCallContent
	_ = json.Unmarshal(u.Content, &items)
	return items
}

// PermissionOption is a choice in a permission request.
// Kind is allow_once, allow_always, reject_once or reject_always.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// PermissionRequest is the params of session/request_permission.
type PermissionRequest struct {
	SessionID string             `json:"sessionId"`
	ToolCall  ToolCall           `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
	Meta      json.RawMessage    `json:"_meta,omitempty"`
}

// PermissionOutcome is the client's answer: Selected with an option id, or cancelled.
type PermissionOutcome struct {
	Cancelled bool
	OptionID  string
}

func (o PermissionOutcome) toResult() map[string]interface{} {
	if o.Cancelled || o.OptionID == "" {
		return map[string]interface{}{"outcome": map[string]string{"outcome": "cancelled"}}
	}
	return map[string]interface{}{"outcome": map[string]string{"outcome": "selected", "optionId": o.OptionID}}
}

// PromptResult is the answer to session/prompt.
// StopReason is end_turn, max_tokens, max_turn_requests, refusal or cancelled.
type PromptResult struct {
	StopReason string          `json:"stopReason"`
	Usage      json.RawMessage `json:"usage,omitempty"`
}

// CodeAuthRequired is the error code ACP agents use when they need a login.
const CodeAuthRequired = -32000

// RPCError is a JSON-RPC error returned by the agent.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if len(e.Data) > 0 && string(e.Data) != "null" {
		return e.Message + ": " + string(e.Data)
	}
	return e.Message
}
