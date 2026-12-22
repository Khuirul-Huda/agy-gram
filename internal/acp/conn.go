package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Handler receives what an agent sends for one session.
type Handler interface {
	// OnUpdate is called for every session/update notification, in order.
	OnUpdate(update SessionUpdate)
	// OnPermission must return the user's choice. It runs in its own goroutine
	// and should give up when ctx is done.
	OnPermission(ctx context.Context, req PermissionRequest) PermissionOutcome
}

// ErrClosed is returned for calls on a connection whose agent has exited.
var ErrClosed = errors.New("acp: agent process has exited")

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcReply struct {
	result json.RawMessage
	err    *RPCError
}

// Options describe how to start an agent.
type Options struct {
	Command       string
	Args          []string
	Env           []string // full environment; nil inherits the bot's
	Dir           string
	ClientName    string
	ClientVersion string // some agents (OpenCode) reject an initialize without it
	// InitTimeout bounds the initialize handshake (default 60s).
	InitTimeout time.Duration
}

// Conn is a running ACP agent process.
type Conn struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	writeM sync.Mutex

	nextID  atomic.Int64
	mu      sync.Mutex
	pending map[int64]chan rpcReply
	handler map[string]Handler

	permCtx    context.Context
	permCancel context.CancelFunc

	done    chan struct{}
	doneErr error
	stderr  *tailBuffer

	Init InitializeResult
}

// Start launches the agent and runs the initialize handshake.
func Start(ctx context.Context, opts Options) (*Conn, error) {
	cmd := exec.Command(opts.Command, opts.Args...)
	cmd.Dir = opts.Dir
	if opts.Env != nil {
		cmd.Env = opts.Env
	}
	// Own process group, so Close can stop the agent and everything it started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	tail := &tailBuffer{max: 8 * 1024}
	cmd.Stderr = tail
	// Tools the agent starts can inherit stderr and outlive it; without a delay
	// Wait would block on that pipe and the connection would never report exit.
	cmd.WaitDelay = 3 * time.Second

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", opts.Command, err)
	}

	permCtx, permCancel := context.WithCancel(context.Background())
	c := &Conn{
		cmd:        cmd,
		stdin:      stdin,
		pending:    make(map[int64]chan rpcReply),
		handler:    make(map[string]Handler),
		permCtx:    permCtx,
		permCancel: permCancel,
		done:       make(chan struct{}),
		stderr:     tail,
	}
	go c.readLoop(stdout)

	initTimeout := opts.InitTimeout
	if initTimeout <= 0 {
		initTimeout = 60 * time.Second
	}
	initCtx, cancel := context.WithTimeout(ctx, initTimeout)
	defer cancel()

	name := opts.ClientName
	if name == "" {
		name = "agent-gram"
	}
	version := opts.ClientVersion
	if version == "" {
		version = "1.0.0"
	}
	params := map[string]interface{}{
		"protocolVersion": ProtocolVersion,
		// The bridge offers no file system or terminal of its own: agents use their own tools.
		"clientCapabilities": map[string]interface{}{
			"fs":       map[string]bool{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		"clientInfo": Implementation{Name: name, Title: name, Version: version},
	}
	if err := c.Call(initCtx, "initialize", params, &c.Init); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("initialize %s: %w%s", opts.Command, err, c.stderrHint())
	}
	if c.Init.ProtocolVersion != ProtocolVersion {
		_ = c.Close()
		return nil, fmt.Errorf("initialize %s: agent speaks ACP version %d, this bridge speaks %d", opts.Command, c.Init.ProtocolVersion, ProtocolVersion)
	}
	return c, nil
}

// Done is closed when the agent process exits.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Alive reports whether the agent process is still running.
func (c *Conn) Alive() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

// Stderr returns the last few KB the agent wrote to stderr, for error messages.
func (c *Conn) Stderr() string { return c.stderr.String() }

func (c *Conn) stderrHint() string {
	if s := strings.TrimSpace(c.Stderr()); s != "" {
		return "\nagent stderr: " + lastLines(s, 6)
	}
	return ""
}

// Register routes a session's notifications and permission requests to h.
func (c *Conn) Register(sessionID string, h Handler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handler[sessionID] = h
}

