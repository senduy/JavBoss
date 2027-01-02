package api

import "sync/atomic"

type lanAccessUpdate func(bool, func() error) error
type jellyfinConfigUpdate func(bool, int, func() error) error
type jellyfinStatusProvider func() (bool, int, string)

var (
	lanAccessUpdater     atomic.Pointer[lanAccessUpdate]
	jellyfinUpdater      atomic.Pointer[jellyfinConfigUpdate]
	jellyfinStatusSource atomic.Pointer[jellyfinStatusProvider]
)

// Only the HTTP listener owns this callback. Its closure serializes rebinding and shutdown.
func setLANAccessUpdater(update lanAccessUpdate) *lanAccessUpdate {
	if update == nil {
		return lanAccessUpdater.Swap(nil)
	}
	return lanAccessUpdater.Swap(&update)
}

func updateLANAccess(enabled bool, save func() error) error {
	if update := lanAccessUpdater.Load(); update != nil {
		return (*update)(enabled, save)
	}
	return save()
}

// SetJellyfinUpdater registers the runtime callback that applies Jellyfin enable/port changes.
func SetJellyfinUpdater(update jellyfinConfigUpdate) *jellyfinConfigUpdate {
	if update == nil {
		return jellyfinUpdater.Swap(nil)
	}
	return jellyfinUpdater.Swap(&update)
}

func updateJellyfinConfig(enabled bool, port int, save func() error) error {
	if update := jellyfinUpdater.Load(); update != nil {
		return (*update)(enabled, port, save)
	}
	return save()
}

// SetJellyfinStatusProvider registers the runtime callback reporting Jellyfin listener status.
func SetJellyfinStatusProvider(provider jellyfinStatusProvider) *jellyfinStatusProvider {
	if provider == nil {
		return jellyfinStatusSource.Swap(nil)
	}
	return jellyfinStatusSource.Swap(&provider)
}

func jellyfinRuntimeStatus() (bool, int, string) {
	if provider := jellyfinStatusSource.Load(); provider != nil {
		return (*provider)()
	}
	return false, 0, ""
}
