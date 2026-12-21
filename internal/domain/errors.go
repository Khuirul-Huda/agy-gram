package domain

import (
	"errors"
	"fmt"
)

var (
	// ErrAgentBusy is returned when a prompt execution is requested while another is in progress.
	ErrAgentBusy = errors.New("agent is currently busy processing another request")

	// ErrTooManyTurns is returned when the configured number of turns are already running across topics.
	ErrTooManyTurns = errors.New("too many agent turns are running at once")

	// ErrNoActiveProcess is returned when cancellation is requested but no process is running.
	ErrNoActiveProcess = errors.New("no active agent process to cancel")

	// ErrExecutionCancelled is returned when an execution was cancelled by the user.
	ErrExecutionCancelled = errors.New("agent execution was cancelled")

	// ErrEmptyPrompt is returned when an empty prompt is submitted.
	ErrEmptyPrompt = errors.New("prompt cannot be empty")
)

// BlockedCommandError is returned when the command guard stopped a turn because
// the agent started a command that matches a risky pattern.
type BlockedCommandError struct {
	Command string
	Reason  string
}

func (e *BlockedCommandError) Error() string {
	return fmt.Sprintf("blocked risky command (%s): %s", e.Reason, e.Command)
}