// Unregister stops routing a session.
func (c *Conn) Unregister(sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.handler, sessionID)
}

// Call sends a request and decodes the result into out (which may be nil).
func (c *Conn) Call(ctx context.Context, method string, params, out interface{}) error {
	id := c.nextID.Add(1)
	ch := make(chan rpcReply, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	if err := c.send(map[string]interface{}{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return err
	}

	select {
	case reply := <-ch:
		if reply.err != nil {
			return reply.err
		}
		if out != nil && len(reply.result) > 0 && string(reply.result) != "null" {
			if err := json.Unmarshal(reply.result, out); err != nil {
				return fmt.Errorf("acp: decode %s result: %w", method, err)
			}
		}
		return nil
	case <-c.done:
		return fmt.Errorf("%w%s", ErrClosed, c.stderrHint())
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Notify sends a notification (no reply expected).
func (c *Conn) Notify(method string, params interface{}) error {
	return c.send(map[string]interface{}{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *Conn) send(msg interface{}) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if !c.Alive() {
		return ErrClosed
	}
	c.writeM.Lock()
	defer c.writeM.Unlock()
	_, err = c.stdin.Write(append(data, '\n'))
	return err
}

func (c *Conn) readLoop(stdout io.Reader) {
	reader := bufio.NewReaderSize(stdout, 256*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if trimmed := strings.TrimSpace(string(line)); strings.HasPrefix(trimmed, "{") {
			c.dispatch([]byte(trimmed))
		}
		if err != nil {
			break
		}
	}
	waitErr := c.cmd.Wait()
	c.mu.Lock()
	c.doneErr = waitErr
	c.mu.Unlock()
	c.permCancel()
	close(c.done)
}

func (c *Conn) dispatch(raw []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		slog.Debug("acp: ignoring non-JSON-RPC line", "error", err)
		return
	}

	switch {
	case msg.Method == "" && len(msg.ID) > 0: // reply to one of our calls
		var id int64
		if json.Unmarshal(msg.ID, &id) != nil {
			return
		}
		c.mu.Lock()
		ch := c.pending[id]
		c.mu.Unlock()
		if ch != nil {
			ch <- rpcReply{result: msg.Result, err: msg.Error}
		}

	case msg.Method != "" && len(msg.ID) > 0: // request from the agent
		go c.handleRequest(msg)

	case msg.Method == "session/update":
		var params struct {
			SessionID string        `json:"sessionId"`
			Update    SessionUpdate `json:"update"`
		}
		if json.Unmarshal(msg.Params, &params) != nil {
			return
		}
		if h := c.handlerFor(params.SessionID); h != nil {
			h.OnUpdate(params.Update)
		}
	}
}

func (c *Conn) handlerFor(sessionID string) Handler {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.handler[sessionID]
}

func (c *Conn) handleRequest(msg rpcMessage) {
	reply := func(result interface{}, rpcErr *RPCError) {
		out := map[string]interface{}{"jsonrpc": "2.0", "id": msg.ID}
		if rpcErr != nil {
			out["error"] = rpcErr
		} else {
			out["result"] = result
		}
		_ = c.send(out)
	}

	switch msg.Method {
	case "session/request_permission":
		var req PermissionRequest
		if err := json.Unmarshal(msg.Params, &req); err != nil {
			reply(nil, &RPCError{Code: -32602, Message: "invalid params"})
			return
		}
		h := c.handlerFor(req.SessionID)
		if h == nil {
			// Nobody is listening for this session: refuse rather than allow.
			reply(PermissionOutcome{Cancelled: true}.toResult(), nil)
			return
		}
		reply(h.OnPermission(c.permCtx, req).toResult(), nil)
	default:
		// The bridge advertises no fs or terminal capability, so anything else is unsupported.
		reply(nil, &RPCError{Code: -32601, Message: "method not found: " + msg.Method})
	}
}

// Close stops the agent process group and waits briefly for it to exit.
func (c *Conn) Close() error {
	_ = c.stdin.Close()
	select {
	case <-c.done:
		return nil
	case <-time.After(2 * time.Second):
	}
	if c.cmd.Process != nil {
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	}
	select {
	case <-c.done:
	case <-time.After(3 * time.Second):
	}
	return nil
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

func lastLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
