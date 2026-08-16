package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"microgrid-duty/internal/domain"
)

// watchWait is how long a test here waits for the background watch to record what it did.
//
// The watch waits watchFirstTick (30ms) before its first pass, so the answer is due almost
// at once. The limit is set two orders of magnitude above that so a slow machine cannot
// turn a correct watch into a failure.
const watchWait = 3 * time.Second

// reportKinds reads the dispatch-report ledger and returns the kinds it holds, in order.
func reportKinds(t *testing.T, mux *http.ServeMux) []string {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/reports", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/reports 得到 %d", rec.Code)
	}
	var reports []domain.DispatchReport
	if err := json.Unmarshal(rec.Body.Bytes(), &reports); err != nil {
		t.Fatalf("报告台账不是 JSON: %v，正文 %q", err, rec.Body.String())
	}
	out := make([]string, 0, len(reports))
	for _, r := range reports {
		out = append(out, r.Kind)
	}
	return out
}

// awaitWatch waits for the background watch to record either outcome and hands back which
// one it recorded. Recording both outcomes is what makes this a value to assert on rather
// than a silence to time out on.
func awaitWatch(t *testing.T, mux *http.ServeMux) (string, string) {
	t.Helper()
	deadline := time.Now().Add(watchWait)
	for {
		for _, kind := range reportKinds(t, mux) {
			switch kind {
			case "blackstart_watch_tick", "blackstart_watch_stopped":
				return kind, ""
			}
		}
		if time.Now().After(deadline) {
			return "", "监视在 " + watchWait.String() + " 内既没有巡检也没有报出被取消"
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// blackStarting drives a fresh service to the black-starting mode and hands back the mux.
func blackStarting(t *testing.T) *http.ServeMux {
	t.Helper()
	mux := NewHandler(newDuty(t)).Routes()

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/grid/blackout", nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/grid/blackout 得到 %d，正文 %q", rec.Code, rec.Body.String())
	}
	return mux
}

// startBlackStart calls the black-start route, which also starts the background watch.
func startBlackStart(t *testing.T, mux *http.ServeMux, requestID string) {
	t.Helper()
	rec := httptest.NewRecorder()
	body := strings.NewReader(`{"request_id":"` + requestID + `"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/grid/blackstart", body)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/grid/blackstart 得到 %d，正文 %q", rec.Code, rec.Body.String())
	}
}

// TestWatchOutlivesTheRequestThatStartedIt is the point of this file.
//
// The response to the black-start request goes out as soon as the black start has been
// initiated, while the watch over the forming deadline keeps running. So the watch has to
// still be alive after that response has been written: a watch tied to the life of the
// request would be called off before it ever did anything, and the forming deadline would
// go unwatched for the whole fifteen minutes it matters.
func TestWatchOutlivesTheRequestThatStartedIt(t *testing.T) {
	mux := blackStarting(t)
	startBlackStart(t, mux, "r-1")

	got, problem := awaitWatch(t, mux)
	if problem != "" {
		t.Fatal(problem)
	}
	if got != "blackstart_watch_tick" {
		t.Errorf("监视记下的是 %q，想要 blackstart_watch_tick——"+
			"请求返回之后监视就被叫停了，构网时限这一段时间里没有人在看", got)
	}
}

// TestWatchRunsForEveryBlackStart repeats it: each black-start request starts a watch of
// its own, and each of them has to survive its own request.
func TestWatchRunsForEveryBlackStart(t *testing.T) {
	for round := 1; round <= 4; round++ {
		mux := blackStarting(t)
		startBlackStart(t, mux, "r-"+itoaAPI(round))
		got, problem := awaitWatch(t, mux)
		if problem != "" {
			t.Errorf("第 %d 轮: %s", round, problem)
			continue
		}
		if got != "blackstart_watch_tick" {
			t.Errorf("第 %d 轮监视记下的是 %q，想要 blackstart_watch_tick", round, got)
		}
	}
}

// TestWatchNeverReportsBeingCalledOff states the same thing from the other side: the
// "called off before it ran" outcome exists so that an operator can see it, and on a sound
// service it must never be the one that gets recorded.
func TestWatchNeverReportsBeingCalledOff(t *testing.T) {
	mux := blackStarting(t)
	startBlackStart(t, mux, "r-1")

	if _, problem := awaitWatch(t, mux); problem != "" {
		t.Fatal(problem)
	}
	for _, kind := range reportKinds(t, mux) {
		if kind == "blackstart_watch_stopped" {
			t.Error("监视报出「在首次巡检前被取消」，而这次请求是正常返回的")
		}
	}
}

// TestWatchDoesNotDelayTheResponse is the control: the watch runs in the background, so
// the request must not wait for it. This holds however the watch's context is built, which
// is what makes it worth stating next to the rest.
func TestWatchDoesNotDelayTheResponse(t *testing.T) {
	mux := blackStarting(t)
	started := time.Now()
	startBlackStart(t, mux, "r-1")
	if took := time.Since(started); took > watchFirstTick {
		t.Errorf("黑启动请求用了 %v 才返回，监视本该在后台跑，不该让请求等它", took)
	}
}

// TestWatchLeavesTheGridWhereItWas is the other control: the watch supervises, it does not
// change the mode by itself while the forming deadline has not passed.
func TestWatchLeavesTheGridWhereItWas(t *testing.T) {
	mux := blackStarting(t)
	startBlackStart(t, mux, "r-1")
	if _, problem := awaitWatch(t, mux); problem != "" {
		t.Fatal(problem)
	}

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state 得到 %d", rec.Code)
	}
	var st struct {
		Grid struct {
			Mode string `json:"Mode"`
		} `json:"grid"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("状态不是 JSON: %v", err)
	}
	if st.Grid.Mode != string(domain.ModeBlackStarting) {
		t.Errorf("巡检之后模式是 %q，想要 %q", st.Grid.Mode, domain.ModeBlackStarting)
	}
}

// itoaAPI keeps the request ids readable without pulling in a formatter.
func itoaAPI(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	at := len(b)
	for n > 0 {
		at--
		b[at] = byte('0' + n%10)
		n /= 10
	}
	return string(b[at:])
}
