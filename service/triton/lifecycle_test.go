package triton

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/viant/mly/service/config"
)

var _ TritonClient = (*lifecycleClient)(nil)

// lifecycleClient records load and unload order. Gate channels, when set for a
// model, block inside ModelLoad or ModelUnload before mutating ready state.
type lifecycleClient struct {
	mu sync.Mutex

	ready  map[string]bool
	events []string

	loadGate      map[string]<-chan struct{}
	loadStarted   map[string]chan struct{}
	unloadGate    map[string]<-chan struct{}
	unloadStarted map[string]chan struct{}
}

func (c *lifecycleClient) ServerReady(context.Context) error { return nil }

func (c *lifecycleClient) ModelInfer(context.Context, string, []interface{}, map[int]string) (map[string]interface{}, error) {
	return nil, nil
}

func (c *lifecycleClient) ModelReady(_ context.Context, modelName string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ready[modelName], nil
}

func (c *lifecycleClient) ModelLoad(ctx context.Context, modelName string) error {
	if ch := c.loadStarted[modelName]; ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	if gate := c.loadGate[modelName]; gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ready == nil {
		c.ready = make(map[string]bool)
	}
	c.ready[modelName] = true
	c.events = append(c.events, "load:"+modelName)
	return nil
}

func (c *lifecycleClient) ModelUnload(ctx context.Context, modelName string) error {
	if ch := c.unloadStarted[modelName]; ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	if gate := c.unloadGate[modelName]; gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ready == nil {
		c.ready = make(map[string]bool)
	}
	c.ready[modelName] = false
	c.events = append(c.events, "unload:"+modelName)
	return nil
}

func (c *lifecycleClient) ModelMetadata(context.Context, string) (*ModelMetadata, error) {
	return &ModelMetadata{
		Inputs:  []MetadataTensor{{Name: "text", Datatype: "BYTES"}},
		Outputs: []MetadataTensor{{Name: "score", Datatype: "FP32"}},
	}, nil
}

func (c *lifecycleClient) Close() error { return nil }

func (c *lifecycleClient) snapshot() (events []string, ready map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	events = append([]string(nil), c.events...)
	ready = make(map[string]bool, len(c.ready))
	for name, isReady := range c.ready {
		ready[name] = isReady
	}
	return events, ready
}

func holders(repo *Repository, name string) map[mlyModelID]struct{} {
	repo.mu.Lock()
	defer repo.mu.Unlock()
	src := repo.usage[tritonModelName(name)]
	out := make(map[mlyModelID]struct{}, len(src))
	for id := range src {
		out[id] = struct{}{}
	}
	return out
}

func TestService_StructLiteralLifecycle(t *testing.T) {
	client := &lifecycleClient{}
	// Composite literal: modelLocks is nil and must be allocated on first use.
	svc := &Service{
		Client:     client,
		Unloader:   client,
		Repository: NewRepository(),
	}
	cfg := &config.Model{
		ID:     "router-a",
		Triton: &config.TritonConfig{ServerID: "srv"},
	}

	ev, err := NewRoutedTritonEvaluator("model-a", cfg, map[string]*Service{"srv": svc})
	if err != nil {
		t.Fatalf("NewRoutedTritonEvaluator: %v", err)
	}
	if err := ev.ReloadIfNeeded(context.Background()); err != nil {
		t.Fatalf("ReloadIfNeeded: %v", err)
	}
	if _, ready := client.snapshot(); !ready["model-a"] {
		t.Fatal("model-a was not loaded")
	}

	if err := svc.UnloadModel(context.Background(), cfg.ID, "model-a"); err != nil {
		t.Fatalf("UnloadModel: %v", err)
	}
	if _, ready := client.snapshot(); ready["model-a"] {
		t.Fatal("model-a still ready after its only user unloaded")
	}
	if got := holders(svc.Repository, "model-a"); len(got) != 0 {
		t.Fatalf("usage leaked after unload: %v", got)
	}
}

