package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/providers"
	"github.com/sipeed/picoclaw/pkg/todo"
)

func TestTodoAcrossEntrances(t *testing.T) {
	al, p := memoryTestAgent(t)
	ctx := t.Context()
	db := al.GetRegistry().GetDefaultAgent().todos
	p.call("todo_write", map[string]any{"action": "create", "title": "交报告", "due": "2099-05-01", "remind": "2099-04-30 09:00"})
	reply, e := al.ProcessLocalCLI(ctx, "加入待办，2099-05-01 交报告，提前一天早上九点提醒我", "cli:todo")
	require.NoError(t, e)
	require.Contains(t, reply, "已添加")
	p.call("todo_search", map[string]any{"query": "交报告"})
	p.answer("还有交报告。")
	ask := "我有哪些待办？"
	require.Contains(t, memoryWriteIM(t, al, "weixin", "w", "direct", ask, ask), "交报告")
	p.call("todo_search", map[string]any{"query": "交报告"})
	p.call("todo_write", map[string]any{"action": "complete", "id": 1})
	text := "把待办 #1 交报告标记为完成"
	require.Contains(t, memoryWriteIM(t, al, "feishu", "f", "direct", text, text), "已完成")
	out, e := db.Search(ctx, todo.Filter{Status: "completed"})
	require.NoError(t, e)
	require.Len(t, out, 1)
	_, e = al.ProcessLocalCLI(ctx, "/new", "cli:todo")
	require.NoError(t, e)
	out, e = db.Search(ctx, todo.Filter{Status: "completed"})
	require.NoError(t, e)
	require.Len(t, out, 1)
	p.call("todo_write", map[string]any{"action": "create", "title": "拿快递", "remind": "2099-02-03 09:00"})
	text = "2099-02-03 早上九点提醒我拿快递"
	require.Contains(t, memoryWriteIM(t, al, "weixin", "w", "direct", text, text), "已添加")
	out, e = db.Search(ctx, todo.Filter{})
	require.NoError(t, e)
	require.Len(t, out, 1)
	require.True(t, out[0].ReminderOnly)
	require.Empty(t, p.steps)
}
func TestTodoConfirmationIsolation(t *testing.T) {
	al, p := memoryTestAgent(t)
	db := al.GetRegistry().GetDefaultAgent().todos
	cli := func(text string) string {
		reply, e := al.ProcessLocalCLI(t.Context(), text, "cli:todo")
		require.NoError(t, e)
		return reply
	}
	propose := func() {
		p.call("todo_write", map[string]any{"action": "propose", "title": "买车险"})
		require.Contains(t, cli("这周得买车险"), "确认")
	}
	propose()
	list, e := db.Search(t.Context(), todo.Filter{})
	require.NoError(t, e)
	require.Empty(t, list)
	p.answer("没有候选")
	require.Equal(t, "没有候选", memoryWriteIM(t, al, "weixin", "w", "direct", "确认", "确认"))
	cli("/clear")
	p.answer("未处理")
	require.Equal(t, "未处理", cli("确认"))
	propose()
	require.Contains(t, cli("确认"), "已添加")
	p.call("todo_write", map[string]any{"action": "delete", "id": 1})
	require.Contains(t, cli("不要删除待办 #1"), "未修改")
	list, e = db.Search(t.Context(), todo.Filter{})
	require.NoError(t, e)
	require.Len(t, list, 1)
	p.steps = append(p.steps, func(_ []providers.Message, defs []providers.ToolDefinition) *providers.LLMResponse {
		for _, name := range []string{"todo_search", "todo_write", "briefing"} {
			require.False(t, memoryToolDefined(defs, name))
		}
		return &providers.LLMResponse{Content: "无权访问"}
	})
	require.Equal(t, "无权访问", memoryWriteIM(t, al, "feishu", "group", "group", "列出待办", ""))
}
func TestTodoAmbiguityAndVersion(t *testing.T) {
	al, p := memoryTestAgent(t)
	s := al.GetRegistry().GetDefaultAgent().todos
	for _, name := range []string{"拿快递A", "拿快递B"} {
		_, err := s.Create(t.Context(), todo.Item{Title: name, Priority: 2, Zone: "UTC"}, "", time.Now())
		require.NoError(t, err)
	}
	p.call("todo_search", map[string]any{"query": "快递"})
	p.call("todo_write", map[string]any{"id": 1, "action": "delete"})
	reply, e := al.ProcessLocalCLI(t.Context(), "删除拿快递的待办", "cli:todo")
	require.NoError(t, e)
	require.Contains(t, reply, "哪一项")
	items, e := s.Search(t.Context(), todo.Filter{})
	require.NoError(t, e)
	require.Len(t, items, 2)
	_, e = s.Change(t.Context(), items[1], "complete", time.Now())
	require.NoError(t, e)
	reply, e = al.ProcessLocalCLI(t.Context(), "第二个", "cli:todo")
	require.NoError(t, e)
	require.Contains(t, reply, "未完成")
	items, e = s.Search(t.Context(), todo.Filter{Status: "all"})
	require.NoError(t, e)
	require.Len(t, items, 2)
}
func TestBriefingVoiceAndPreview(t *testing.T) {
	al, p := memoryTestAgent(t)
	s := al.GetRegistry().GetDefaultAgent().todos
	p.call("briefing", map[string]any{"action": "update", "time": "08:00", "frequency": "weekdays", "news_limit": 0})
	transcript := "晨报改到工作日早上八点，新闻改为0条"
	msg := bus.InboundMessage{Context: bus.InboundContext{Channel: "weixin", ChatID: "w", ChatType: "direct"}, Content: "[voice: " + transcript + "]", PrivateChat: &bus.PrivateChat{DirectVoice: true, Transcript: transcript}}
	reply, e := al.processMessage(context.Background(), testInboundMessage(msg))
	require.NoError(t, e)
	require.Contains(t, reply, "08:00")
	cfg, e := s.Settings(t.Context())
	require.NoError(t, e)
	require.Equal(t, "weekdays", cfg.Frequency)
	p.call("briefing", map[string]any{"action": "preview"})
	reply, e = al.ProcessLocalCLI(t.Context(), "给我预览晨报", "cli:todo")
	require.NoError(t, e)
	require.True(t, strings.Contains(reply, "早上好"), reply)
	p.call("briefing", map[string]any{"action": "pause"})
	reply, e = al.ProcessLocalCLI(t.Context(), "暂停晨报", "cli:todo")
	require.NoError(t, e)
	require.Contains(t, reply, "已暂停")
	p.call("briefing", map[string]any{"action": "resume"})
	reply, e = al.ProcessLocalCLI(t.Context(), "恢复晨报", "cli:todo")
	require.NoError(t, e)
	require.Contains(t, reply, "已开启")
}

