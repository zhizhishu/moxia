package op

import "sync"

// Closing the current generation wakes all interested admin views. No
// database reads, network I/O, or per-viewer callbacks in cache writers.
var canvasGeneration struct {
	sync.Mutex
	changed chan struct{}
}

func RouteCanvasChanges() <-chan struct{} {
	canvasGeneration.Lock()
	defer canvasGeneration.Unlock()
	if canvasGeneration.changed == nil {
		canvasGeneration.changed = make(chan struct{})
	}
	return canvasGeneration.changed
}

func signalRouteCanvasChange() {
	canvasGeneration.Lock()
	defer canvasGeneration.Unlock()
	if canvasGeneration.changed != nil {
		close(canvasGeneration.changed)
		canvasGeneration.changed = nil
	}
}