func TestService_ConcurrentUnloadDoesNotClobberLoad(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	client := &lifecycleClient{
		unloadGate:    map[string]<-chan struct{}{"shared": release},
		unloadStarted: map[string]chan struct{}{"shared": started},
	}
	svc := &Service{
		Client:     client,
		Unloader:   client,
		Repository: NewRepository(),
	}

	svc.RegisterUsage("router-a", "shared")
	if _, _, err := svc.EnsureModelLoaded(context.Background(), "shared", true); err != nil {
		t.Fatalf("initial load: %v", err)
	}

	unloadDone := make(chan error, 1)
	go func() {
		unloadDone <- svc.UnloadModel(context.Background(), "router-a", "shared")
	}()
	<-started

	sharedMu := svc.modelMutex("shared")
	if sharedMu.TryLock() {
		sharedMu.Unlock()
		t.Fatal("UnloadModel did not hold the per-model lock across ModelUnload")
	}

	cfg := &config.Model{
		ID:     "router-b",
		Triton: &config.TritonConfig{ServerID: "srv"},
	}
	loadDone := make(chan error, 1)
	go func() {
		ev, err := NewRoutedTritonEvaluator("shared", cfg, map[string]*Service{"srv": svc})
		if err != nil {
			loadDone <- err
			return
		}
		loadDone <- ev.ReloadIfNeeded(context.Background())
	}()

	// A correct lock keeps the second user blocked. An unlocked load returns
	// immediately and fails this select.
	select {
	case err := <-loadDone:
		t.Fatalf("second user finished while unload held the lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if _, ok := holders(svc.Repository, "shared")[mlyModelID("router-b")]; ok {
		t.Fatal("router-b registered while unload held the per-model lock")
	}

	events, _ := client.snapshot()
	loads := 0
	for _, event := range events {
		if event == "unload:shared" {
			t.Fatalf("unload completed while its gate was held: %v", events)
		}
		if event == "load:shared" {
			loads++
		}
	}
	if loads != 1 {
		t.Fatalf("shared model loaded while unload held the lock: %v", events)
	}

	close(release)
	if err := <-unloadDone; err != nil {
		t.Fatalf("UnloadModel: %v", err)
	}
	if err := <-loadDone; err != nil {
		t.Fatalf("second user: %v", err)
	}

	events, ready := client.snapshot()
	if !ready["shared"] {
		t.Fatalf("shared model not ready after the second user loaded it; events=%v", events)
	}
	unloadAt, loadAt := -1, -1
	for i, event := range events {
		switch event {
		case "unload:shared":
			unloadAt = i
		case "load:shared":
			loadAt = i
		}
	}
	if unloadAt < 0 || loadAt < unloadAt {
		t.Fatalf("expected a load after unload, events=%v", events)
	}

	got := holders(svc.Repository, "shared")
	if _, ok := got[mlyModelID("router-b")]; !ok {
		t.Fatalf("router-b missing from usage: %v", got)
	}
	if _, ok := got[mlyModelID("router-a")]; ok {
		t.Fatalf("router-a still registered: %v", got)
	}
}

func TestService_DistinctModelLifecyclesDoNotBlock(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	client := &lifecycleClient{
		unloadGate:    map[string]<-chan struct{}{"model-a": release},
		unloadStarted: map[string]chan struct{}{"model-a": started},
	}
	svc := &Service{
		Client:     client,
		Unloader:   client,
		Repository: NewRepository(),
	}
	svc.RegisterUsage("router-a", "model-a")

	unloadDone := make(chan error, 1)
	go func() {
		unloadDone <- svc.UnloadModel(context.Background(), "router-a", "model-a")
	}()
	<-started

	cfg := &config.Model{
		ID:     "router-b",
		Triton: &config.TritonConfig{ServerID: "srv"},
	}
	loadDone := make(chan error, 1)
	go func() {
		ev, err := NewRoutedTritonEvaluator("model-b", cfg, map[string]*Service{"srv": svc})
		if err != nil {
			loadDone <- err
			return
		}
		loadDone <- ev.ReloadIfNeeded(context.Background())
	}()

	// model-b has its own lock. Sharing model-a's lock would expire this wait
	// while model-a's unload is still gated.
	select {
	case err := <-loadDone:
		if err != nil {
			t.Fatalf("model-b load: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("model-b load blocked on model-a unload")
	}

	events, ready := client.snapshot()
	if !ready["model-b"] {
		t.Fatalf("model-b was not loaded while model-a unload was in progress; events=%v", events)
	}
	for _, event := range events {
		if event == "unload:model-a" {
			t.Fatalf("model-a unload finished before its gate opened: %v", events)
		}
	}

	close(release)
	if err := <-unloadDone; err != nil {
		t.Fatalf("UnloadModel model-a: %v", err)
	}
	if _, ready := client.snapshot(); ready["model-a"] {
		t.Fatal("model-a still ready after unload")
	}
}

func TestService_UnloadWaitsForInFlightLoad(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	client := &lifecycleClient{
		loadGate:    map[string]<-chan struct{}{"shared": release},
		loadStarted: map[string]chan struct{}{"shared": started},
	}
	svc := &Service{
		Client:     client,
		Unloader:   client,
		Repository: NewRepository(),
	}

	svc.RegisterUsage("router-a", "shared")

	loadDone := make(chan error, 1)
	go func() {
		_, _, err := svc.EnsureModelLoaded(context.Background(), "shared", true)
		loadDone <- err
	}()
	<-started

	unloadDone := make(chan error, 1)
	go func() {
		unloadDone <- svc.UnloadModel(context.Background(), "router-a", "shared")
	}()

	// UnloadModel must wait for EnsureModelLoaded's per-model lock; without
	// that lock, ModelUnload runs immediately while ModelLoad is still gated.
	select {
	case err := <-unloadDone:
		t.Fatalf("UnloadModel finished while ModelLoad held the lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	if err := <-loadDone; err != nil {
		t.Fatalf("EnsureModelLoaded: %v", err)
	}
	if err := <-unloadDone; err != nil {
		t.Fatalf("UnloadModel: %v", err)
	}

	events, ready := client.snapshot()
	if ready["shared"] {
		t.Fatalf("shared model stayed ready after unload; events=%v", events)
	}
	if len(events) != 2 || events[0] != "load:shared" || events[1] != "unload:shared" {
		t.Fatalf("events=%v, want [load:shared unload:shared]", events)
	}
	if got := holders(svc.Repository, "shared"); len(got) != 0 {
		t.Fatalf("usage leaked after unload: %v", got)
	}
}

func TestService_EnsureModelLoadedWaitsForInFlightUnload(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	client := &lifecycleClient{
		ready:         map[string]bool{"shared": true},
		unloadGate:    map[string]<-chan struct{}{"shared": release},
		unloadStarted: map[string]chan struct{}{"shared": started},
	}
	svc := &Service{
		Client:     client,
		Unloader:   client,
		Repository: NewRepository(),
	}

	svc.RegisterUsage("router-a", "shared")

	unloadDone := make(chan error, 1)
	go func() {
		unloadDone <- svc.UnloadModel(context.Background(), "router-a", "shared")
	}()
	<-started

	type loadResult struct {
		ready  bool
		loaded bool
		err    error
	}
	ensureDone := make(chan loadResult, 1)
	go func() {
		ready, loaded, err := svc.EnsureModelLoaded(context.Background(), "shared", true)
		ensureDone <- loadResult{ready: ready, loaded: loaded, err: err}
	}()

	// Directly tests EnsureModelLoaded's own lock without blocking first in
	// RegisterUsage. Without the lock, ModelReady sees ready=true before the
	// unload finishes and returns without reloading.
	select {
	case res := <-ensureDone:
		t.Fatalf("EnsureModelLoaded returned while ModelUnload held the lock: %+v", res)
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	if err := <-unloadDone; err != nil {
		t.Fatalf("UnloadModel: %v", err)
	}
	res := <-ensureDone
	if res.err != nil {
		t.Fatalf("EnsureModelLoaded: %v", res.err)
	}
	if !res.ready || !res.loaded {
		t.Fatalf("EnsureModelLoaded=(ready=%v, loaded=%v), want (true, true)", res.ready, res.loaded)
	}

	events, ready := client.snapshot()
	if !ready["shared"] {
		t.Fatalf("shared model not ready after reload; events=%v", events)
	}
	if len(events) != 2 || events[0] != "unload:shared" || events[1] != "load:shared" {
		t.Fatalf("events=%v, want [unload:shared load:shared]", events)
	}
}
