package router

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// Tests own an isolated descriptor registry; none may run in parallel.
func isolateRegistry(t *testing.T) {
	t.Helper()
	previous := registeredRouters
	registeredRouters = nil
	t.Cleanup(func() { registeredRouters = previous })
}

func testHandler(c *gin.Context) { c.Status(http.StatusNoContent) }

func TestRouteValidateRejectsUnsupportedMethods(t *testing.T) {
	for _, method := range []string{"", "get", "Get", " GET", "GET ", "ANY", "CONNECT", "TRACE", "BREW"} {
		t.Run(method, func(t *testing.T) {
			isolateRegistry(t)
			route := NewRoute("/invalid", method).Handle(testHandler)
			NewGroupRouter("/test").AddRoute(route)
			if err := route.Validate(); err == nil || !strings.Contains(err.Error(), "unsupported route method") {
				t.Fatalf("Validate method %q: %v", method, err)
			}
			engine := gin.New()
			if err := RegisterAll(engine); err == nil {
				t.Fatal("RegisterAll accepted an unsupported method")
			}
			if routes := engine.Routes(); len(routes) != 0 {
				t.Fatalf("invalid method mounted routes: %v", routes)
			}
		})
	}
}

func TestValidatePreflightsEntireRegistry(t *testing.T) {
	for _, invalid := range []struct {
		name  string
		route *Route
	}{
		{"method", NewRoute("/bad", "BREW").Handle(testHandler)},
		{"missing handler", NewRoute("/bad", http.MethodGet)},
		{"nil route", nil},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			isolateRegistry(t)
			NewGroupRouter("/first").AddRoute(NewRoute("/valid", http.MethodGet).Handle(testHandler))
			NewGroupRouter("/later").AddRoute(invalid.route)
			engine := gin.New()
			engine.GET("/existing", testHandler)
			before := engine.Routes()
			if err := Validate(); err == nil || !strings.Contains(err.Error(), "/later") {
				t.Fatalf("Validate must reject the later group with context: %v", err)
			}
			if err := RegisterAll(engine); err == nil || !strings.Contains(err.Error(), "/later") {
				t.Fatalf("RegisterAll must propagate validation error: %v", err)
			}
			after := engine.Routes()
			if len(after) != len(before) || after[0].Method != before[0].Method || after[0].Path != before[0].Path || after[0].Handler != before[0].Handler {
				t.Fatalf("preflight modified engine: before=%v after=%v", before, after)
			}
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/existing", nil))
			if response.Code != http.StatusNoContent {
				t.Fatalf("preflight damaged existing route: status=%d", response.Code)
			}
			if GetRouterCount() != 2 {
				t.Fatal("validation consumed descriptors")
			}
		})
	}
}

func TestValidateRejectsNilGroup(t *testing.T) {
	isolateRegistry(t)
	registeredRouters = append(registeredRouters, nil)
	if err := Validate(); err == nil {
		t.Fatal("Validate accepted a nil group")
	}
	engine := gin.New()
	if err := RegisterAll(engine); err == nil || len(engine.Routes()) != 0 {
		t.Fatalf("nil group registration: err=%v routes=%v", err, engine.Routes())
	}
}

func TestSupportedMethodsDispatchOnMultipleEngines(t *testing.T) {
	isolateRegistry(t)
	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodHead, http.MethodOptions, http.MethodPatch}
	var calls []string
	group := NewGroupRouter("/test").Use(func(c *gin.Context) {
		calls = append(calls, "group")
		c.Next()
	})
	for _, method := range methods {
		// Keep the existing missing-leading-slash normalization contract.
		group.AddRoute(NewRoute("dispatch", method).Use(func(c *gin.Context) {
			calls = append(calls, "route")
			c.Next()
		}).Handle(func(c *gin.Context) {
			calls = append(calls, "handler")
			c.Status(http.StatusNoContent)
		}))
	}
	if err := Validate(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		engine := gin.New()
		if err := RegisterAll(engine); err != nil {
			t.Fatalf("engine %d: %v", i, err)
		}
		if len(engine.Routes()) != len(methods) || GetRouterCount() != len(methods) {
			t.Fatalf("engine %d: route/descriptor count changed", i)
		}
		for _, method := range methods {
			calls = nil
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, httptest.NewRequest(method, "/test/dispatch", nil))
			if response.Code != http.StatusNoContent {
				t.Errorf("engine %d %s: status=%d", i, method, response.Code)
			}
			if want := []string{"group", "route", "handler"}; !reflect.DeepEqual(calls, want) {
				t.Errorf("engine %d %s: calls=%v want=%v", i, method, calls, want)
			}
		}
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest(http.MethodTrace, "/test/dispatch", nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("engine %d: unsupported method dispatched: %d", i, response.Code)
		}
	}
}

func TestValidateEmptyRegistry(t *testing.T) {
	isolateRegistry(t)
	if err := Validate(); err != nil {
		t.Fatal(err)
	}
	engine := gin.New()
	if err := RegisterAll(engine); err != nil || len(engine.Routes()) != 0 {
		t.Fatalf("empty registry: err=%v routes=%v", err, engine.Routes())
	}
}
