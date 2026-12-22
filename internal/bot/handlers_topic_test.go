package bot

import (
	"testing"

	tele "gopkg.in/telebot.v3"
)

// Commands typed in a forum topic must change that topic, not the main chat.
func TestTopicCommandsChangeTheirOwnTopic(t *testing.T) {
	h, sess := newAgentHandler()
	b := offlineBot(t)
	chat := &tele.Chat{ID: -100}
	inTopic := func(payload string) tele.Context {
		return b.NewContext(tele.Update{Message: &tele.Message{ThreadID: 7, TopicMessage: true, Chat: chat, Payload: payload}})
	}
	topic := sess.ForTopic(-100, 7)
	topic.SetConversationID("topic-conv")
	sess.SetConversationID("main-conv")

	_ = h.HandleNew(inTopic(""))
	if topic.GetConversationID() != "" {
		t.Error("/new in a topic must reset that topic's conversation")
	}
	if sess.GetConversationID() != "main-conv" {
		t.Error("/new in a topic must leave the main chat alone")
	}

	_ = h.HandleEffort(inTopic("high"))
	if topic.GetEffort() != "high" || sess.GetEffort() == "high" {
		t.Errorf("/effort in a topic should set that topic: topic=%q main=%q", topic.GetEffort(), sess.GetEffort())
	}

	_ = h.HandleLang(inTopic("en"))
	if topic.GetLanguage() != "en" || sess.GetLanguage() != "en" {
		t.Error("/lang is a preference for the whole bot and this topic")
	}

	text, _ := h.buildMainMenu(h.getSession(inTopic("")))
	if text == "" {
		t.Fatal("menu should render")
	}
}

// In an ordinary group a reply chain has a thread id, but it is not a topic.
func TestReplyChainSharesTheChatSession(t *testing.T) {
	h, sess := newAgentHandler()
	b := offlineBot(t)
	reply := b.NewContext(tele.Update{Message: &tele.Message{ThreadID: 99, Chat: &tele.Chat{ID: -5}}})
	if h.getSession(reply) != sess {
		t.Error("a reply chain must use the chat's session")
	}
	if topicKey(reply) != "" {
		t.Error("a reply chain must use the chat's runner")
	}
}
