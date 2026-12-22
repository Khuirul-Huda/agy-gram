package storage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	bbolt "go.etcd.io/bbolt"
)

var (
	bucketState        = []byte("state")
	bucketSessions     = []byte("sessions")
	keySession         = []byte("session")
	keyActiveTurn      = []byte("active_turn")
	keyActiveWorkspace = []byte("active_workspace")
)

// ActiveTurn tracks an in-flight prompt turn to recover or notify upon crash/restart.
type ActiveTurn struct {
	ChatID         int64     `json:"chat_id"`
	ThreadID       int       `json:"thread_id"`
	MessageID      int       `json:"message_id"`
	ConversationID string    `json:"conversation_id"`
	Prompt         string    `json:"prompt"`
	StartedAt      time.Time `json:"started_at"`
}

// SessionState stores persistent session information across bot restarts.
type SessionState struct {
	ConversationID         string    `json:"conversation_id"`
	Title                  string    `json:"title"`
	Workspace              string    `json:"workspace"`
	ContinueSession        bool      `json:"continue_session"`
	Mode                   string    `json:"mode"`
	Model                  string    `json:"model"`
	Effort                 string    `json:"effort"`
	Language               string    `json:"language"`
	Agent                  string    `json:"agent,omitempty"`
	ThinkingEnabled        bool      `json:"thinking_enabled"`
	LastUserID             int64     `json:"last_user_id"`
	LastDeliveredStepIndex int       `json:"last_delivered_step_index"`
	UpdatedAt              time.Time `json:"updated_at"`
}

// BoltStore provides lightning-fast embedded key-value storage using bbolt.
type BoltStore struct {
	db *bbolt.DB
}

// Open initializes or opens a bbolt database at the given file path.
func Open(dbPath string) (*BoltStore, error) {
	dir := filepath.Dir(dbPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, fmt.Errorf("failed to create directory for bolt db: %w", err)
		}
	}

	opts := &bbolt.Options{
		Timeout: 2 * time.Second,
	}

	db, err := bbolt.Open(dbPath, 0600, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to open bolt db at %s: %w", dbPath, err)
	}

	// Ensure standard buckets exist
	err = db.Update(func(tx *bbolt.Tx) error {
		if _, bErr := tx.CreateBucketIfNotExists(bucketState); bErr != nil {
			return bErr
		}
		if _, bErr := tx.CreateBucketIfNotExists(bucketSessions); bErr != nil {
			return bErr
		}
		return nil
	})
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("failed to initialize buckets in bolt db: %w", err)
	}

	return &BoltStore{db: db}, nil
}

// Close closes the database cleanly.
func (s *BoltStore) Close() error {
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

// SaveSession persists the active session state and archives it into sessions history.
func (s *BoltStore) SaveSession(state SessionState) error {
	return s.SaveTopicSession("", state)
}

// SaveTopicSession persists session state scoped to a specific forum topic.
func (s *BoltStore) SaveTopicSession(topicKey string, state SessionState) error {
	state.UpdatedAt = time.Now()
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("failed to marshal session state: %w", err)
	}

	key := keySession
	if topicKey != "" {
		key = []byte("topic:" + topicKey)
	}

	return s.db.Update(func(tx *bbolt.Tx) error {
		bState := tx.Bucket(bucketState)
		if bState == nil {
			return fmt.Errorf("bucket %s not found", bucketState)
		}
		if err := bState.Put(key, data); err != nil {
			return err
		}

		if state.ConversationID != "" {
			bSessions := tx.Bucket(bucketSessions)
			if bSessions != nil {
				_ = bSessions.Put([]byte(state.ConversationID), data)
			}
		}
		return nil
	})
}

// LoadSession retrieves the persistent session state. Returns nil if none exists.
func (s *BoltStore) LoadSession() (*SessionState, error) {
	return s.LoadTopicSession("")
}

// LoadTopicSession retrieves persistent session state scoped to a specific forum topic.
func (s *BoltStore) LoadTopicSession(topicKey string) (*SessionState, error) {
	var state SessionState
	var found bool

	key := keySession
	if topicKey != "" {
		key = []byte("topic:" + topicKey)
	}

	err := s.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketState)
		if b == nil {
			return nil
		}
		data := b.Get(key)
		if len(data) == 0 {
			return nil
		}
		found = true
		return json.Unmarshal(data, &state)
	})

	if err != nil {
		return nil, fmt.Errorf("failed to load session state: %w", err)
	}
	if !found {
		return nil, nil
	}
	return &state, nil
}

