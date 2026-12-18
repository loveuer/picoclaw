package agent

import (
	"archive/zip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/providers"
)

func TestTaskWorkspaceRetentionAndConcurrentIsolation(t *testing.T) {
	ws := t.TempDir()
	first, err := newTaskWorkspace(ws)
	require.NoError(t, err)
	second, err := newTaskWorkspace(ws)
	require.NoError(t, err)
	require.NotEqual(t, first.path, second.path)
	for _, task := range []*taskWorkspace{first, second} {
		require.NoError(t, os.WriteFile(filepath.Join(task.path, "same.py"), []byte(task.id), 0o600))
	}
	require.NoError(t, os.Symlink(second.path, filepath.Join(first.path, "linked-task")))

	finishProcess := second.beginProcess()
	second.finish(false)
	first.finish(false)
	require.NoDirExists(t, first.path)
	content, err := os.ReadFile(filepath.Join(second.path, "same.py"))
	require.NoError(t, err)
	require.Equal(t, second.id, string(content))
	require.NoError(t, sweepTaskWorkspace(ws, time.Now().Add(2*taskRetention)))
	require.DirExists(t, second.path)

	finishProcess(errors.New("background command failed"))
	marker := filepath.Join(ws, "tmp", retainedTaskPrefix+second.id)
	info, err := os.Stat(marker)
	require.NoError(t, err)
	require.NoError(t, sweepTaskWorkspace(ws, info.ModTime().Add(taskRetention-time.Second)))
	require.DirExists(t, second.path)

	unowned := filepath.Join(ws, "tmp", "manual-notes")
	require.NoError(t, os.Mkdir(unowned, 0o700))
	linked := filepath.Join(ws, "tmp", "task-AAAAAAAAAAAAAAAAAAAAAAAAAA")
	require.NoError(t, os.Symlink(unowned, linked))
	require.NoError(t, os.WriteFile(filepath.Join(ws, "tmp", retainedTaskPrefix+filepath.Base(linked)), nil, 0o600))
	require.NoError(t, sweepTaskWorkspace(ws, info.ModTime().Add(taskRetention+time.Second)))
	require.NoDirExists(t, second.path)
	require.NoFileExists(t, marker)
	require.DirExists(t, unowned)
	link, err := os.Lstat(linked)
	require.NoError(t, err)
	require.Equal(t, os.ModeSymlink, link.Mode().Type())
}

func TestTaskWorkspaceRejectsSymlinkRoot(t *testing.T) {
	ws, other := t.TempDir(), t.TempDir()
	require.NoError(t, os.Symlink(other, filepath.Join(ws, "tmp")))
	_, err := newTaskWorkspace(ws)
	require.Error(t, err)
	require.Error(t, sweepTaskWorkspace(ws, time.Now()))
	items, err := os.ReadDir(other)
	require.NoError(t, err)
	require.Empty(t, items)
}

func taskWorkspaceFromPrompt(t *testing.T, messages []providers.Message) string {
	t.Helper()
	_, rest, found := strings.Cut(messages[0].Content, "This turn's temporary directory is ")
	require.True(t, found, messages[0].Content)
	path, _, found := strings.Cut(rest, `". Put all temporary scripts`)
	require.True(t, found)
	value, err := strconv.Unquote(path + `"`)
	require.NoError(t, err)
	return value
}

func taskToolCall(id, name string, args map[string]any) *providers.LLMResponse {
	return &providers.LLMResponse{ToolCalls: []providers.ToolCall{
		{ID: id, Type: "function", Name: name, Arguments: args},
	}}
}

