package objectproof

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/r314tive/pgdrill/internal/evidence/catalog"
	"github.com/r314tive/pgdrill/internal/evidence/objectreads"
	"github.com/r314tive/pgdrill/internal/model"
)

// Gateway belongs to a single isolated executor. No caller-supplied request
// headers (including local SDK credentials) travel to the version origin.
type Gateway struct {
	inv    Inventory
	id     string
	server *http.Server
	client *http.Client
	slots  chan struct{}
	mu     sync.Mutex
	failed bool
	used   int
	reads  []model.ObjectRead
}

func (g *Gateway) InventoryDigest() string { return g.id }

func Start(file, prefix, expected string) (*Gateway, error) {
	inv, id, err := loadInventory(file)
	if err != nil {
		return nil, err
	}
	if id != expected {
		return nil, fmt.Errorf("provider.object_inventory_digest must match the independent inventory")
	}
	if prefix != "s3://"+inv.Bucket+"/"+inv.Prefix {
		return nil, fmt.Errorf("WALG_S3_PREFIX differs from object inventory")
	}
	ln, err := net.Listen("tcp4", catalog.ObjectAddress)
	if err != nil {
		return nil, fmt.Errorf("bind isolated WAL-G gateway: %w", err)
	}
	g := newGateway(inv, id)
	go func() {
		if err := g.server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			g.fail()
		}
	}()
	return g, nil
}

func (g *Gateway) fail()  { g.mu.Lock(); g.failed = true; g.mu.Unlock() }
func (g *Gateway) Close() { g.server.Close(); g.client.CloseIdleConnections() }

// Seal closes admission and drains all handlers before returning evidence.
func (g *Gateway) Seal(ctx context.Context) ([]model.ObjectRead, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := g.server.Shutdown(ctx); err != nil {
		return nil, fmt.Errorf("drain archive gateway: %w", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failed {
		return nil, fmt.Errorf("archive object transfer failed or exceeded proof limits")
	}
	return g.reads, nil
}

func (g *Gateway) serve(w http.ResponseWriter, r *http.Request, o Object) {
	started := time.Now().UTC()
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
	case <-r.Context().Done():
		g.fail()
		return
	}
	g.mu.Lock()
	blocked := g.failed || len(g.reads) >= objectreads.MaxEntries
	g.mu.Unlock()
	if blocked {
		g.fail()
		refuse(w)
		return
	}
	f, err := g.fetch(r.Context(), o)
	if err != nil {
		g.fail()
		refuse(w)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Length", strconv.FormatInt(o.Size, 10))
	w.Header().Set("X-Amz-Version-Id", o.VersionID)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Last-Modified", o.Modified.UTC().Format(http.TimeFormat))
	n, err := io.Copy(w, f)
	if err != nil || n != o.Size || http.NewResponseController(w).Flush() != nil {
		g.fail()
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	read := model.ObjectRead{Key: o.Key, VersionID: o.VersionID, Size: n, SHA256: o.SHA256, StartedAt: started, FinishedAt: time.Now().UTC()}
	if len(g.reads) >= objectreads.MaxEntries || !objectreads.Fits(&g.used, read) {
		g.failed = true
		return
	}
	g.reads = append(g.reads, read)
}

// Stage at most two bounded objects in unlinked scratch files. The first
// downstream byte is withheld until the entire upstream body is verified.
func (g *Gateway) fetch(ctx context.Context, o Object) (*os.File, error) {
	addr := g.inv.Endpoint + "/" + g.inv.Bucket + "/" + o.Key + "?versionId=" + url.QueryEscape(o.VersionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return nil, err
	}
	res, err := g.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	versions := res.Header.Values("X-Amz-Version-Id")
	if res.StatusCode != http.StatusOK || len(versions) != 1 || versions[0] != o.VersionID || res.Header.Get("Content-Range") != "" || res.Header.Get("Content-Encoding") != "" || res.ContentLength >= 0 && res.ContentLength != o.Size {
		return nil, errors.New("unexpected object response")
	}
	f, err := os.CreateTemp("", "pgdrill-object-*")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(res.Body, o.Size+1))
	if err != nil || n != o.Size || fmt.Sprintf("sha256:%x", h.Sum(nil)) != o.SHA256 {
		f.Close()
		return nil, errors.New("invalid object body")
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func newGateway(inv Inventory, id string) *Gateway {
	g := &Gateway{inv: inv, id: id, slots: make(chan struct{}, 2), client: &http.Client{
		Timeout: 5 * time.Minute, Transport: &http.Transport{DisableCompression: true, IdleConnTimeout: 30 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	g.server = &http.Server{Handler: newHandler(inv, g.serve, g.fail), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, WriteTimeout: 6 * time.Minute}
	return g
}

// A failed precondition is terminal. A retryable 5xx would make the SDK
// keep asking for bytes after the proof was already lost.
func refuse(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusPreconditionFailed)
	_, _ = io.WriteString(w, "<Error><Code>PreconditionFailed</Code><Message>Archive object version or content verification failed</Message></Error>")
}