func TestPrivateNotificationAddressAndSettings(t *testing.T) {
	al, _ := memoryTestAgent(t)
	cfg := al.GetConfig()
	require.NoError(t, json.Unmarshal([]byte(`{
 "channel_list":{"work":{"type":"feishu","enabled":true,"settings":{"app_id":"test"}}},
 "proactive":{"targets":[{"channel":"work","sender_id":"alice"}]}}`), cfg))
	targets := destinations(cfg)
	require.Len(t, targets, 1)
	var key string
	for k := range targets {
		key = k
	}
	a := al.GetRegistry().GetDefaultAgent()
	msg := bus.InboundMessage{Context: bus.InboundContext{Channel: "work", ChatType: "group", ChatID: "group"}, PrivateChat: &bus.PrivateChat{}, Sender: bus.SenderInfo{Platform: "feishu", PlatformID: "alice"}}
	al.observeTodoRoute(t.Context(), a, msg)
	_, e := a.todos.Address(t.Context(), key)
	require.Error(t, e)
	msg.Context.ChatType = "direct"
	msg.Context.ChatID = "private"
	msg.Sender.PlatformID = "another"
	al.observeTodoRoute(t.Context(), a, msg)
	_, e = a.todos.Address(t.Context(), key)
	require.Error(t, e)
	msg.Sender.PlatformID = "alice"
	al.observeTodoRoute(t.Context(), a, msg)
	address, e := a.todos.Address(t.Context(), key)
	require.NoError(t, e)
	require.Equal(t, "private", address)
}
func TestTodoGroundingAndDates(t *testing.T) {
	require.True(t, clockMatches("明天下午三点半提醒我", "15:30"))
	require.False(t, clockMatches("明早七点三十分提醒我", "07:00"))
	require.False(t, frequencyMatches("工作日发晨报", "daily"))
	require.Equal(t, "change", personalIntent("取消之前提醒我拿快递的待办"))
	al, p := memoryTestAgent(t)
	p.call("todo_write", map[string]any{"action": "create", "title": "拿快递", "remind": "2099-02-03 05:00"})
	answer, e := al.ProcessLocalCLI(t.Context(), "2099-02-03 上午九点提醒我拿快递", "cli:x")
	require.NoError(t, e)
	require.Contains(t, answer, "确认")
	items, e := al.GetRegistry().GetDefaultAgent().todos.Search(t.Context(), todo.Filter{})
	require.NoError(t, e)
	require.Empty(t, items)
	p.answer("成功了")
	reply, e := al.ProcessLocalCLI(t.Context(), "添加待办，买咖啡豆", "cli:x")
	require.NoError(t, e)
	require.NotContains(t, reply, "成功")
}

