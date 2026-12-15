package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func TestModelAliasVisibility(t *testing.T) {
	ctx := setupModelGetDB(t)
	user := createModelGetUser(t, ctx)
	key := createModelGetAPIKey(t, ctx, user)
	restricted := model.APIKey{
		Name: "restricted", UserID: user.ID, APIKey: "sk-moxia-alias-fixture",
		Enabled: true, SupportedModels: "Public",
	}
	if err := op.APIKeyCreate(&restricted, ctx); err != nil {
		t.Fatal(err)
	}
	channel := model.Channel{
		Name: "alias", Enabled: true, SelectedModels: []string{"Private", "Other"},
		ModelMapping:          map[string]string{"Public": "Private", "Invalid": "catalog-only"},
		ModelMappingAliasOnly: []string{"Public", "Invalid"},
		DiscoveredModels:      []string{"catalog-only"},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatal(err)
	}
	get := func(keyID int, name string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/models/"+name, nil)
		c.Set("api_key_id", keyID)
		if name == "" {
			getModelList(c)
		} else {
			c.Params = gin.Params{{Key: "id", Value: name}}
			getModel(c)
		}
		if w.Code != want {
			t.Fatalf("GET %q status %d: %s", name, w.Code, w.Body.String())
		}
		return w
	}
	for id, want := range map[int][]string{key.ID: {"Other", "Public"}, restricted.ID: {"Public"}} {
		var list struct{ Data []model.OpenAIModel }
		if err := json.Unmarshal(get(id, "", 200).Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, item := range list.Data {
			names = append(names, item.ID)
		}
		if !slices.Equal(names, want) {
			t.Fatalf("models %v want %v", names, want)
		}
		var detail model.OpenAIModel
		if err := json.Unmarshal(get(id, "pUBLIC", 200).Body.Bytes(), &detail); err != nil || detail.ID != "Public" {
			t.Fatalf("detail=%q err=%v", detail.ID, err)
		}
		get(id, "Private", 404)
		get(id, "Invalid", 404)
	}
	get(restricted.ID, "other", 404)
	seedModel(t, ctx, "Private")
	get(key.ID, "private", 200)
	get(restricted.ID, "Private", 404)
}
