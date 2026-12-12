package router

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/viant/mly/service/config"
	"github.com/viant/mly/service/domain"
	"github.com/viant/mly/service/platform"
	"github.com/viant/mly/service/triton"
	sharedrouter "github.com/viant/mly/shared/config/router"
)

var _ triton.TritonClient = (*scriptedTriton)(nil)

// scriptedTriton is a Triton client whose per-model load errors and output
// metadata are fixed before applyRouterConfig runs.
type scriptedTriton struct {
	mu sync.Mutex

	ready   map[string]bool
	loadErr map[string]error
	outputs map[string][]triton.MetadataTensor

	loads   []string
	unloads []string
	// Buffered so a synchronous rollback can record unloads without a receiver.
	unloadCh chan string
}

func (s *scriptedTriton) ServerReady(context.Context) error { return nil }

func (s *scriptedTriton) ModelInfer(context.Context, string, []interface{}, map[int]string) (map[string]interface{}, error) {
	return nil, nil
}

func (s *scriptedTriton) ModelReady(_ context.Context, modelName string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready[modelName], nil
}

func (s *scriptedTriton) ModelLoad(_ context.Context, modelName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadErr[modelName]; err != nil {
		return err
	}
	if s.ready == nil {
		s.ready = make(map[string]bool)
	}
	s.ready[modelName] = true
	s.loads = append(s.loads, modelName)
	return nil
}

func (s *scriptedTriton) ModelUnload(_ context.Context, modelName string) error {
	s.mu.Lock()
	if s.ready == nil {
		s.ready = make(map[string]bool)
	}
	s.ready[modelName] = false
	s.unloads = append(s.unloads, modelName)
	ch := s.unloadCh
	s.mu.Unlock()
	if ch != nil {
		ch <- modelName
	}
	return nil
}

func (s *scriptedTriton) ModelMetadata(_ context.Context, modelName string) (*triton.ModelMetadata, error) {
	s.mu.Lock()
	outs := append([]triton.MetadataTensor(nil), s.outputs[modelName]...)
	s.mu.Unlock()
	if len(outs) == 0 {
		outs = []triton.MetadataTensor{{Name: "score", Datatype: "FP32"}}
	}
	return &triton.ModelMetadata{
		Inputs:  []triton.MetadataTensor{{Name: "text", Datatype: "BYTES"}},
		Outputs: outs,
	}, nil
}

func (s *scriptedTriton) Close() error { return nil }

func (s *scriptedTriton) readyOf(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready[name]
}

func (s *scriptedTriton) count(kind, name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []string
	switch kind {
	case "load":
		items = s.loads
	case "unload":
		items = s.unloads
	}
	n := 0
	for _, item := range items {
		if item == name {
			n++
		}
	}
	return n
}

func newScriptedService(client *scriptedTriton) *triton.Service {
	return &triton.Service{
		Client:     client,
		Unloader:   client,
		Repository: triton.NewRepository(),
	}
}

func newCleanupRouter(id string, svc *triton.Service) *Router {
	cfg := &config.Model{
		ID:     id,
		Triton: &config.TritonConfig{ServerID: "srv"},
	}
	clients := map[string]*triton.Service{"srv": svc}
	return &Router{
		routerName:           id,
		unloader:             svc,
		routerInputFieldName: "entity_id",
		makeRoutedEvaluator: func(modelName string) (platform.PlatformEvaluator, error) {
			return triton.NewRoutedTritonEvaluator(modelName, cfg, clients)
		},
		unloadGauge: routerModelUnloadGauge.WithLabelValues(id),
	}
}

