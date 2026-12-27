package objectproof

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the actual gateway client with loopback HTTP. Only GETs are
// forwarded, and the inventory alone determines the upstream version.
func TestGatewayVersionedTransfer(t *testing.T) {
	const payload = "verified-object-bytes"
	obj := Object{
		Key:       "main/wal_005/000000010000000000000003.lz4",
		VersionID: "version+/=&?%1", Size: int64(len(payload)), SHA256: digest([]byte(payload)),
		Modified: time.Unix(1700000000, 0).UTC(),
	}
	for _, name := range []string{
		"verified", "verified chunked", "wrong version", "missing version", "duplicate version", "null version",
		"different bytes", "wrong length", "short read", "short chunked", "extra chunked", "partial status",
		"content range", "content encoding", "redirect", "not found", "transport error", "downstream error",
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				q := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != "/bucket/"+obj.Key || len(q) != 1 || len(q["versionId"]) != 1 || q.Get("versionId") != obj.VersionID {
					t.Error("upstream request differs from the inventory key and exact version")
				}
				for _, header := range []string{"Authorization", "Cookie", "X-Amz-Security-Token", "X-Amz-Date", "X-Amz-Content-Sha256", "Range", "Accept-Encoding"} {
					if len(r.Header.Values(header)) != 0 {
						t.Errorf("unexpected upstream header %s", header)
					}
				}
				if name == "transport error" {
					panic(http.ErrAbortHandler)
				}
				if name == "redirect" {
					http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
					return
				}
				if name != "missing version" {
					w.Header().Set("X-Amz-Version-Id", obj.VersionID)
				}
				body := payload
				switch name {
				case "wrong version":
					w.Header().Set("X-Amz-Version-Id", "latest")
				case "duplicate version":
					w.Header().Add("X-Amz-Version-Id", obj.VersionID)
				case "null version":
					w.Header().Set("X-Amz-Version-Id", "null")
				case "different bytes":
					body = payload[:len(payload)-1] + "X"
				case "wrong length":
					body = payload + "!"
				case "short read":
					w.Header().Set("Content-Length", strconv.FormatInt(obj.Size, 10))
					body = payload[:len(payload)-1]
				case "short chunked":
					body = payload[:len(payload)-1]
				case "extra chunked":
					body = payload + "!"
				case "partial status":
					w.WriteHeader(http.StatusPartialContent)
				case "content range":
					w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", obj.Size-1, obj.Size))
				case "content encoding":
					w.Header().Set("Content-Encoding", "gzip")
				case "not found":
					w.WriteHeader(http.StatusNotFound)
				}
				if strings.HasSuffix(name, "chunked") {
					w.(http.Flusher).Flush()
				}
				_, _ = io.WriteString(w, body)
			}))
			defer origin.Close()
			inv := Inventory{Endpoint: origin.URL, Bucket: "bucket", Prefix: "main", Objects: []Object{obj}}
			g := newGateway(inv, "fixture")
			defer g.Close()
			req := httptest.NewRequest(http.MethodGet, "/bucket/"+obj.Key, nil)
			for _, header := range []string{"Authorization", "Cookie", "X-Amz-Security-Token", "X-Amz-Date", "X-Amz-Content-Sha256"} {
				req.Header.Set(header, "local-fixture")
			}
			req.Header.Set("Range", "bytes=0-")
			w := httptest.NewRecorder()
			var dst http.ResponseWriter = w
			if name == "downstream error" {
				dst = brokenDestination{w}
			}
			g.server.Handler.ServeHTTP(dst, req)
			success := name == "verified" || name == "verified chunked"
			if !success && name != "downstream error" {
				if w.Code != http.StatusPreconditionFailed || strings.Contains(w.Body.String(), "verified-object") || w.Header().Get("X-Amz-Version-Id") != "" {
					t.Fatalf("unverified response sent downstream: %d %q", w.Code, w.Body.String())
				}
				retry := httptest.NewRecorder()
				g.server.Handler.ServeHTTP(retry, req)
				if retry.Code != http.StatusPreconditionFailed {
					t.Fatal("failed gateway accepted a retry")
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("upstream requests %d, want 1", calls.Load())
			}
			reads, err := g.Seal(t.Context())
			if !success {
				if err == nil || len(reads) != 0 || len(g.reads) != 0 {
					t.Fatal("failed transfer became evidence")
				}
				return
			}
			if err != nil || len(reads) != 1 {
				t.Fatalf("seal: %v, reads=%d", err, len(reads))
			}
			got := reads[0]
			if got.Key != obj.Key || got.VersionID != obj.VersionID || got.Size != obj.Size || got.SHA256 != obj.SHA256 || got.StartedAt.IsZero() || got.FinishedAt.Before(got.StartedAt) {
				t.Fatal("incorrect transfer evidence")
			}
			if w.Code != http.StatusOK || w.Body.String() != payload || w.Header().Get("X-Amz-Version-Id") != obj.VersionID {
				t.Fatal("incorrect downstream response")
			}
		})
	}
}

type brokenDestination struct{ http.ResponseWriter }

func (brokenDestination) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