func TestTaskWorkspaceAgentLifecycle(t *testing.T) {
	for _, mode := range []string{"office", "failure", "cancel", "recovered", "background"} {
		t.Run(mode, func(t *testing.T) {
			workspace := t.TempDir()
			if mode == "office" {
				installed := os.Getenv("PICOCLAW_OFFICE_TEST_WORKSPACE")
				if installed == "" {
					t.Skip("set PICOCLAW_OFFICE_TEST_WORKSPACE to run with Docker")
				}
				require.NoError(t, os.CopyFS(filepath.Join(workspace, "tools", "office"),
					os.DirFS(filepath.Join(installed, "tools", "office"))))
			}
			output := filepath.Join(workspace, "deliverables", "report.xlsx")
			release := filepath.Join(workspace, "deliverables", "release")
			if mode == "background" {
				t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
			}
			require.NoError(t, os.Mkdir(filepath.Dir(output), 0o700))
			cfg := config.DefaultConfig()
			cfg.Agents.Defaults.Workspace = workspace
			cfg.Agents.Defaults.RestrictToWorkspace = true
			cfg.Agents.Defaults.ModelName = "test-model"
			cfg.Agents.Defaults.MaxToolIterations = 8
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var taskDir, script string
			calls := 0
			provider := classificationProvider(func(_ context.Context, messages []providers.Message, _ []providers.ToolDefinition) (*providers.LLMResponse, error) {
				calls++
				switch calls {
				case 1:
					taskDir = taskWorkspaceFromPrompt(t, messages)
					require.Equal(t, filepath.Join(workspace, "tmp"), filepath.Dir(taskDir))
					script = filepath.Join(taskDir, "create_excel.py")
					return taskToolCall("write", "write_file", map[string]any{
						"path":    script,
						"content": "import sys\nfrom openpyxl import Workbook\nw = Workbook()\nw.active['A1'] = '办公验收'\nw.save(sys.argv[1])\nprint('saved workbook')\n",
					}), nil
				case 2:
					require.FileExists(t, script)
					if mode == "cancel" {
						cancel()
						return nil, context.Canceled
					}
					command := "false"
					if mode == "office" {
						command = "bash " + strconv.Quote(filepath.Join(workspace, "tools", "office", "office.sh")) +
							" run -- python " + strconv.Quote(script) + " " + strconv.Quote(output)
					}
					args := map[string]any{"action": "run", "cwd": taskDir, "command": command}
					if mode == "background" {
						args["background"] = "true"
						args["command"] = "for i in 1 2 3 4 5 6 7 8 9 10; do [ ! -f " + strconv.Quote(release) + " ] || exit 0; sleep 0.2; done; exit 1"
					}
					return taskToolCall("exec", "exec", args), nil
				case 3:
					if mode == "office" {
						require.Contains(t, messages[len(messages)-1].Content, "saved workbook")
						require.FileExists(t, output)
					} else if mode == "background" {
						require.Contains(t, messages[len(messages)-1].Content, "running")
					} else {
						require.Contains(t, messages[len(messages)-1].Content, "exited with code")
						if mode == "recovered" {
							return taskToolCall("retry", "exec", map[string]any{"action": "run", "cwd": taskDir, "command": "true"}), nil
						}
					}
				}
				return &providers.LLMResponse{Content: "completed"}, nil
			})
			loop := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
			t.Cleanup(loop.Close)
			_, err := loop.ProcessDirect(ctx, "Create an Excel workbook at "+output, "office-task")
			if mode != "cancel" {
				require.NoError(t, err)
			}
			require.NotEmpty(t, script)
			require.NoFileExists(t, filepath.Join(workspace, "create_excel.py"))
			switch mode {
			case "office":
				workbook, err := zip.OpenReader(output)
				require.NoError(t, err)
				defer workbook.Close()
				var sheetFound bool
				for _, file := range workbook.File {
					sheetFound = sheetFound || file.Name == "xl/worksheets/sheet1.xml"
				}
				require.True(t, sheetFound)
				require.NoDirExists(t, taskDir)
			case "background":
				require.FileExists(t, script)
				require.NoError(t, os.WriteFile(release, nil, 0o600))
				require.Eventually(t, func() bool {
					_, err := os.Stat(taskDir)
					return os.IsNotExist(err)
				}, 3*time.Second, 30*time.Millisecond)
			case "recovered":
				require.NoDirExists(t, taskDir)
			default:
				require.FileExists(t, script)
				require.FileExists(t, filepath.Join(workspace, "tmp", retainedTaskPrefix+filepath.Base(taskDir)))
			}
		})
	}
}
