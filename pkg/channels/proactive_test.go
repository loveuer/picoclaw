package channels

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"

	"github.com/sipeed/picoclaw/pkg/bus"
)

func TestProactiveDoesNotTouchConversation(t *testing.T) {
	m := newTestManager()
	ch := &mockChannel{}
	ch.SetRunning(true)
	ch.allowList = []string{"sender"}
	m.workers["weixin"] = &channelWorker{ch: ch, limiter: rate.NewLimiter(rate.Inf, 1)}
	m.channels["weixin"] = ch
	stopped := false
	m.typingStops.Store("weixin:chat", typingEntry{stop: func() { stopped = true }})
	send := func(id string) error {
		return m.SendProactive(t.Context(), "weixin", "chat", bus.SenderInfo{Platform: "weixin", PlatformID: id}, "通知")
	}
	require.Error(t, send("stranger"))
	require.Empty(t, ch.sentMessages)
	ch.sendFn = func(_ context.Context, msg bus.OutboundMessage) error {
		require.True(t, IsProactive(msg))
		return ErrSendFailed
	}
	require.Error(t, send("sender"))
	ch.sendFn = nil
	require.NoError(t, send("sender"))
	require.False(t, stopped)
}
