package model_audit

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/modelverify/numberdist"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// 采样：发送器与整形条件收原始请求名，共享锁与上游记录用一跳后的名字（不追第二跳）。
func TestRunHlwyKeepsRequestModelForSenderAndMappedSlot(t *testing.T) {
	ctx := auditTestDB(t)
	if err := op.SettingSetString(model.SettingKeyModelAuditHlwyEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	channel := model.Channel{Name: "hlwy-mapping", Enabled: true, Type: outbound.OutboundTypeOpenAIChat,
		Model:        "ALIAS-MODEL",
		ModelMapping: map[string]string{"alias-model": "up-model", "up-model": "third-model"}}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatal(err)
	}
	builtins, err := numberdist.LoadBuiltins()
	if err != nil || len(builtins) == 0 {
		t.Fatalf("builtins: %v", err)
	}
	jobID, err := op.ModelAuditEnqueue(ctx, op.ModelAuditEnqueueInput{
		ChannelID: channel.ID, Models: []string{"ALIAS-MODEL"}, Kind: model.AuditKindHlwy,
		Hlwy: &op.HlwyEnqueueInput{Samples: model.HlwyDefaultSamples, BaselineID: builtins[0].ID, ProtocolID: numberdist.ProtocolID},
	})
	if err != nil {
		t.Fatal(err)
	}
	job, results, err := op.ModelAuditJobDetail(ctx, jobID)
	if err != nil || len(results) != 1 {
		t.Fatalf("detail: %v results=%d", err, len(results))
	}
	// 先占住一跳后的名字：采样必须在此让位；按请求名加锁的实现会照常发出样本。
	release, ok := AcquireSlot(channel.ID, "up-model")
	if !ok {
		t.Fatal("mapped slot busy before the run")
	}
	defer release()
	senderModel, calls := "", 0
	worker := New(Dependencies{HlwyNewSender: func(_ model.Channel, requestModel, _ string) (modelverify.Sender, error) {
		senderModel = requestModel
		return sampleSender{ask: func(context.Context, modelverify.Ask) (modelverify.Response, error) {
			calls++
			return modelverify.Response{Content: "217"}, nil
		}}, nil
	}})
	worker.RunHlwy(ctx, &results[0], job)
	if senderModel != "ALIAS-MODEL" || calls != 0 {
		t.Fatalf("sender model=%q calls=%d, want the raw request name and no samples", senderModel, calls)
	}
	var row model.ModelAuditResult
	if err := db.GetDB().First(&row, results[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.Status != model.AuditResultPending || row.NextRetryAt == nil {
		t.Fatalf("mapped slot did not defer the run: status=%s next=%v", row.Status, row.NextRetryAt)
	}
}

// 源码边界：普通检测的发送器不可注入，这里按实参位置守住两条链各自该收哪个名字。
func TestAuditCallsSeparateRequestAndMappedModels(t *testing.T) {
	for _, want := range []struct {
		path, callee string
		index        int
		arg          string
	}{
		{"hlwy.go", "w.deps.HlwyNewSender", 1, "res.Model"},
		{"hlwy.go", "modeltest.DeriveRelayConditions", 1, "res.Model"},
		{"hlwy.go", "modeltest.NewRelaySender", 1, "requestModel"},
		{"hlwy.go", "AcquireSlot", 1, "upstreamModel"},
		{"result.go", "modeltest.NewRelaySender", 1, "res.Model"},
		{"result.go", "AcquireSlot", 1, "upstreamModel"},
		{"result.go", "behavior.Run", 3, "upstreamModel"},
	} {
		file, err := parser.ParseFile(token.NewFileSet(), want.path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", want.path, err)
		}
		matched := false
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || exprName(call.Fun) != want.callee {
				return true
			}
			matched = true
			if want.index >= len(call.Args) || exprName(call.Args[want.index]) != want.arg {
				t.Errorf("%s: %s arg %d is not %q", want.path, want.callee, want.index, want.arg)
			}
			return true
		})
		if !matched {
			t.Errorf("%s: no call to %s", want.path, want.callee)
		}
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
