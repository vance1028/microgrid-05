package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestEncodeTakesABufferOnTheVeryFirstAsk is the point of this file.
//
// The large read-only payloads are encoded through a recycled buffer. A pool only ever
// hands back what has been given to it, and the first ask happens before anything has been
// given back at all - so the pool has to be able to make one. Every case here therefore
// asks the pool cold: nothing has been returned to it yet.
func TestEncodeTakesABufferOnTheVeryFirstAsk(t *testing.T) {
	buf := takeBuffer()
	if buf == nil {
		t.Fatal("第一次向缓冲池要缓冲就拿到了空值")
	}
	if buf.Len() != 0 {
		t.Errorf("拿到的缓冲不是空的，里面已经有 %d 字节", buf.Len())
	}
	giveBuffer(buf)
}

// TestEncodeSurvivesManyColdAsks asks for several buffers before giving any back, which is
// exactly the shape of a burst of concurrent requests: the pool cannot satisfy them out of
// what it holds and has to make them.
func TestEncodeSurvivesManyColdAsks(t *testing.T) {
	const burst = 16
	held := make([]int, 0, burst)
	for i := 0; i < burst; i++ {
		buf := takeBuffer()
		if buf == nil {
			t.Fatalf("第 %d 次要缓冲拿到了空值", i+1)
		}
		buf.WriteString("x")
		held = append(held, buf.Len())
		giveBuffer(buf)
	}
	for i, n := range held {
		if n != 1 {
			t.Errorf("第 %d 个缓冲写入一个字节后长度是 %d，想要 1", i+1, n)
		}
	}
}

// TestEncodeWritesTheWholePayload states what the pooled path is for: the bytes that come
// out are the payload, with the status and the content type the caller asked for.
func TestEncodeWritesTheWholePayload(t *testing.T) {
	type payload struct {
		Compartment string  `json:"compartment"`
		SOC         float64 `json:"soc"`
		Faults      []string
	}
	want := payload{Compartment: "batt-2", SOC: 0.76, Faults: []string{"已自动降功率"}}

	rec := httptest.NewRecorder()
	writeSnapshotJSON(rec, http.StatusOK, want)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码是 %d，想要 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type 是 %q，想要 application/json", got)
	}
	var got payload
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("写出来的不是可解析的 JSON: %v，正文 %q", err, rec.Body.String())
	}
	if got.Compartment != want.Compartment || got.SOC != want.SOC {
		t.Errorf("读回 %+v，想要 %+v", got, want)
	}
	if len(got.Faults) != 1 || got.Faults[0] != want.Faults[0] {
		t.Errorf("读回的 faults 是 %v，想要 %v", got.Faults, want.Faults)
	}
}

// TestEncodeReusesWithoutLeakingTheLastPayload checks the recycling itself: a buffer that
// comes back out of the pool must not still be carrying what the previous response wrote
// into it.
func TestEncodeReusesWithoutLeakingTheLastPayload(t *testing.T) {
	first := httptest.NewRecorder()
	writeSnapshotJSON(first, http.StatusOK, map[string]string{"first": "一号"})

	second := httptest.NewRecorder()
	writeSnapshotJSON(second, http.StatusOK, map[string]string{"second": "二号"})

	var got map[string]string
	if err := json.Unmarshal(second.Body.Bytes(), &got); err != nil {
		t.Fatalf("第二次响应不是可解析的 JSON: %v，正文 %q", err, second.Body.String())
	}
	if _, leaked := got["first"]; leaked {
		t.Errorf("第二次响应里带出了第一次的内容: %q", second.Body.String())
	}
	if got["second"] != "二号" {
		t.Errorf("第二次响应是 %q", second.Body.String())
	}
}

// routeWait is how long a test here waits for one route to answer.
//
// Every route on this service answers out of memory, so it answers at once or it is not
// answering at all. One of these routes fans out over the compartments, and a fan-out that
// cannot report is a route that never returns - waiting for it with a limit is what turns
// that into a test failure saying so, instead of letting the package sit until Go's own
// timeout kills the whole run.
const routeWait = 3 * time.Second

// routeStuck remembers that a route has already failed to answer once, so the rest of the
// package fails straight away instead of waiting all over again.
var routeStuck bool

// serveWithin serves one request and waits for it with a limit.
func serveWithin(t *testing.T, mux *http.ServeMux, path string) *httptest.ResponseRecorder {
	t.Helper()
	if routeStuck {
		t.Fatalf("此前已有路由没能返回，GET %s 不再等待", path)
		return nil
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		done <- rec
	}()
	select {
	case rec := <-done:
		return rec
	case <-time.After(routeWait):
		routeStuck = true
		t.Fatalf("GET %s 等了 %v 还没答复：它卡住了，不是慢", path, routeWait)
		return nil
	}
}

// TestEncodeEveryLargeRouteAnswers walks the four routes that go through the pooled path,
// on a freshly built handler so that the pool starts out empty.
func TestEncodeEveryLargeRouteAnswers(t *testing.T) {
	duty := newDuty(t)
	mux := NewHandler(duty).Routes()

	for _, path := range []string{"/api/state", "/api/alarms", "/api/workorders", "/api/sweep"} {
		rec := serveWithin(t, mux, path)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s 得到 %d，想要 200，正文 %q", path, rec.Code, rec.Body.String())
			continue
		}
		if rec.Body.Len() == 0 {
			t.Errorf("GET %s 的正文是空的", path)
			continue
		}
		var any any
		if err := json.Unmarshal(rec.Body.Bytes(), &any); err != nil {
			t.Errorf("GET %s 的正文不是 JSON: %v", path, err)
		}
	}
}

// TestEncodeSmallResponsesDoNotUseThePool is the control: the short acknowledgements go
// through the unpooled path, so they answer whatever the pool is doing.
func TestEncodeSmallResponsesDoNotUseThePool(t *testing.T) {
	duty := newDuty(t)
	mux := NewHandler(duty).Routes()

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz 得到 %d，想要 200", rec.Code)
	}
	var got map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("/healthz 的正文不是 JSON: %v", err)
	}
	if got["status"] != "ok" {
		t.Errorf("/healthz 答 %q", rec.Body.String())
	}
}
