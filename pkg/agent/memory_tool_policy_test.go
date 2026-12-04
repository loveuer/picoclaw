package agent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/isolation"
	"github.com/sipeed/picoclaw/pkg/providers"
)

func TestPrivateChatExecUsesGatewayEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ADB test fixture is a POSIX shell script")
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl is required for the loopback check")
	}
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "adb"), []byte(
		"#!/bin/sh\n[ \"$1\" = version ] || exit 1\necho 'Android Debug Bridge test fixture'\n",
	), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("no_proxy", "127.0.0.1")
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ready" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, "gateway-ready")
	}))
	defer ready.Close()

	previous := isolation.CurrentConfig()
	isolation.Configure(&config.Config{})
	t.Cleanup(func() { isolation.Configure(&config.Config{Isolation: previous}) })

	for _, tc := range []struct {
		name, platform, chatType string
		private, allowRemote     bool
		wantExec                 bool
	}{
		{"Weixin direct", "weixin", "direct", true, true, true},
		{"Weixin remote exec disabled", "weixin", "direct", true, false, false},
		{"Weixin group", "weixin", "group", false, true, false},
		{"unmarked Weixin direct", "weixin", "direct", false, true, false},
		{"Feishu direct", "feishu", "direct", true, true, true},
		{"Feishu remote exec disabled", "feishu", "direct", true, false, false},
		{"Feishu group", "feishu", "group", false, true, false},
		{"unmarked Feishu direct", "feishu", "direct", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Agents.Defaults.Workspace = t.TempDir()
			cfg.Agents.Defaults.RestrictToWorkspace = true
			cfg.Agents.Defaults.ModelName = "test-model"
			cfg.Tools.Exec.AllowRemote = tc.allowRemote
			p := &memoryWriteProvider{t: t}
			al := NewAgentLoop(cfg, bus.NewMessageBus(), p)
			t.Cleanup(al.Close)

			commands := []struct{ command, output string }{
				{"adb version", "Android Debug Bridge test fixture"},
				{"curl -fsS " + ready.URL + "/ready", "gateway-ready"},
			}
			if !tc.wantExec {
				commands = commands[:1]
				commands[0].output = "tool unavailable under the conversation's memory isolation policy"
			}
			for _, cmd := range commands {
				p.steps = append(p.steps, func(_ []providers.Message, defs []providers.ToolDefinition) *providers.LLMResponse {
					require.Equal(t, tc.wantExec, memoryToolDefined(defs, "exec"))
					return memoryToolCall("exec", map[string]any{"action": "run", "command": cmd.command})
				}, func(msgs []providers.Message, _ []providers.ToolDefinition) *providers.LLMResponse {
					require.Equal(t, "tool", msgs[len(msgs)-1].Role)
					require.Contains(t, msgs[len(msgs)-1].Content, cmd.output)
					return &providers.LLMResponse{Content: "finished"}
				})
				msg := bus.InboundMessage{
					Context: bus.InboundContext{
						Channel: tc.platform + "-configured", ChatID: "chat", ChatType: tc.chatType,
					},
					Sender:  bus.SenderInfo{Platform: tc.platform},
					Content: cmd.command,
				}
				if tc.private {
					msg.PrivateChat = &bus.PrivateChat{Text: msg.Content}
				}
				reply, err := al.processMessage(t.Context(), testInboundMessage(msg))
				require.NoError(t, err)
				require.Equal(t, "finished", reply)
				require.Empty(t, p.steps)
			}
		})
	}
}
