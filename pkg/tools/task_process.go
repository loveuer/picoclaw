package tools

import "context"

type taskProcessKey struct{}

type taskExecContext struct {
	directory    string
	beginProcess func() func(error)
}

// WithTaskExecContext associates exec with the runtime-allocated task directory.
func WithTaskExecContext(ctx context.Context, directory string, begin func() func(error)) context.Context {
	return context.WithValue(ctx, taskProcessKey{}, taskExecContext{directory: directory, beginProcess: begin})
}

func trackTaskProcess(ctx context.Context) func(error) {
	if task, _ := ctx.Value(taskProcessKey{}).(taskExecContext); task.beginProcess != nil {
		return task.beginProcess()
	}
	return func(error) {}
}
