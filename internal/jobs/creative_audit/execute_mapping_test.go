package creative_audit

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// 共享锁按一跳后的上游名排他，发送器拿原始请求名，落线上游的 model 也只有一跳。
func TestExecuteClaimLocksOnMappedModel(t *testing.T) {
	setupCreativeDB(t)
	wire := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&got)
		select {
		case wire <- got.Model:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"creative","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(upstream.Close)
	channel := model.Channel{
		Name: "creative-mapping", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Model: "ALIAS-MODEL",
		ModelMapping: map[string]string{"alias-model": "up-model", "up-model": "third-model"},
		BaseUrls:     []model.BaseUrl{{URL: upstream.URL}},
		Keys:         []model.ChannelKey{{Enabled: true, ChannelKey: "test-key"}},
	}
	if err := op.ChannelCreate(&channel, t.Context()); err != nil {
		t.Fatal(err)
	}
	row := model.ModelAuditCreative{RoundID: "mapping", ChannelID: channel.ID, Model: "ALIAS-MODEL",
		Prompt: op.CreativePelicanPrompt, Status: model.CreativePending, CreatedAt: time.Now()}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	claimed, err := op.ModelAuditCreativeClaimNext(t.Context())
	if err != nil || claimed == nil {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	slot := ""
	s := New(func(id int, upstreamModel string) (func(), bool) {
		if id != channel.ID {
			t.Errorf("slot channel = %d, want %d", id, channel.ID)
		}
		slot = upstreamModel
		return func() {}, true
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s.ExecuteClaimed(ctx, claimed)
	if slot != "up-model" {
		t.Fatalf("shared slot keyed on %q, want the one-hop upstream model", slot)
	}
	select {
	case got := <-wire:
		if got != "up-model" {
			t.Fatalf("upstream request model = %q, want the one-hop %q and never the chain's third name", got, "up-model")
		}
	default:
		t.Fatal("the creative send never reached the local upstream")
	}
}

// 源码边界：NewRelaySender 的模型参数必须是原始请求名,不是已决上游名。
func TestExecuteSenderTakesRequestModel(t *testing.T) {
	assertCallArg(t, "execute.go", "modeltest.NewRelaySender", 1, "row.Model")
}

// assertCallArg 解析本包生产源，要求 callee 的每个调用都把这个位置的参数写成 want。
func assertCallArg(t *testing.T, path, callee string, index int, want string) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	matched := false
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || exprName(call.Fun) != callee {
			return true
		}
		matched = true
		if index >= len(call.Args) || exprName(call.Args[index]) != want {
			t.Errorf("%s: %s arg %d is not %q", path, callee, index, want)
		}
		return true
	})
	if !matched {
		t.Errorf("%s: no call to %s", path, callee)
	}
}

// exprName 渲染标识符或点号选择子；其他形状返回空串。
func exprName(expr ast.Expr) string {
	switch node := expr.(type) {
	case *ast.Ident:
		return node.Name
	case *ast.SelectorExpr:
		if root := exprName(node.X); root != "" {
			return root + "." + node.Sel.Name
		}
	}
	return ""
}
