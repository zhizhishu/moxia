package op

import "testing"

func TestRouteCanvasRefreshNotification(t *testing.T) {
	a, b := RouteCanvasChanges(), RouteCanvasChanges()
	signalRouteCanvasChange()
	for _, ch := range []<-chan struct{}{a, b} {
		select {
		case <-ch:
		default:
			t.Fatal("a canvas missed the committed change")
		}
	}
	select {
	case <-RouteCanvasChanges():
		t.Fatal("a new subscriber observed stale changes")
	default:
	}
}
