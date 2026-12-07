package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/memory"
	"github.com/sipeed/picoclaw/pkg/providers"
)

type preambleChannelManager struct {
	recordingChannelManager
	send func(context.Context, bus.OutboundMessage) error
}

func (m *preambleChannelManager) SendMessage(ctx context.Context, msg bus.OutboundMessage) error {
	return m.send(ctx, msg)
}

func preambleTestMessage(kind string) bus.InboundMessage {
	return bus.InboundMessage{
		Content: "推荐一本教材",
		Context: bus.InboundContext{
			Channel: "telegram", ChatID: "chat", ChatType: kind, TopicID: "42", MessageID: "incoming",
		},
	}
}

func receivePreambleTest[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(preambleBudget + time.Second):
		t.Fatal("timed out waiting for preamble test")
		var zero T
		return zero
	}
}

func TestGatewayPreambleRunsAlongsideTurnAndStaysOutOfHistory(t *testing.T) {
	for _, test := range []struct {
		name, chatType string
		clear          bool
	}{
		{name: "direct", chatType: "direct"},
		{name: "group", chatType: "group"},
		{name: "after /new", chatType: "group", clear: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ackInput := make(chan []providers.Message, 1)
			mainStarted := make(chan struct{}, 1)
			releaseAck, releaseMain := make(chan struct{}), make(chan struct{})
			delivered := make(chan bus.OutboundMessage, 1)
			provider := classificationProvider(func(ctx context.Context, msgs []providers.Message, defs []providers.ToolDefinition) (*providers.LLMResponse, error) {
				if msgs[0].Content == preamblePrompt {
					ackInput <- msgs
					if len(defs) != 0 {
						return nil, errors.New("preamble obtained tools")
					}
					select {
					case <-releaseAck:
						return &providers.LLMResponse{Content: "好的，我帮你看看初级教材…"}, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				mainStarted <- struct{}{}
				select {
				case <-releaseMain:
					return &providers.LLMResponse{Content: "推荐《HSK 标准教程》。"}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
			al, msgBus := newConversationTestLoop(t, provider)
			al.channelManager = &preambleChannelManager{send: func(_ context.Context, msg bus.OutboundMessage) error {
				delivered <- msg
				return nil
			}}
			msg := preambleTestMessage(test.chatType)
			msg.Content = "是初级的"
			msg.Context.ReplyToMessageID = "earlier-message"
			if test.chatType == "direct" {
				msg.PrivateChat = &bus.PrivateChat{Text: msg.Content}
			}
			msg = bus.NormalizeInboundMessage(msg)
			route, agent, err := al.resolveMessageRoute(msg)
			require.NoError(t, err)
			key := inboundSessionKey(al.allocateRouteSession(route, msg), msg)
			other := newConversationTestMessage("另一个聊天", "other-chat")
			otherRoute, _, err := al.resolveMessageRoute(other)
			require.NoError(t, err)
			otherKey := inboundSessionKey(al.allocateRouteSession(otherRoute, other), other)
			agent.Sessions.AddMessage(otherKey, "user", "别的会话的请求")
			longRequest := strings.Repeat("长", preambleHistoryRunes+10)
			history := []providers.Message{
				{Role: "user", Content: "已超出五条范围"},
				{Role: "user", Content: "第一条"},
				{Role: "user", Content: longRequest},
				{Role: "user", Content: "第三条"},
				{Role: "user", Content: "第四条"},
				{Role: "user", Content: "推荐一本中文教材"},
				{Role: "assistant", Content: "助手回答"},
				{Role: "tool", Content: "工具结果"},
				{Role: "user", Content: "[SubTurn Result] 内部结果"},
				{Role: "user", Content: "[image: photo]"},
			}
			_, err = agent.memoryDB.AppendTurn(t.Context(), memory.SessionWrite{
				Key: key, Private: test.chatType == "direct",
			}, history)
			require.NoError(t, err)
			agent.Sessions.SetSummary(key, "历史摘要")
			wantPrevious := []string{
				"第一条", strings.Repeat("长", preambleHistoryRunes) + "…", "第三条", "第四条", "推荐一本中文教材",
			}
			if test.clear {
				clear := msg
				clear.Content = "/new"
				reply, err := al.processMessage(t.Context(), clear)
				require.NoError(t, err)
				require.Equal(t, "Chat history cleared!", reply)
				history, wantPrevious = nil, nil
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				al.runTurnWithSteering(t.Context(), msg)
			}()
			input := receivePreambleTest(t, ackInput)
			require.Len(t, input, 2)
			require.Equal(t, providers.Message{Role: "system", Content: preamblePrompt}, input[0])
			require.Equal(t, "user", input[1].Role)
			var payload preambleRequest
			require.NoError(t, json.Unmarshal([]byte(input[1].Content), &payload))
			require.Equal(t, preambleRequest{Current: msg.Content, Previous: wantPrevious}, payload)
			receivePreambleTest(t, mainStarted)
			close(releaseAck)
			ack := receivePreambleTest(t, delivered)
			require.True(t, channels.IsPreamble(ack))
			require.Equal(t, "42", ack.Context.TopicID)
			require.Equal(t, "incoming", ack.Context.ReplyToMessageID)
			require.Equal(t, "好的，我帮你看看初级教材…", ack.Content)
			close(releaseMain)
			receivePreambleTest(t, done)
			final := receivePreambleTest(t, msgBus.OutboundChan())
			require.Equal(t, "推荐《HSK 标准教程》。", final.Content)
			require.Empty(t, delivered)
			db := al.GetRegistry().GetDefaultAgent().memoryDB
			snap, err := db.ReadSession(t.Context(), ack.SessionKey)
			require.NoError(t, err)
			require.Len(t, snap.Messages, len(history)+2)
			require.Equal(t, final.Content, snap.Messages[len(history)+1].Content)
			batch, err := db.ReadReview(t.Context(), ack.SessionKey)
			require.NoError(t, err)
			if test.chatType == "direct" {
				require.Len(t, batch.Notes, 1)
				require.Equal(t, msg.Content, batch.Notes[0].Text)
			} else {
				require.Empty(t, batch.Notes)
			}
		})
	}
}

func TestGatewayPreambleSkipsLateAndFailedGeneration(t *testing.T) {
	for _, scenario := range []string{"formal answer first", "provider error", "empty", "timeout"} {
		t.Run(scenario, func(t *testing.T) {
			ackStarted, ackFinished, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var deliveries = make(chan bus.OutboundMessage, 1)
			provider := classificationProvider(func(ctx context.Context, msgs []providers.Message, _ []providers.ToolDefinition) (*providers.LLMResponse, error) {
				if msgs[0].Content != preamblePrompt {
					select {
					case <-ackStarted:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					if scenario != "formal answer first" {
						<-ackFinished
					}
					return &providers.LLMResponse{Content: "最终回答"}, nil
				}
				close(ackStarted)
				defer close(ackFinished)
				switch scenario {
				case "provider error":
					return nil, errors.New("provider error")
				case "empty":
					return &providers.LLMResponse{}, nil
				default:
					<-ctx.Done()
					return &providers.LLMResponse{Content: "已经太晚了…"}, nil
				}
			})
			al, msgBus := newConversationTestLoop(t, provider)
			al.channelManager = &preambleChannelManager{send: func(_ context.Context, msg bus.OutboundMessage) error {
				deliveries <- msg
				return nil
			}}
			go func() {
				defer close(done)
				al.runTurnWithSteering(t.Context(), preambleTestMessage("direct"))
			}()
			require.Equal(t, "最终回答", receivePreambleTest(t, msgBus.OutboundChan()).Content)
			receivePreambleTest(t, ackFinished)
			receivePreambleTest(t, done)
			require.Empty(t, deliveries)
		})
	}
}

func TestPreambleDeliveryAndStreamUseSameOutputBoundary(t *testing.T) {
	for _, scenario := range []string{"stream first", "send already started"} {
		t.Run(scenario, func(t *testing.T) {
			start, allowModel := make(chan struct{}), make(chan struct{})
			deliveryStarted, releaseSend := make(chan struct{}), make(chan struct{})
			provider := classificationProvider(func(ctx context.Context, _ []providers.Message, _ []providers.ToolDefinition) (*providers.LLMResponse, error) {
				close(start)
				select {
				case <-allowModel:
					return &providers.LLMResponse{Content: "我来看看"}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
			al, _ := newConversationTestLoop(t, provider)
			al.channelManager = &preambleChannelManager{send: func(ctx context.Context, _ bus.OutboundMessage) error {
				close(deliveryStarted)
				select {
				case <-releaseSend:
					return errors.New("send failed")
				case <-ctx.Done():
					return ctx.Err()
				}
			}}
			agent := al.GetRegistry().GetDefaultAgent()
			ctx := al.startPreamble(t.Context(), agent, processOptions{preambleText: "测试"})
			supplyPreambleHistory(ctx, DispatchRequest{}, nil)
			state := ctx.Value(turnPreambleKey{}).(*turnPreamble)
			receivePreambleTest(t, start)
			if scenario == "send already started" {
				close(allowModel)
				receivePreambleTest(t, deliveryStarted)
			}
			streamer := &recordingStreamer{}
			p := &streamingChunkPublisher{streamer: streamer}
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				p.Update(ctx, "正式内容")
			}()
			if scenario == "send already started" {
				select {
				case <-finished:
					t.Fatal("stream sent before the in-flight preamble finished")
				case <-time.After(20 * time.Millisecond):
				}
				close(releaseSend)
			} else {
				receivePreambleTest(t, finished)
				close(allowModel)
			}
			receivePreambleTest(t, finished)
			receivePreambleTest(t, state.done)
			require.True(t, p.Published())
			if scenario == "stream first" {
				select {
				case <-deliveryStarted:
					t.Fatal("late preamble sent after streaming")
				default:
				}
			}
		})
	}
}