type notificationChannel struct {
	fakeChannel
	sent chan bus.OutboundMessage
}

func (c *notificationChannel) Send(ctx context.Context, msg bus.OutboundMessage) ([]string, error) {
	select {
	case c.sent <- msg:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func TestProactiveGatewayDispatch(t *testing.T) {
	al, _ := memoryTestAgent(t)
	a := al.GetRegistry().GetDefaultAgent()
	ctx := t.Context()
	cfg := al.GetConfig()
	require.NoError(t, json.Unmarshal([]byte(`{
 "channel_list":{"work":{"type":"feishu","enabled":true,"settings":{"app_id":"app"}},"phone":{"type":"weixin","enabled":true,"settings":{"account_id":"bot","token":"test-token"}}},
 "proactive":{"targets":[{"channel":"work","sender_id":"alice"},{"channel":"phone","sender_id":"alice"}]}}`), cfg))
	require.Len(t, destinations(cfg), 2)
	cm, e := channels.NewManager(&config.Config{}, bus.NewMessageBus(), nil)
	require.NoError(t, e)
	ch := &notificationChannel{sent: make(chan bus.OutboundMessage, 4)}
	for name, platform := range map[string]string{"phone": "weixin", "work": "feishu"} {
		cm.RegisterChannel(name, ch)
		al.observeTodoRoute(ctx, a, bus.InboundMessage{Context: bus.InboundContext{Channel: name, ChatType: "direct", ChatID: name + "-chat"}, PrivateChat: &bus.PrivateChat{}, Sender: bus.SenderInfo{Platform: platform, PlatformID: "alice"}})
	}
	require.NoError(t, cm.StartAll(ctx))
	defer cm.StopAll(context.Background())
	b, e := a.todos.Settings(ctx)
	require.NoError(t, e)
	b.Enabled = false
	require.NoError(t, a.todos.UpdateSettings(ctx, b))
	_, e = a.todos.Create(ctx, todo.Item{Title: "拿快递", Zone: "UTC", Priority: 2, ReminderOnly: true, Remind: time.Now().Add(-time.Minute).Unix()}, "", time.Now())
	require.NoError(t, e)
	stop := al.StartProactive(cm)
	defer stop()
	var chats []string
	for range 2 {
		select {
		case msg := <-ch.sent:
			require.Contains(t, msg.Content, "拿快递")
			require.True(t, channels.IsProactive(msg))
			chats = append(chats, msg.ChatID)
		case <-time.After(3 * time.Second):
			t.Fatal("notification not delivered")
		}
	}
	require.ElementsMatch(t, []string{"phone-chat", "work-chat"}, chats)
	require.Eventually(t, func() bool {
		items, err := a.todos.Search(ctx, todo.Filter{Status: "archived"})
		return err == nil && len(items) == 1
	}, time.Second, 10*time.Millisecond)
}
