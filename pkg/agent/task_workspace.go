package agent

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sipeed/picoclaw/pkg/logger"
)

const taskRetention = 7 * 24 * time.Hour
const retainedTaskPrefix = ".picoclaw-retained-"

var taskDirectoryName = regexp.MustCompile(`^task-[A-Z2-7]{26}$`)

type taskWorkspace struct {
	root *os.Root
	id   string
	path string
	info os.FileInfo

	mu        sync.Mutex
	processes int
	ended     bool
	keep      bool
}

func openTaskRoot(workspace string, create bool) (*os.Root, error) {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if create {
		if err := root.Mkdir("tmp", 0o700); err != nil && !os.IsExist(err) {
			return nil, err
		}
	}
	info, err := root.Lstat("tmp")
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace tmp must be a real directory")
	}
	tmp, err := root.OpenRoot("tmp")
	if err != nil {
		return nil, err
	}
	opened, err := tmp.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		tmp.Close()
		return nil, fmt.Errorf("workspace tmp changed while opening")
	}
	return tmp, nil
}

func newTaskWorkspace(workspace string) (*taskWorkspace, error) {
	path, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	root, err := openTaskRoot(path, true)
	if err != nil {
		return nil, err
	}
	id := "task-" + rand.Text()
	if err := root.Mkdir(id, 0o700); err != nil {
		root.Close()
		return nil, err
	}
	info, err := root.Lstat(id)
	if err != nil || !info.IsDir() {
		root.Close()
		return nil, fmt.Errorf("cannot verify newly allocated task directory: %s", id)
	}
	return &taskWorkspace{root: root, id: id, path: filepath.Join(path, "tmp", id), info: info}, nil
}

// beginProcess holds the directory until a tracked background exec finishes.
func (task *taskWorkspace) beginProcess() func(error) {
	task.mu.Lock()
	defer task.mu.Unlock()
	if task.ended {
		return func(error) {}
	}
	task.processes++
	return func(err error) {
		task.mu.Lock()
		defer task.mu.Unlock()
		task.processes--
		task.keep = task.keep || err != nil
		task.finishIfReady()
	}
}

func (task *taskWorkspace) finish(keep bool) {
	task.mu.Lock()
	defer task.mu.Unlock()
	task.ended = true
	task.keep = task.keep || keep
	task.finishIfReady()
}

func (task *taskWorkspace) finishIfReady() {
	if !task.ended || task.processes != 0 {
		return
	}
	defer task.root.Close()
	info, err := task.root.Lstat(task.id)
	if os.IsNotExist(err) {
		return
	}
	if err != nil || !os.SameFile(task.info, info) {
		logTaskWorkspaceError(task.path, errors.New("task directory has changed"))
		return
	}
	if !task.keep {
		if err := task.root.RemoveAll(task.id); err == nil {
			return
		} else {
			logTaskWorkspaceError(task.path, err)
		}
	}
	// An external marker is created only after the turn and its processes end.
	marker, err := task.root.OpenFile(retainedTaskPrefix+task.id, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		err = marker.Close()
	}
	if err != nil {
		logTaskWorkspaceError(task.path, err)
	}
}

func sweepTaskWorkspace(workspace string, now time.Time) error {
	root, err := openTaskRoot(workspace, false)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	var sweepErr error
	for _, entry := range entries {
		id, ok := strings.CutPrefix(entry.Name(), retainedTaskPrefix)
		if !ok || !taskDirectoryName.MatchString(id) {
			continue
		}
		marker, err := root.Lstat(entry.Name())
		if err != nil || !marker.Mode().IsRegular() || marker.ModTime().Add(taskRetention).After(now) {
			continue
		}
		info, err := root.Lstat(id)
		switch {
		case err == nil && info.IsDir():
			if err := root.RemoveAll(id); err != nil {
				sweepErr = errors.Join(sweepErr, err)
				continue
			}
		case !os.IsNotExist(err):
			continue
		}
		if err := root.Remove(entry.Name()); err != nil && !os.IsNotExist(err) {
			sweepErr = errors.Join(sweepErr, err)
		}
	}
	return sweepErr
}

func logTaskWorkspaceError(path string, err error) {
	logger.WarnCF("agent", "Task workspace operation failed", map[string]any{"path": path, "error": err.Error()})
}

func (al *AgentLoop) runTaskWorkspaceMaintenance(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		registry := al.GetRegistry()
		seen := make(map[string]bool)
		for _, id := range registry.ListAgentIDs() {
			if ctx.Err() != nil {
				return
			}
			if agent, ok := registry.GetAgent(id); ok && agent.Workspace != "" && !seen[agent.Workspace] {
				seen[agent.Workspace] = true
				if err := sweepTaskWorkspace(agent.Workspace, time.Now()); err != nil {
					logTaskWorkspaceError(agent.Workspace, err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
