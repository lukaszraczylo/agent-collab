package cli

import (
	"context"

	"github.com/lukaszraczylo/agent-collab/internal/task"
)

func (a *app) retryCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("retry")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) > maxPositional {
		return a.usageError("retry takes at most one task id")
	}
	in := task.RetryInput{Step: func(s task.RetryStage) { a.printf(a.env.Stdout, "retry: %s\n", s) }}
	if len(pos) == 1 {
		in.ID = pos[0]
	}
	verifyCode := ExitOK
	in.Verify = func(ctx context.Context, id string) (bool, error) {
		verifyCode = a.verifyCmd(ctx, []string{id})
		return verifyCode == ExitOK, nil
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	deps := a.taskDeps(commonDir)
	deps.Caller, deps.CallerSocket = a.callerSession(commonDir), a.env.Getenv(messagingSocketEnv)
	res, err := task.Retry(ctx, deps, a.env.Dir, in)
	if err != nil {
		return a.fail(err)
	}
	switch res.Stopped {
	case task.StageSync:
		a.printConflicts(res.Sync.Conflicts)
		return ExitIncomplete
	case task.StageVerify:
		a.printf(a.env.Stdout, "retry: verify did not pass; the task is not submitted\n")
		return verifyCode
	}
	a.printf(a.env.Stdout, "%s: queued at %s\n", res.Task.ID, short(res.Task.SubmittedSHA))
	return ExitOK
}