// activeTurnKey is the per-topic key for an in-flight turn. The old single key
// (keyActiveTurn) is still read so a turn journaled before an upgrade is recovered.
func activeTurnKey(chatID int64, threadID int) []byte {
	return []byte(fmt.Sprintf("%s:%d:%d", keyActiveTurn, chatID, threadID))
}

// SaveActiveTurn persists metadata of an in-flight prompt turn, one per topic.
func (s *BoltStore) SaveActiveTurn(turn ActiveTurn) error {
	data, err := json.Marshal(turn)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketState)
		if b == nil {
			return fmt.Errorf("bucket %s not found", bucketState)
		}
		return b.Put(activeTurnKey(turn.ChatID, turn.ThreadID), data)
	})
}

// StartActiveTurn journals a turn unless the topic already has one in flight,
// and reports whether it did. Two messages that reach a topic together must not
// overwrite (and then clear) each other's journal.
func (s *BoltStore) StartActiveTurn(turn ActiveTurn) (bool, error) {
	data, err := json.Marshal(turn)
	if err != nil {
		return false, err
	}
	started := false
	err = s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketState)
		if b == nil {
			return fmt.Errorf("bucket %s not found", bucketState)
		}
		key := activeTurnKey(turn.ChatID, turn.ThreadID)
		if b.Get(key) != nil {
			return nil
		}
		started = true
		return b.Put(key, data)
	})
	return started, err
}

// LoadActiveTurns returns every in-flight turn that was interrupted, across topics.
func (s *BoltStore) LoadActiveTurns() ([]ActiveTurn, error) {
	var turns []ActiveTurn
	prefix := append(append([]byte{}, keyActiveTurn...), ':')
	err := s.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketState)
		if b == nil {
			return nil
		}
		if legacy := b.Get(keyActiveTurn); len(legacy) > 0 {
			var t ActiveTurn
			if json.Unmarshal(legacy, &t) == nil {
				turns = append(turns, t)
			}
		}
		c := b.Cursor()
		for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
			var t ActiveTurn
			if json.Unmarshal(v, &t) == nil {
				turns = append(turns, t)
			}
		}
		return nil
	})
	return turns, err
}

// LoadActiveTurn returns one interrupted turn, if any. Kept for callers that only need one.
func (s *BoltStore) LoadActiveTurn() (*ActiveTurn, error) {
	turns, err := s.LoadActiveTurns()
	if err != nil || len(turns) == 0 {
		return nil, err
	}
	return &turns[0], nil
}

// ClearActiveTurnFor deletes the in-flight marker of one topic.
func (s *BoltStore) ClearActiveTurnFor(chatID int64, threadID int) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketState)
		if b == nil {
			return nil
		}
		return b.Delete(activeTurnKey(chatID, threadID))
	})
}

// ClearActiveTurn deletes every in-flight marker, including the legacy one.
func (s *BoltStore) ClearActiveTurn() error {
	prefix := append(append([]byte{}, keyActiveTurn...), ':')
	return s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketState)
		if b == nil {
			return nil
		}
		var keys [][]byte
		c := b.Cursor()
		for k, _ := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, _ = c.Next() {
			keys = append(keys, append([]byte{}, k...))
		}
		for _, k := range keys {
			if err := b.Delete(k); err != nil {
				return err
			}
		}
		return b.Delete(keyActiveTurn)
	})
}

// ListSessions returns recent conversation sessions sorted by UpdatedAt descending.
func (s *BoltStore) ListSessions(limit int) ([]SessionState, error) {
	var sessions []SessionState

	err := s.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketSessions)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var st SessionState
			if err := json.Unmarshal(v, &st); err == nil {
				sessions = append(sessions, st)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(sessions, func(i, j int) bool {
		return sessions[i].UpdatedAt.After(sessions[j].UpdatedAt)
	})

	if limit > 0 && len(sessions) > limit {
		sessions = sessions[:limit]
	}

	return sessions, nil
}

// GetSession retrieves a specific session by conversation ID.
func (s *BoltStore) GetSession(convID string) (*SessionState, error) {
	var state SessionState
	var found bool

	err := s.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketSessions)
		if b == nil {
			return nil
		}
		data := b.Get([]byte(convID))
		if len(data) == 0 {
			return nil
		}
		found = true
		return json.Unmarshal(data, &state)
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return &state, nil
}

// DeleteSession removes a session from history.
func (s *BoltStore) DeleteSession(convID string) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketSessions)
		if b != nil {
			return b.Delete([]byte(convID))
		}
		return nil
	})
}
