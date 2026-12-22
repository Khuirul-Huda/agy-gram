package bot

import tele "gopkg.in/telebot.v3"

// topicThread returns the forum topic an update belongs to, or 0 outside forum topics.
// Only topic messages count: in ordinary groups a reply chain also has a thread id,
// and Telegram rejects sends that name it.
func topicThread(c tele.Context) int {
	if c == nil {
		return 0
	}
	msg := c.Message()
	if cb := c.Callback(); cb != nil && cb.Message != nil {
		msg = cb.Message
	}
	if msg == nil || !msg.TopicMessage {
		return 0
	}
	return msg.ThreadID
}

// withThread puts a message in a forum topic. The SendOptions go first because
// telebot lets a later *SendOptions replace everything before it.
func withThread(threadID int, opts ...interface{}) []interface{} {
	if threadID == 0 {
		return opts
	}
	return append([]interface{}{&tele.SendOptions{ThreadID: threadID}}, opts...)
}

// topicContext makes c.Send answer inside the forum topic the update came from.
// Without it every reply lands in the group's General topic.
type topicContext struct {
	tele.Context
	threadID int
}

func (c topicContext) Send(what interface{}, opts ...interface{}) error {
	_, err := c.Bot().Send(c.Recipient(), what, withThread(c.threadID, opts...)...)
	return err
}

// keepTopic is middleware that wraps the context of updates from forum topics.
func keepTopic(next tele.HandlerFunc) tele.HandlerFunc {
	return func(c tele.Context) error {
		if thread := topicThread(c); thread != 0 {
			return next(topicContext{Context: c, threadID: thread})
		}
		return next(c)
	}
}

// Notify shows "typing…" in the topic instead of the General topic.
func (c topicContext) Notify(action tele.ChatAction) error {
	return c.Bot().Notify(c.Recipient(), action, c.threadID)
}
