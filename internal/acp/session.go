package acp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// Capabilities are the parts of the agent's initialize answer the bridge uses.
type Capabilities struct {
	LoadSession bool
	Resume      bool
	Image       bool
	Audio       bool
}

// Capabilities reads what the agent advertised in initialize.
func (c *Conn) Capabilities() Capabilities {
	var raw struct {
		LoadSession        bool `json:"loadSession"`
		PromptCapabilities struct {
			Image bool `json:"image"`
			Audio bool `json:"audio"`
		} `json:"promptCapabilities"`
		SessionCapabilities struct {
			Resume json.RawMessage `json:"resume"`
		} `json:"sessionCapabilities"`
	}
	_ = json.Unmarshal(c.Init.AgentCapabilities, &raw)
	resume := len(raw.SessionCapabilities.Resume) > 0 && string(raw.SessionCapabilities.Resume) != "null" && string(raw.SessionCapabilities.Resume) != "false"
	return Capabilities{
		LoadSession: raw.LoadSession,
		Resume:      resume,
		Image:       raw.PromptCapabilities.Image,
		Audio:       raw.PromptCapabilities.Audio,
	}
}

func sessionParams(cwd string) map[string]interface{} {
	return map[string]interface{}{"cwd": cwd, "mcpServers": []interface{}{}}
}

// NewSession creates a session whose working directory is cwd (absolute).
func (c *Conn) NewSession(ctx context.Context, cwd string, h Handler) (*SessionSetup, error) {
	var setup SessionSetup
	if err := c.Call(ctx, "session/new", sessionParams(cwd), &setup); err != nil {
		return nil, err
	}
	if setup.SessionID == "" {
		return nil, errors.New("acp: session/new returned no sessionId")
	}
	c.Register(setup.SessionID, h)
	return &setup, nil
}

// OpenSession reopens an existing session. It tries session/resume (no history
// replay) and then session/load (replays history, which h receives as updates).
func (c *Conn) OpenSession(ctx context.Context, sessionID, cwd string, h Handler) (*SessionSetup, error) {
	caps := c.Capabilities()
	params := sessionParams(cwd)
	params["sessionId"] = sessionID

	var lastErr error = errors.New("acp: agent supports neither session/resume nor session/load")
	// Some agents implement resume without advertising it, so it is tried whenever load is missing too.
	if caps.Resume || !caps.LoadSession {
		c.Register(sessionID, h)
		var setup SessionSetup
		if err := c.Call(ctx, "session/resume", params, &setup); err == nil {
			setup.SessionID = sessionID
			return &setup, nil
		} else {
			lastErr = err
			c.Unregister(sessionID)
		}
	}
	if caps.LoadSession {
		// During load the agent replays the conversation as updates; drop them.
		c.Register(sessionID, discardUpdates{h})
		var setup SessionSetup
		if err := c.Call(ctx, "session/load", params, &setup); err != nil {
			c.Unregister(sessionID)
			return nil, err
		}
		c.Register(sessionID, h)
		setup.SessionID = sessionID
		return &setup, nil
	}
	return nil, lastErr
}

type discardUpdates struct{ Handler }

func (discardUpdates) OnUpdate(SessionUpdate) {}

// Prompt sends one user turn and blocks until the agent ends it.
func (c *Conn) Prompt(ctx context.Context, sessionID string, blocks []ContentBlock) (*PromptResult, error) {
	var res PromptResult
	err := c.Call(ctx, "session/prompt", map[string]interface{}{"sessionId": sessionID, "prompt": blocks}, &res)
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// Cancel asks the agent to stop the running turn of a session.
func (c *Conn) Cancel(sessionID string) error {
	return c.Notify("session/cancel", map[string]string{"sessionId": sessionID})
}

// SetMode switches the session mode, using session/set_mode or, when the agent
// exposes modes as a config option, session/set_config_option.
func (c *Conn) SetMode(ctx context.Context, setup *SessionSetup, modeID string) error {
	if setup.Modes != nil {
		return c.Call(ctx, "session/set_mode", map[string]string{"sessionId": setup.SessionID, "modeId": modeID}, nil)
	}
	if opt := setup.ConfigOption("mode"); opt != nil {
		return c.setConfig(ctx, setup.SessionID, opt.ID, modeID)
	}
	return errors.New("acp: agent offers no modes")
}

// SetModel switches the session model, preferring the v1 config option.
func (c *Conn) SetModel(ctx context.Context, setup *SessionSetup, modelID string) error {
	if opt := setup.ConfigOption("model"); opt != nil {
		return c.setConfig(ctx, setup.SessionID, opt.ID, modelID)
	}
	return c.Call(ctx, "session/set_model", map[string]string{"sessionId": setup.SessionID, "modelId": modelID}, nil)
}

// SetEffort sets the reasoning effort when the agent exposes a thought_level option.
func (c *Conn) SetEffort(ctx context.Context, setup *SessionSetup, level string) error {
	opt := setup.ConfigOption("thought_level")
	if opt == nil {
		return errors.New("acp: agent offers no effort setting")
	}
	return c.setConfig(ctx, setup.SessionID, opt.ID, level)
}

func (c *Conn) setConfig(ctx context.Context, sessionID, configID, value string) error {
	return c.Call(ctx, "session/set_config_option", map[string]string{
		"sessionId": sessionID, "configId": configID, "value": value,
	}, nil)
}

// ConfigOption returns the first config option of a category (mode, model, thought_level).
func (s *SessionSetup) ConfigOption(category string) *ConfigOption {
	for i := range s.ConfigOptions {
		if s.ConfigOptions[i].Category == category {
			return &s.ConfigOptions[i]
		}
	}
	return nil
}

// ModeIDs lists the mode ids the session offers.
func (s *SessionSetup) ModeIDs() []string {
	var ids []string
	if s.Modes != nil {
		for _, m := range s.Modes.AvailableModes {
			ids = append(ids, m.ID)
		}
		return ids
	}
	if opt := s.ConfigOption("mode"); opt != nil {
		for _, v := range opt.SelectValues() {
			ids = append(ids, v.Value)
		}
	}
	return ids
}

// Models lists the models the session offers as id and display name.
func (s *SessionSetup) Models() []ModelInfo {
	if opt := s.ConfigOption("model"); opt != nil {
		var out []ModelInfo
		for _, v := range opt.SelectValues() {
			out = append(out, ModelInfo{ModelID: v.Value, Name: v.Name})
		}
		return out
	}
	if s.ModelState != nil {
		return s.ModelState.AvailableModels
	}
	return nil
}

// MatchMode finds the session mode that best matches a bridge mode name such as
// "accept-edits" (which agents may call acceptEdits or accept_edits).
func (s *SessionSetup) MatchMode(want string) (string, bool) {
	norm := func(v string) string {
		return strings.NewReplacer("-", "", "_", "", " ", "").Replace(strings.ToLower(v))
	}
	w := norm(want)
	for _, id := range s.ModeIDs() {
		if norm(id) == w {
			return id, true
		}
	}
	return "", false
}