func TestRouter_applyRouterConfig_FailedReloadReleasesUsage(t *testing.T) {
	ctx := context.Background()

	t.Run("load error shared model", func(t *testing.T) {
		client := &scriptedTriton{
			loadErr:  map[string]error{"modelB": errors.New("load failed")},
			unloadCh: make(chan string, 4),
		}
		svc := newScriptedService(client)
		healthy := newCleanupRouter("router-healthy-load", svc)
		failed := newCleanupRouter("router-failed-load", svc)

		if err := healthy.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			EntityMapping: []sharedrouter.EntityKV{{EntityID: 1, ModelName: "modelA"}},
		}); err != nil {
			t.Fatalf("healthy apply: %v", err)
		}
		if !client.readyOf("modelA") || client.count("load", "modelA") == 0 {
			t.Fatal("healthy router did not load modelA")
		}

		err := failed.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			EntityMapping: []sharedrouter.EntityKV{
				{EntityID: 1, ModelName: "modelA"},
				{EntityID: 2, ModelName: "modelB"},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "modelB") {
			t.Fatalf("expected modelB reload error, got %v", err)
		}
		if failed.routingConfig != nil {
			t.Fatal("failed router committed a routing config")
		}
		if !client.readyOf("modelA") || client.count("unload", "modelA") != 0 {
			t.Fatalf("modelA unloaded while the healthy router still holds it (ready=%v unloads=%d)",
				client.readyOf("modelA"), client.count("unload", "modelA"))
		}
		if got := waitForCalls(t, client.unloadCh, 1); !reflect.DeepEqual(got, []string{"modelB"}) {
			t.Fatalf("failed reload released %v, want [modelB]", got)
		}

		if err := healthy.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			EntityMapping: []sharedrouter.EntityKV{{EntityID: 1, ModelName: "modelC"}},
		}); err != nil {
			t.Fatalf("healthy drop modelA: %v", err)
		}
		if got := waitForCalls(t, client.unloadCh, 1); !reflect.DeepEqual(got, []string{"modelA"}) {
			t.Fatalf("healthy router unloaded %v, want [modelA]", got)
		}
		if client.readyOf("modelA") {
			t.Fatal("modelA still ready after the healthy router dropped it")
		}
		if !client.readyOf("modelC") {
			t.Fatal("modelC was not loaded")
		}
	})

	t.Run("load error unshared model", func(t *testing.T) {
		client := &scriptedTriton{
			loadErr:  map[string]error{"modelB": errors.New("load failed")},
			unloadCh: make(chan string, 4),
		}
		failed := newCleanupRouter("router-unshared-load", newScriptedService(client))

		err := failed.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			EntityMapping: []sharedrouter.EntityKV{
				{EntityID: 1, ModelName: "modelA"},
				{EntityID: 2, ModelName: "modelB"},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "modelB") {
			t.Fatalf("expected modelB reload error, got %v", err)
		}
		if client.count("load", "modelA") == 0 {
			t.Fatal("modelA was never loaded during the failed reload")
		}
		got := waitForCalls(t, client.unloadCh, 2)
		sort.Strings(got)
		if !reflect.DeepEqual(got, []string{"modelA", "modelB"}) {
			t.Fatalf("failed reload released %v, want modelA and modelB", got)
		}
		if client.readyOf("modelA") || client.readyOf("modelB") {
			t.Fatalf("unshared models stayed ready: modelA=%v modelB=%v", client.readyOf("modelA"), client.readyOf("modelB"))
		}
	})

	t.Run("signature mismatch shared model", func(t *testing.T) {
		client := &scriptedTriton{
			outputs: map[string][]triton.MetadataTensor{
				"modelB": {{Name: "other", Datatype: "FP32"}},
			},
			unloadCh: make(chan string, 4),
		}
		svc := newScriptedService(client)
		healthy := newCleanupRouter("router-healthy-sig", svc)
		failed := newCleanupRouter("router-failed-sig", svc)

		if err := healthy.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			EntityMapping: []sharedrouter.EntityKV{{EntityID: 1, ModelName: "modelA"}},
		}); err != nil {
			t.Fatalf("healthy apply: %v", err)
		}

		err := failed.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			EntityMapping: []sharedrouter.EntityKV{
				{EntityID: 1, ModelName: "modelA"},
				{EntityID: 2, ModelName: "modelB"},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "signature") {
			t.Fatalf("expected signature mismatch, got %v", err)
		}
		if failed.routingConfig != nil {
			t.Fatal("failed router committed a routing config")
		}
		if client.count("load", "modelA") == 0 || client.count("load", "modelB") == 0 {
			t.Fatalf("both models should have loaded before the signature check (loads A=%d B=%d)",
				client.count("load", "modelA"), client.count("load", "modelB"))
		}
		if !client.readyOf("modelA") || client.count("unload", "modelA") != 0 {
			t.Fatal("shared modelA was unloaded with the failed router")
		}
		if got := waitForCalls(t, client.unloadCh, 1); !reflect.DeepEqual(got, []string{"modelB"}) {
			t.Fatalf("failed reload released %v, want [modelB]", got)
		}
		if client.readyOf("modelB") {
			t.Fatal("unshared modelB stayed ready after the failed reload")
		}

		if err := healthy.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			EntityMapping: []sharedrouter.EntityKV{{EntityID: 1, ModelName: "modelC"}},
		}); err != nil {
			t.Fatalf("healthy drop modelA: %v", err)
		}
		if got := waitForCalls(t, client.unloadCh, 1); !reflect.DeepEqual(got, []string{"modelA"}) {
			t.Fatalf("healthy router unloaded %v, want [modelA]", got)
		}
		if client.readyOf("modelA") {
			t.Fatal("modelA still ready after the healthy router dropped it")
		}
	})

	t.Run("signature mismatch unshared model", func(t *testing.T) {
		client := &scriptedTriton{
			outputs: map[string][]triton.MetadataTensor{
				"modelB": {{Name: "other", Datatype: "FP32"}},
			},
			unloadCh: make(chan string, 4),
		}
		failed := newCleanupRouter("router-unshared-sig", newScriptedService(client))

		err := failed.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			EntityMapping: []sharedrouter.EntityKV{
				{EntityID: 1, ModelName: "modelA"},
				{EntityID: 2, ModelName: "modelB"},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "signature") {
			t.Fatalf("expected signature mismatch, got %v", err)
		}
		if client.count("load", "modelA") == 0 || client.count("load", "modelB") == 0 {
			t.Fatal("both models should have loaded before the signature check")
		}
		got := waitForCalls(t, client.unloadCh, 2)
		sort.Strings(got)
		if !reflect.DeepEqual(got, []string{"modelA", "modelB"}) {
			t.Fatalf("failed reload released %v, want modelA and modelB", got)
		}
		if client.readyOf("modelA") || client.readyOf("modelB") {
			t.Fatal("unshared models stayed ready after the signature mismatch")
		}
	})

	t.Run("reused model kept when sibling fails", func(t *testing.T) {
		client := &scriptedTriton{
			loadErr:  map[string]error{"modelB": errors.New("load failed")},
			unloadCh: make(chan string, 4),
		}
		router := newCleanupRouter("router-reuse", newScriptedService(client))

		if err := router.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			EntityMapping: []sharedrouter.EntityKV{{EntityID: 1, ModelName: "modelA"}},
		}); err != nil {
			t.Fatalf("initial apply: %v", err)
		}

		err := router.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			EntityMapping: []sharedrouter.EntityKV{
				{EntityID: 1, ModelName: "modelA"},
				{EntityID: 2, ModelName: "modelB"},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "modelB") {
			t.Fatalf("expected modelB reload error, got %v", err)
		}
		if got := waitForCalls(t, client.unloadCh, 1); !reflect.DeepEqual(got, []string{"modelB"}) {
			t.Fatalf("failed reload released %v, want [modelB]", got)
		}
		if !client.readyOf("modelA") || client.count("unload", "modelA") != 0 {
			t.Fatal("reused modelA was released with the failed sibling")
		}
		if _, ok := router.routingTable["modelA"]; !ok || router.routingMap[1] != "modelA" {
			t.Fatal("committed routing table changed after the failed reload")
		}
	})

	// Global and entity share a name, so a failed reload must unregister it once.
	// A second unregister of an empty usage set reports "unload" again.
	t.Run("global and entity released once", func(t *testing.T) {
		client := &scriptedTriton{unloadCh: make(chan string, 4)}
		svc := newScriptedService(client)
		const routerID = "router-once"

		score := &domain.Signature{
			Inputs:  []domain.Input{{Name: "text", Type: reflect.TypeOf("")}},
			Outputs: []domain.Output{{Name: "score", DataType: "float32"}},
		}
		other := &domain.Signature{
			Inputs:  []domain.Input{{Name: "text", Type: reflect.TypeOf("")}},
			Outputs: []domain.Output{{Name: "other", DataType: "float32"}},
		}

		r := &Router{
			routerName: routerID,
			unloader:   svc,
			makeRoutedEvaluator: func(modelName string) (platform.PlatformEvaluator, error) {
				svc.RegisterUsage(routerID, modelName)
				sig := score
				if modelName == "modelB" {
					sig = other
				}
				return &mockEvaluator{
					modelName: modelName,
					signature: func() *domain.Signature { return sig },
				}, nil
			},
			unloadGauge:          routerModelUnloadGauge.WithLabelValues(routerID),
			routerInputFieldName: "entity_id",
		}

		err := r.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			EntityMapping: []sharedrouter.EntityKV{
				{EntityID: 1, ModelName: "modelA"},
				{EntityID: 2, ModelName: "modelB"},
			},
			GlobalModelName: "modelA",
		})
		if err == nil || !strings.Contains(err.Error(), "signature") {
			t.Fatalf("expected signature mismatch, got %v", err)
		}
		got := waitForCalls(t, client.unloadCh, 2)
		sort.Strings(got)
		if !reflect.DeepEqual(got, []string{"modelA", "modelB"}) {
			t.Fatalf("released %v, want modelA once and modelB once", got)
		}
		if client.count("unload", "modelA") != 1 {
			t.Fatalf("modelA unloaded %d times", client.count("unload", "modelA"))
		}
	})

	t.Run("reused global model moved to entity kept when sibling fails", func(t *testing.T) {
		client := &scriptedTriton{
			loadErr:  map[string]error{"modelB": errors.New("load failed")},
			unloadCh: make(chan string, 4),
		}
		router := newCleanupRouter("router-global-to-entity", newScriptedService(client))

		if err := router.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			GlobalModelName: "globalModel",
		}); err != nil {
			t.Fatalf("initial global-only apply: %v", err)
		}

		err := router.applyRouterConfig(ctx, &sharedrouter.RoutingConfig{
			EntityMapping: []sharedrouter.EntityKV{
				{EntityID: 1, ModelName: "globalModel"},
				{EntityID: 2, ModelName: "modelB"},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "modelB") {
			t.Fatalf("expected modelB reload error, got %v", err)
		}
		if got := waitForCalls(t, client.unloadCh, 1); !reflect.DeepEqual(got, []string{"modelB"}) {
			t.Fatalf("failed reload released %v, want [modelB]", got)
		}
		if !client.readyOf("globalModel") || client.count("unload", "globalModel") != 0 {
			t.Fatal("live globalModel was unloaded when a sibling entity model failed")
		}
	})
}
