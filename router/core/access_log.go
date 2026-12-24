package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

type accessLogOutput struct {
	file  *os.File // Only set for files opened by the router.
	flush func() error
}

func (out accessLogOutput) close() error {
	var err error
	if out.flush != nil {
		err = ignoreUnsupportedSync(out.flush())
	}
	if out.file != nil {
		return errors.Join(err, out.file.Close())
	}
	return err
}

// Pipes and consoles accept writes but have no fsync. All records are written at this point,
// so a logger on one of them didn't fail. An error that joins several ones is kept.
func ignoreUnsupportedSync(err error) error {
	pathErr, ok := err.(*os.PathError)
	if ok && pathErr.Op == "sync" && (pathErr.Err == syscall.EINVAL || pathErr.Err == syscall.ENOTTY || pathErr.Err == syscall.ENOTSUP) {
		return nil
	}
	return err
}

func (r *Router) shutdownAccessLogs(ctx context.Context) error {
	out := r.accessLogOutput
	if out.flush == nil {
		if r.accessLogsConfig == nil || r.accessLogsConfig.Logger == nil {
			return nil
		}
		// A caller-supplied logger owns its sink.
		out.flush = r.accessLogsConfig.Logger.Sync
	}

	// With no time left (including shutdown_delay: 0), give a fast
	// sink a chance to run before reporting the original context error.
	waitCtx := ctx
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 10*time.Millisecond)
		defer cancel()
	}

	// Sync and Close have no cancellation API. Let cleanup finish even
	// if the caller stops waiting for a blocked sink.
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		defer func() {
			if v := recover(); v != nil {
				err = fmt.Errorf("access log sink panicked: %v", v)
			}
		}()
		err = out.close()
	}()
	select {
	case <-done:
	case <-waitCtx.Done():
	}
	// Prefer a completed flush when both signals are ready.
	select {
	case <-done:
		return err
	default:
		return ctx.Err()
	}
}
