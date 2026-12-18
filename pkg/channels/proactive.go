package channels

import (
	"context"
	"errors"

	"github.com/sipeed/picoclaw/pkg/bus"
)

func IsProactive(msg bus.OutboundMessage) bool {
	return msg.Context.Raw["outbound_kind"] == "proactive"
}

// SendProactive bypasses conversational UI state and reports actual send failures.
func (m *Manager) SendProactive(ctx context.Context, name, chat string, sender bus.SenderInfo, text string) error {
	m.mu.RLock()
	w := m.workers[name]
	m.mu.RUnlock()
	if w == nil || !w.ch.IsRunning() {
		return ErrNotRunning
	}
	if sender.PlatformID == "" || chat == "" || !w.ch.IsAllowedSender(sender) {
		return errors.New("recipient not authorized")
	}
	msg := bus.OutboundMessage{Channel: name, ChatID: chat, Content: text, Context: bus.NewOutboundContext(name, chat, "")}
	msg.Context.Raw = map[string]string{"outbound_kind": "proactive"}
	maxLen := 0
	if p, ok := w.ch.(MessageLengthProvider); ok {
		maxLen = p.MaxMessageLength()
	}
	for _, chunk := range splitOutboundMessageContent(msg, maxLen) {
		msg.Content = chunk
		if _, ok := m.sendWithRetry(ctx, name, w, msg); !ok {
			return ErrSendFailed
		}
	}
	return nil
}
