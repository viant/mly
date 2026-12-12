package triton

import (
	"context"
	"fmt"
	"sync"
)

// Service is a container for a client and a representation of model repository management.
type Service struct {
	Client TritonClient

	Unloader   ModelUnloader
	Repository *Repository

	// lifecycleMu guards modelLocks. The map is allocated on first use so a
	// Service composite literal (nil map) is safe.
	lifecycleMu sync.Mutex
	modelLocks  map[tritonModelName]*sync.Mutex
}

func (s *Service) RegisterUsage(mlyID string, tritonName string) {
	if s.Repository == nil {
		return
	}

	// Same per-model lock as UnloadModel, so a registration cannot land
	// between "refcount hit zero" and the unload RPC.
	unlock := s.lockModel(tritonName)
	defer unlock()

	s.Repository.RegisterUsage(mlyModelID(mlyID), tritonModelName(tritonName))
}

func NewService(client TritonClient) *Service {
	return &Service{
		Client:     client,
		Unloader:   client,
		Repository: NewRepository(),
	}
}

func (s *Service) UnloadModel(ctx context.Context, mlyID string, tritonName string) error {
	if s.Repository == nil {
		return nil
	}

	if s.Unloader == nil {
		return nil
	}

	unlock := s.lockModel(tritonName)
	defer unlock()

	// Hold the lock across the refcount check and the unload RPC. Dropping it
	// in between lets another router load the model and then lose it to this
	// unload. Repository.mu is not held across the RPC.
	shouldUnload := s.Repository.UnregisterUsage(mlyModelID(mlyID), tritonModelName(tritonName))
	if shouldUnload {
		return s.Unloader.ModelUnload(ctx, tritonName)
	}

	return nil
}

// EnsureModelLoaded reports whether tritonName is ready. When loadIfNotReady
// is set and the model is not ready, it loads the model and checks again.
// loaded is true when this call invoked ModelLoad, so the caller refreshes any
// signature it cached before the model was absent. The per-model lock covers
// the ready check and the load; an unload of this model cannot finish between them.
func (s *Service) EnsureModelLoaded(ctx context.Context, tritonName string, loadIfNotReady bool) (ready bool, loaded bool, err error) {
	if s.Client == nil {
		return false, false, fmt.Errorf("failed to check Triton model %s health: triton client is nil", tritonName)
	}

	unlock := s.lockModel(tritonName)
	defer unlock()

	ready, err = s.Client.ModelReady(ctx, tritonName)
	if err != nil {
		return false, false, fmt.Errorf("failed to check Triton model %s health: %w", tritonName, err)
	}
	if ready || !loadIfNotReady {
		return ready, false, nil
	}

	if err = s.Client.ModelLoad(ctx, tritonName); err != nil {
		return false, false, fmt.Errorf("failed to load Triton model %s: %w", tritonName, err)
	}

	ready, err = s.Client.ModelReady(ctx, tritonName)
	if err != nil {
		return false, true, fmt.Errorf("failed to check Triton model %s health after loading: %w", tritonName, err)
	}
	return ready, true, nil
}

// modelMutex returns the mutex for one Triton model. Distinct names do not share a mutex.
func (s *Service) modelMutex(name string) *sync.Mutex {
	key := tritonModelName(name)

	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	if s.modelLocks == nil {
		s.modelLocks = make(map[tritonModelName]*sync.Mutex)
	}

	mu, ok := s.modelLocks[key]
	if !ok {
		mu = &sync.Mutex{}
		s.modelLocks[key] = mu
	}
	return mu
}

func (s *Service) lockModel(name string) (unlock func()) {
	mu := s.modelMutex(name)
	mu.Lock()
	return mu.Unlock
}
