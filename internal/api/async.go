package api

import (
	"context"
	"net/http"
	"time"
)

// Default cadences for the background black-start watch.
const (
	// watchFirstTick is how long the watch waits before its first pass.
	watchFirstTick = 30 * time.Millisecond
	// watchBudget is how long a watch may live before it gives itself up.
	watchBudget = 5 * time.Second
)

// watchBlackStart starts a background watch over the black start that has just been
// initiated. The watch enforces the 15-minute forming deadline without the caller having
// to poll.
//
// The watch outlives the request that started it: the response goes out as soon as the
// black start has been initiated, while the watch keeps running. It is therefore given a
// context of its own, rooted at the process and carrying its own budget, and the request
// is deliberately **not** used for that context - a context taken from the request is
// cancelled the moment the response is written, before the watch has done anything at
// all, and the watch would end where it began.
func (h *Handler) watchBlackStart(_ *http.Request) {
	ctx, cancel := context.WithTimeout(context.Background(), watchBudget)
	go func() {
		defer cancel()
		h.superviseBlackStart(ctx)
	}()
}

// superviseBlackStart runs one supervision pass, and records on the dispatch-report
// ledger which of the two things happened first: the pass, or the watch being called off.
// Recording both outcomes is what lets an operator tell a watch that ran from a watch
// that never got the chance.
func (h *Handler) superviseBlackStart(ctx context.Context) {
	t := time.NewTicker(watchFirstTick)
	defer t.Stop()

	select {
	case <-ctx.Done():
		h.duty.NoteWatch(context.WithoutCancel(ctx), "blackstart_watch_stopped",
			"黑启动监视在首次巡检前被取消: "+ctx.Err().Error(), time.Now())
		return
	case <-t.C:
		h.duty.NoteWatch(ctx, "blackstart_watch_tick", "黑启动监视首次巡检", time.Now())
	}
	_ = h.duty.CheckBlackStartTimeout(ctx, time.Now())
}
