package task

import (
	"context"
	"errors"
	"fmt"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// RetryStage names a step of Retry.
type RetryStage string

// Stages of Retry, in order.
const (
	StageSync   RetryStage = "sync"
	StageVerify RetryStage = "verify"
	StageSubmit RetryStage = "submit"
)

// ErrNoVerify means a Retry call has no verify step to run.
var ErrNoVerify = errors.New("retry needs a verify function")

// RetryInput selects the task, and supplies the verify step that this package cannot run itself.
type RetryInput struct {
	// Verify runs the same check as collab verify and reports whether the head is green.
	Verify func(ctx context.Context, id string) (bool, error)
	// Step is called before each stage starts; nil is allowed.
	Step func(RetryStage)
	ID   string
}

// RetryResult says where Retry stopped. Stopped is empty when the task was submitted.
type RetryResult struct {
	Stopped RetryStage
	Sync    SyncResult
	Task    registry.Task
}

// Retry runs sync, verify and submit for a task that came back, and stops at the first step that does not pass.
// It never submits a head that failed verify.
func Retry(ctx context.Context, d Deps, dir string, in RetryInput) (RetryResult, error) {
	if in.Verify == nil {
		return RetryResult{}, ErrNoVerify
	}
	id, err := Locate(ctx, d.Git, dir, in.ID)
	if err != nil {
		return RetryResult{}, err
	}
	// Before the sync, which would rebase under the session that carries the task.
	if err := d.requireHolder(id); err != nil {
		return RetryResult{}, err
	}
	step := func(s RetryStage) {
		if in.Step != nil {
			in.Step(s)
		}
	}
	step(StageSync)
	sync, err := Sync(ctx, d, dir, id)
	if err != nil {
		return RetryResult{}, err
	}
	if !sync.Rebased {
		return RetryResult{Stopped: StageSync, Sync: sync}, nil
	}
	step(StageVerify)
	green, err := in.Verify(ctx, id)
	if err != nil {
		return RetryResult{}, fmt.Errorf("verify %s: %w", id, err)
	}
	if !green {
		return RetryResult{Stopped: StageVerify, Sync: sync}, nil
	}
	step(StageSubmit)
	t, err := d.Reg.Get(id)
	if err != nil {
		return RetryResult{}, err
	}
	out, err := Submit(ctx, d, dir, SubmitInput{ID: id, Supersedes: t.Supersedes})
	if err != nil {
		return RetryResult{}, err
	}
	return RetryResult{Sync: sync, Task: out}, nil
}
