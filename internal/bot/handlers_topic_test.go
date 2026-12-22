package bot

import (
	"testing"
	"time"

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

func TestChoiceButtonsAreUniqueAndExpire(t *testing.T) {
	h, _ := newAgentHandler()
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		menu := h.buildChoiceMenu([]string{"Yes", "No"})
		for _, row := range menu.InlineKeyboard {
			for _, b := range row {
				if seen[b.Data] {
					t.Fatalf("two menus share a button id %q: pressing an old one would run the new choice", b.Data)
				}
				seen[b.Data] = true
			}
		}
	}
	h.choiceCache.Store("old", choiceEntry{text: "x", at: time.Now().Add(-2 * choiceTTL)})
	h.buildChoiceMenu([]string{"A"})
	if _, ok := h.choiceCache.Load("old"); ok {
		t.Error("old choices should be forgotten")
	}
}
