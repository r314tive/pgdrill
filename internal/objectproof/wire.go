package objectproof

import (
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// newHandler projects one validated inventory as a read-only, path-style S3
// bucket. Metadata requests are local. Only a whole-object GET can call serve.
func newHandler(inv Inventory, serve func(http.ResponseWriter, *http.Request, Object), fail func()) http.Handler {
	objects := make(map[string]Object, len(inv.Objects))
	keys := make([]string, 0, len(inv.Objects))
	for _, obj := range inv.Objects {
		objects[obj.Key] = obj
		keys = append(keys, obj.Key)
	}
	slices.Sort(keys)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reject := func() {
			fail()
			http.Error(w, "unsupported archive request", http.StatusBadRequest)
		}
		bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || bucket != inv.Bucket || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			reject()
			return
		}
		if key == "" {
			if r.Method == http.MethodHead && len(q) == 0 {
				w.WriteHeader(http.StatusOK)
				return
			}
			if r.Method != http.MethodGet || r.Header.Get("Range") != "" {
				reject()
				return
			}
			// WAL-G probes versioning before listing. Each visible key has
			// exactly one version here, even if the upstream bucket has many.
			if len(q) == 1 && slices.Equal(q["versioning"], []string{""}) {
				w.Header().Set("Content-Type", "application/xml")
				if _, err := fmt.Fprint(w, "<VersioningConfiguration/>"); err != nil {
					fail()
				}
				return
			}
			page, ok := listPage(bucket, keys, objects, q)
			if !ok {
				reject()
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			if err := xml.NewEncoder(w).Encode(page); err != nil {
				fail()
			}
			return
		}
		if len(q) != 0 || inv.Prefix != "" && !strings.HasPrefix(key, inv.Prefix+"/") {
			reject()
			return
		}
		obj, ok := objects[key]
		if !ok {
			// Probing absent WAL segments and compression variants is normal.
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			if r.Method == http.MethodGet {
				if _, err := fmt.Fprint(w, "<Error><Code>NoSuchKey</Code></Error>"); err != nil {
					fail()
				}
			}
			return
		}
		if ranges := r.Header.Values("Range"); len(ranges) != 0 {
			if len(ranges) != 1 || r.Method != http.MethodGet || obj.Size <= 0 ||
				(ranges[0] != "bytes=0-" && ranges[0] != "bytes=0-"+strconv.FormatInt(obj.Size-1, 10)) {
				reject()
				return
			}
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.FormatInt(obj.Size, 10))
			w.Header().Set("Last-Modified", obj.Modified.UTC().Format(http.TimeFormat))
			w.Header().Set("X-Amz-Version-Id", obj.VersionID)
			w.WriteHeader(http.StatusOK)
			return
		}
		serve(w, r, obj)
	})
}

type listResult struct {
	XMLName               xml.Name `xml:"ListBucketResult"`
	Name                  string
	Prefix                string
	Delimiter             string
	MaxKeys               int
	KeyCount              int
	IsTruncated           bool
	NextMarker            string `xml:",omitempty"`
	NextContinuationToken string `xml:",omitempty"`
	Contents              []listedObject
	CommonPrefixes        []listedPrefix
}

type listedPrefix struct{ Prefix string }

type listedObject struct {
	Key          string
	LastModified time.Time
	Size         int64
}

// The sorted stream interleaves keys and common prefixes. Both count towards
// MaxKeys, and a page ending on a common prefix must skip its entire subtree.
func listPage(bucket string, keys []string, objects map[string]Object, q url.Values) (listResult, bool) {
	page := listResult{Name: bucket, Prefix: q.Get("prefix"), Delimiter: q.Get("delimiter"), MaxKeys: 1000}
	v2 := q.Get("list-type") == "2"
	cursor := "marker"
	if v2 {
		cursor = "continuation-token"
	}
	for name, values := range q {
		if len(values) != 1 {
			return listResult{}, false
		}
		switch name {
		case cursor, "prefix":
		case "list-type":
			if !v2 {
				return listResult{}, false
			}
		case "delimiter":
			if page.Delimiter != "/" && page.Delimiter != "" {
				return listResult{}, false
			}
		case "max-keys":
			n, err := strconv.Atoi(values[0])
			if err != nil || n < 1 || n > 1000 {
				return listResult{}, false
			}
			page.MaxKeys = n
		default:
			return listResult{}, false
		}
	}
	last := q.Get(cursor)
	start, _ := slices.BinarySearch(keys, max(page.Prefix, last))
	for _, key := range keys[start:] {
		suffix, ok := strings.CutPrefix(key, page.Prefix)
		if !ok {
			break
		}
		name := key
		group := false
		if page.Delimiter != "" {
			if dir, _, found := strings.Cut(suffix, page.Delimiter); found {
				name = page.Prefix + dir + page.Delimiter
				group = true
			}
		}
		if name <= last {
			continue
		}
		if page.KeyCount == page.MaxKeys {
			page.IsTruncated = true
			if v2 {
				page.NextContinuationToken = last
			} else {
				page.NextMarker = last
			}
			break
		}
		if group {
			page.CommonPrefixes = append(page.CommonPrefixes, listedPrefix{Prefix: name})
		} else {
			obj := objects[key]
			page.Contents = append(page.Contents, listedObject{key, obj.Modified.UTC(), obj.Size})
		}
		last = name
		page.KeyCount++
	}
	return page, true
}
