package channels

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"

	"github.com/sipeed/picoclaw/pkg/bus"
)

func TestPreambleRequestText(t *testing.T) {
	for _, row := range []struct {
		channel, input, want string
	}{
		{"telegram", "推荐一本教材", "推荐一本教材"},
		{"telegram", "看图 [image: photo 1]", "看图"},
		{"feishu", "[image: photo]", ""},
		{"weixin", "[voice]", ""},
		{"telegram", "/new 查天气", ""},
		{"cli", "查天气", ""},
		{"system", "查天气", ""},
		{"mqtt", "查天气", ""},
	} {
		msg := bus.InboundMessage{Channel: row.channel, ChatID: "chat", Content: row.input}
		require.Equal(t, row.want, PreambleRequestText(msg), row.input)
	}
	msg := bus.InboundMessage{
		Channel: "weixin", ChatID: "chat", Content: "查天气\n引用的旧消息",
		PrivateChat: &bus.PrivateChat{Text: "查天气"},
	}
	require.Equal(t, "查天气", PreambleRequestText(msg))
	authored := "推荐教材"
	msg.AuthoredText = &authored
	require.Equal(t, "推荐教材", PreambleRequestText(msg))
	authored = ""
	require.Empty(t, PreambleRequestText(msg))
}

func TestPreambleSendNeitherRetriesNorConsumesTurnIndicators(t *testing.T) {
	m := newTestManager()
	ch := &mockChannel{sendFn: func(context.Context, bus.OutboundMessage) error {
		return ErrTemporary
	}}
	m.channels["test"] = ch
	m.workers["test"] = &channelWorker{ch: ch, limiter: rate.NewLimiter(rate.Inf, 1)}
	m.RecordPlaceholder("test", "chat", "placeholder")
	m.RecordTypingStop("test", "chat", func() { t.Error("preamble stopped typing") })
	msg := bus.OutboundMessage{
		Content: "先帮你看看…",
		Context: bus.InboundContext{
			Channel: "test", ChatID: "chat", TopicID: "42",
			Raw: map[string]string{"outbound_kind": OutboundKindPreamble},
		},
	}
	require.True(t, errors.Is(m.SendMessage(t.Context(), msg), ErrTemporary))
	require.Len(t, ch.sentMessages, 1)
	require.Equal(t, "42", ch.sentMessages[0].Context.TopicID)
	require.Zero(t, ch.editedMessages)
	_, exists := m.placeholders.Load("test:chat")
	require.True(t, exists)
}
