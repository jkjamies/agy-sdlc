package hydrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
)

type stubMCPDiscoverer struct {
	fn func(ctx context.Context) (ctxbundle.MCPCatalog, error)
}

func (s stubMCPDiscoverer) Discover(ctx context.Context) (ctxbundle.MCPCatalog, error) {
	return s.fn(ctx)
}

func TestSyncMCPCatalogSerializesAndPreservesExistingOnError(t *testing.T) {
	t.Parallel()
	ownDir := t.TempDir()
	catPath := MCPCatalogPath(ownDir)

	if _, err := SyncMCPCatalog(context.Background(), "", stubMCPDiscoverer{}); err == nil {
		t.Fatal("SyncMCPCatalog empty path = nil, want error")
	}
	if _, err := SyncMCPCatalog(context.Background(), catPath, nil); err == nil {
		t.Fatal("SyncMCPCatalog nil discoverer = nil, want error")
	}

	existing := ctxbundle.MCPCatalog{
		Version: 1,
		Servers: []ctxbundle.MCPServer{{Name: "keep-me", Source: "standalone", Status: "enabled"}},
	}
	if err := SaveMCPCatalog(catPath, existing); err != nil {
		t.Fatal(err)
	}

	// Failed discovery preserves the last known good catalog.
	failing := stubMCPDiscoverer{fn: func(context.Context) (ctxbundle.MCPCatalog, error) {
		return ctxbundle.MCPCatalog{}, errors.New("discovery boom")
	}}
	if _, err := SyncMCPCatalog(context.Background(), catPath, failing); err == nil {
		t.Fatal("SyncMCPCatalog(error) = nil, want error")
	}
	got, ok, err := LoadMCPCatalog(catPath)
	if err != nil || !ok || len(got.Servers) != 1 || got.Servers[0].Name != "keep-me" {
		t.Fatalf("existing catalog not preserved after error: (%+v, %v, %v)", got, ok, err)
	}

	// Concurrent SyncMCPCatalog calls serialize through the lock without overlapping discovery.
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var mu sync.Mutex
	inFlight := 0
	maxInFlight := 0
	calls := 0
	disc := stubMCPDiscoverer{fn: func(context.Context) (ctxbundle.MCPCatalog, error) {
		mu.Lock()
		inFlight++
		if inFlight > maxInFlight {
			maxInFlight = inFlight
		}
		calls++
		callNum := calls
		mu.Unlock()
		if callNum == 1 {
			close(entered)
			<-release
		}
		mu.Lock()
		inFlight--
		mu.Unlock()
		return ctxbundle.MCPCatalog{
			Version: 1,
			Servers: []ctxbundle.MCPServer{{Name: "srv", Source: "standalone", Status: "enabled"}},
		}, nil
	}}

	var wg sync.WaitGroup
	t.Cleanup(func() {
		unblock()
		wg.Wait()
	})
	firstDone := make(chan error, 1)
	secondDone := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, serr := SyncMCPCatalog(context.Background(), catPath, disc)
		firstDone <- serr
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first SyncMCPCatalog to enter discovery")
	}
	if _, lerr := lock.Acquire(ownDir, "hydrator-mcp"); !errors.Is(lerr, lock.ErrBusy) {
		t.Fatalf("lock.Acquire during active SyncMCPCatalog = %v, want ErrBusy", lerr)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, serr := SyncMCPCatalog(context.Background(), catPath, disc)
		secondDone <- serr
	}()
	unblock()
	wg.Wait()
	if serr := <-firstDone; serr != nil {
		t.Fatalf("first concurrent SyncMCPCatalog = %v", serr)
	}
	if serr := <-secondDone; serr != nil {
		t.Fatalf("second concurrent SyncMCPCatalog = %v", serr)
	}
	if maxInFlight != 1 {
		t.Fatalf("maxInFlight = %d, want 1", maxInFlight)
	}
	rel, lerr := lock.Acquire(ownDir, "hydrator-mcp")
	if lerr != nil {
		t.Fatalf("lock.Acquire after SyncMCPCatalog completed = %v, want unlocked", lerr)
	}
	rel()

	info, err := os.Stat(catPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("catalog mode = (%v, %v), want 0600", info, err)
	}
	loaded, ok, err := LoadMCPCatalog(catPath)
	if err != nil || !ok || len(loaded.Servers) != 1 || loaded.Servers[0].Name != "srv" {
		t.Fatalf("LoadMCPCatalog = (%+v, %v, %v)", loaded, ok, err)
	}
}

func TestClassifyReadOnlyHintAndCatalogHelpers(t *testing.T) {
	t.Parallel()
	if !ClassifyReadOnlyHint("search_documents", "Search developer docs with JSON output") {
		t.Error("expected search_documents to be read-only hint")
	}
	if !ClassifyReadOnlyHint("get_dataset", "Returns the dataset") {
		t.Error("expected get_dataset to remain read-only hint")
	}
	if !ClassifyReadOnlyHint("get_asset_info", "Returns asset information") {
		t.Error("expected get_asset_info to remain read-only hint")
	}
	for _, tc := range []struct{ name, desc string }{
		{"create_ticket", "Create a ticket"},
		{"get_and_update", "Update state"},
		{"get_and_set_status", "Returns status after change"},
		{"get_record", "May write audit logs"},
		{"get_record", "Sets the record status"},
		{"get_report", "Runs a migration"},
		{"get_item", "Returns the record and removes it"},
		{"get_doc", strings.Repeat("a ", 100) + "then drops the cache"},
		{"custom_tool", "Read records"},
		{"", "nothing"},
	} {
		if ClassifyReadOnlyHint(tc.name, tc.desc) {
			t.Errorf("ClassifyReadOnlyHint(%q, %q) = true, want false", tc.name, tc.desc)
		}
	}

	if _, _, err := LoadMCPCatalog(""); err == nil {
		t.Error("LoadMCPCatalog empty = nil, want error")
	}
	if _, ok, err := LoadMCPCatalog(filepath.Join(t.TempDir(), "missing.json")); err != nil || ok {
		t.Fatalf("LoadMCPCatalog missing = (%v, %v), want (false, nil)", ok, err)
	}
	if err := SaveMCPCatalog("", ctxbundle.MCPCatalog{}); err == nil {
		t.Error("SaveMCPCatalog empty = nil, want error")
	}
}
