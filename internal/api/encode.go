package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sync"
)

// maxPooledBuffer is the largest buffer worth keeping. A buffer that grew past this is
// dropped rather than recycled, so one huge snapshot does not pin the memory for ever.
const maxPooledBuffer = 1 << 20

// bufferPool recycles the buffers the large snapshot responses are encoded into.
//
// A pool only recycles what has been given back to it; asked for something when it holds
// nothing, it makes one - which is what New is for. A pool without New hands back a nil
// interface instead, and the very first request, before anything has ever been returned
// to the pool, is exactly the request that gets it.
var bufferPool = sync.Pool{
	New: func() any { return new(bytes.Buffer) },
}

// takeBuffer takes an empty buffer out of the pool.
func takeBuffer() *bytes.Buffer {
	buf := bufferPool.Get().(*bytes.Buffer)
	buf.Reset()
	return buf
}

// giveBuffer hands a buffer back to the pool unless it grew too large to be worth
// keeping.
func giveBuffer(buf *bytes.Buffer) {
	if buf == nil || buf.Cap() > maxPooledBuffer {
		return
	}
	bufferPool.Put(buf)
}

// writeSnapshotJSON writes one of the large read-only payloads - the whole state, the
// alarm ledger, the work-order ledger, the dispatch reports - encoding it through a
// pooled buffer so that a snapshot of the aggregate does not allocate a fresh buffer per
// request.
//
// The small responses (a status word, an accepted acknowledgement, one ticket) go through
// writeJSON and are not worth pooling.
func writeSnapshotJSON(w http.ResponseWriter, status int, v any) {
	buf := takeBuffer()
	defer giveBuffer(buf)

	enc := json.NewEncoder(buf)
	if err := enc.Encode(v); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
