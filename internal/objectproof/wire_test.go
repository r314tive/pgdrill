package objectproof

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestWireWholeGET(t *testing.T) {
	obj := Object{Key: "main/wal_005/001", VersionID: "known", Size: 3, Modified: time.Unix(123456789, 0)}
	var reads, failures int
	h := newHandler(Inventory{Bucket: "bucket", Prefix: "main", Objects: []Object{obj}},
		func(w http.ResponseWriter, _ *http.Request, got Object) {
			reads++
			if got.Key != obj.Key || got.VersionID != obj.VersionID {
				t.Fatal("object changed")
			}
			w.WriteHeader(http.StatusOK)
		}, func() { failures++ })
	const path = "/bucket/main/wal_005/001"
	for _, tc := range []struct {
		method, path string
		ranges       []string
		status       int
	}{
		{"GET", path, nil, 200},
		{"GET", path, []string{"bytes=0-"}, 200},
		{"GET", path, []string{"bytes=0-2"}, 200},
		{"HEAD", path, nil, 200},
		{"GET", "/bucket?versioning", nil, 200},
		{"GET", "/bucket/main/missing", nil, 404},
		{"HEAD", "/bucket/main/missing", nil, 404},
		{"GET", path, []string{"bytes=1-"}, 400},
		{"GET", path, []string{"bytes=0-1"}, 400},
		{"GET", path, []string{"bytes=0-", "bytes=1-"}, 400},
		{"GET", path + "?versionId=other", nil, 400},
		{"GET", "/other/main/wal_005/001", nil, 400},
		{"GET", "/bucket/main2/wal_005/001", nil, 400},
		{"GET", "/bucket?versions", nil, 400},
		{"GET", "/bucket?list-type=2&prefix=a&prefix=b", nil, 400},
		{"GET", "/bucket?list-type=2&max-keys=-1", nil, 400},
		{"PUT", path, nil, 400},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		for _, v := range tc.ranges {
			r.Header.Add("Range", v)
		}
		w := httptest.NewRecorder()
		reads, failures = 0, 0
		h.ServeHTTP(w, r)
		wantReads, wantFailures := 0, 0
		if tc.status == 200 && tc.method == "GET" && tc.path == path {
			wantReads = 1
		}
		if tc.status == 400 {
			wantFailures = 1
		}
		if w.Code != tc.status || reads != wantReads || failures != wantFailures {
			t.Fatalf("%+v: status=%d reads=%d failures=%d", tc, w.Code, reads, failures)
		}
		if tc.method == "HEAD" && tc.status == 200 && (w.Header().Get("X-Amz-Version-Id") != "known" || w.Header().Get("Content-Length") != "3" || w.Body.Len() != 0) {
			t.Fatal("invalid HEAD response")
		}
		if tc.method == "GET" && tc.status == 404 && !strings.Contains(w.Body.String(), "<Code>NoSuchKey</Code>") {
			t.Fatal("missing error code")
		}
	}
}

func TestWireList(t *testing.T) {
	stamp := time.Unix(1700000000, 123).UTC()
	inv := Inventory{Bucket: "bucket", Prefix: "main"}
	for _, key := range []string{"main/b/x", "main/a/2", "main/a/1", "main/c&d", "main/z", "main/b/y"} {
		inv.Objects = append(inv.Objects, Object{Key: key, Size: 7, Modified: stamp})
	}
	h := newHandler(inv, func(http.ResponseWriter, *http.Request, Object) { t.Fatal("unexpected object read") }, func() { t.Fatal("unexpected failure") })
	for _, v2 := range []bool{false, true} {
		q := url.Values{"delimiter": {"/"}, "prefix": {"main/"}, "max-keys": {"2"}}
		if v2 {
			q.Set("list-type", "2")
		}
		list := func() listResult {
			r := httptest.NewRequest("GET", "/bucket?"+q.Encode(), nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			var page listResult
			if err := xml.Unmarshal(w.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			return page
		}
		first := list()
		if !first.IsTruncated || first.KeyCount != 2 || len(first.CommonPrefixes) != 2 || first.CommonPrefixes[0].Prefix != "main/a/" || first.CommonPrefixes[1].Prefix != "main/b/" || len(first.Contents) != 0 {
			t.Fatalf("first page: %+v", first)
		}
		if v2 {
			q.Set("continuation-token", first.NextContinuationToken)
		} else {
			q.Set("marker", first.NextMarker)
		}
		last := list()
		if last.IsTruncated || len(last.Contents) != 2 || last.KeyCount != 2 || last.Contents[0].Key != "main/c&d" || !last.Contents[0].LastModified.Equal(stamp) || last.Contents[0].Size != 7 || last.Contents[1].Key != "main/z" {
			t.Fatalf("last page: %+v", last)
		}
	}
}
