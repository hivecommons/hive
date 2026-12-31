package dashboard

import (
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/hivecommons/hive/pkg/dashboard/webstatic"
)

// gzipJSON compresses one read endpoint's JSON answer for a client that
// accepts gzip. The fleet's edges do not compress (webstatic/static_index.go),
// so a large answer crossed the wire at full size: the board poll alone was
// 1.3 MB every two seconds on a busy hive, on the connection every dialog
// waits on. It is applied per route, to answers that are large and repeated,
// and never to a stream.
func gzipJSON(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
		if r.Method == http.MethodHead || !webstatic.AcceptsGzip(r.Header.Get("Accept-Encoding")) {
			next(w, r)
			return
		}
		gw := &gzipJSONWriter{ResponseWriter: w}
		defer gw.close()
		next(gw, r)
	}
}

// BestSpeed: the same board is compressed for every poll, and JSON this
// repetitive already shrinks about tenfold at the lowest level.
var gzipJSONWriters = sync.Pool{New: func() any {
	zw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	return zw
}}

type gzipJSONWriter struct {
	http.ResponseWriter
	zw     *gzip.Writer
	headed bool
}

func (w *gzipJSONWriter) WriteHeader(status int) {
	if w.headed {
		return
	}
	w.headed = true
	h := w.Header()
	// Only a full JSON answer is compressed: a 304 has no body, and an error
	// is small.
	if status == http.StatusOK && h.Get("Content-Encoding") == "" && strings.HasPrefix(h.Get("Content-Type"), "application/json") {
		h.Set("Content-Encoding", "gzip")
		h.Del("Content-Length")
		w.zw = gzipJSONWriters.Get().(*gzip.Writer)
		w.zw.Reset(w.ResponseWriter)
	}
	// One validator names the plain and the compressed body, so it is weak.
	if etag := h.Get("ETag"); strings.HasPrefix(etag, `"`) {
		h.Set("ETag", "W/"+etag)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *gzipJSONWriter) Write(b []byte) (int, error) {
	if !w.headed {
		w.WriteHeader(http.StatusOK)
	}
	if w.zw != nil {
		return w.zw.Write(b)
	}
	return w.ResponseWriter.Write(b)
}

func (w *gzipJSONWriter) close() {
	if w.zw == nil {
		return
	}
	if err := w.zw.Close(); err != nil {
		logEncodeFailure("json gzip close failed", err)
	}
	w.zw.Reset(io.Discard)
	gzipJSONWriters.Put(w.zw)
	w.zw = nil
}
