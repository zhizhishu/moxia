package mcpserver_test

import (
	"strings"
	"testing"
)

func testBearerCaseInsensitive(t *testing.T, e *environment) {
	t.Helper()
	for _, scheme := range []string{"bearer", "BeArEr"} {
		scheme := scheme
		t.Run(scheme, func(t *testing.T) {
			session := connectWith(t, e, e.keys[0], connectOptions{scheme: scheme})
			list, err := session.ListTools(e.ctx, nil)
			if err != nil || len(list.Tools) != 3 {
				t.Fatalf("%s list = %+v %v", scheme, list, err)
			}
			// The loopback image call authenticates with the same header, so
			// this also proves the caller request was canonicalized.
			mustGenerate(t, session)
			decoded := decodeImageModels(t, mustCallTool(t, session, nil, "list_image_models"))
			if len(decoded.ImageModels) != 2 {
				t.Fatalf("%s discovery = %+v", scheme, decoded)
			}
		})
	}
}

func testImageModelDiscovery(t *testing.T, e *environment) {
	t.Helper()
	decoded := decodeImageModels(t, mustCallTool(t, connect(t, e, e.keys[0], false), nil, "list_image_models"))
	if len(decoded.Models) != 2 || len(decoded.ImageModels) != 2 {
		t.Fatalf("discovery = %+v", decoded)
	}
	if !decoded.GenerateToolEnabled || !decoded.EditToolEnabled {
		t.Fatalf("tool flags = %+v", decoded)
	}
	if !strings.Contains(decoded.Summary, "2 image-generation candidate(s) among 2 visible model(s)") || len(decoded.Notes) == 0 {
		t.Fatalf("discovery summary/notes = %q %v", decoded.Summary, decoded.Notes)
	}
	entries := map[string]int{}
	for i, entry := range decoded.Models {
		entries[entry.ID] = i
	}
	for _, name := range []string{testModel, geminiModel} {
		index, ok := entries[name]
		if !ok {
			t.Fatalf("visible model %q missing from %+v", name, decoded.Models)
		}
		entry := decoded.Models[index]
		if !entry.ImageGeneration || entry.Capabilities.Generation != "known" || entry.Capabilities.Edit != "unknown" {
			t.Fatalf("image capabilities for %q = %+v", name, entry)
		}
		if !entry.Priced || entry.Price == nil || entry.Price.PerCall != 0.25 {
			t.Fatalf("price for %q = %+v", name, entry)
		}
	}
	for _, name := range decoded.ImageModels {
		if name != testModel && name != geminiModel {
			t.Fatalf("unexpected image model %q", name)
		}
	}

	// X-Moxia-Plan / X-Moxia-Group must be forwarded to the real /v1/models
	// route: an unknown plan has to fail there, not be ignored.
	for _, header := range []string{"X-Moxia-Plan", "X-Moxia-Group"} {
		hdr := header
		t.Run(hdr, func(t *testing.T) {
			session := connectWith(t, e, e.keys[0], connectOptions{headers: map[string]string{hdr: "definitely-not-a-plan"}})
			result, err := call(session, nil, "list_image_models")
			if err != nil || !result.IsError {
				t.Fatalf("%s discovery = %+v %v", hdr, result, err)
			}
			failure := parseToolFailure(t, result)
			if failure.status != 403 || failure.message == "" {
				t.Fatalf("%s failure = %+v", hdr, failure)
			}
		})
	}

	// A key-level allow-list must narrow the discovery result too.
	geminiOnly := createKey(t, e, e.users[0], geminiModel)
	decoded = decodeImageModels(t, mustCallTool(t, connect(t, e, geminiOnly, false), nil, "list_image_models"))
	if len(decoded.Models) != 1 || decoded.Models[0].ID != geminiModel {
		t.Fatalf("key-restricted discovery = %+v", decoded)
	}

	// Empty visibility is an honest empty list, not a fabricated catalog.
	emptyKey := createKey(t, e, e.users[0], "mcp-empty-visibility-probe")
	decoded = decodeImageModels(t, mustCallTool(t, connect(t, e, emptyKey, false), nil, "list_image_models"))
	if len(decoded.Models) != 0 || len(decoded.ImageModels) != 0 || !strings.Contains(decoded.Summary, "No models are visible") {
		t.Fatalf("empty discovery = %+v", decoded)
	}

	// A visible non-image model stays in the list with unknown, not fake,
	// generation/edit capabilities.
	createChannel(t, e, plainModel)
	withPlain := createKey(t, e, e.users[0], testModel+","+geminiModel+","+plainModel)
	decoded = decodeImageModels(t, mustCallTool(t, connect(t, e, withPlain, false), nil, "list_image_models"))
	if len(decoded.Models) != 3 || len(decoded.ImageModels) != 2 {
		t.Fatalf("fallback discovery = %+v", decoded)
	}
	plainFound := false
	for _, entry := range decoded.Models {
		if entry.ID != plainModel {
			continue
		}
		plainFound = true
		if entry.ImageGeneration || entry.Capabilities.Generation != "unknown" || entry.Capabilities.Edit != "unknown" {
			t.Fatalf("plain model was misclassified = %+v", entry)
		}
	}
	if !plainFound {
		t.Fatal("visible plain model missing from discovery")
	}
	for _, name := range decoded.ImageModels {
		if name == plainModel {
			t.Fatal("plain model was reported as an image model")
		}
	}
}
