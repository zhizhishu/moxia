package task

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// Init() 必须把**所有**任务都注册上，哪怕某个设置项读不出来。
//
// 回归背景：三处 `SettingGetInt` 失败就 `return`，直接把后面所有 Register 跳过。
// SettingGetInt 只在 settingCache 里查，key 缺失 / 值是空串 / 写成 "5.5" 都会 err。
// 一旦命中，TaskStatsSave、TaskRelayLogSave、price_update、base_url_delay
// 全部不注册 —— 统计数据永不落库、价格永不更新、渠道延迟永不刷新。
// 而 relayLogFlushLoop 是独立协程仍在跑，日志看着还在落库，
// 于是服务"看起来完全正常"，只有启动时一行 Error。
//
// 这条测试故意把一个设置写成**非法值**，然后要求 Init 之后所有任务都在。
// Init() 不允许把设置读取失败变成"整段注册被跳过"。
//
// 回归背景：三处 `SettingGetInt` 失败就 `return`，把后面所有 Register 全跳过。
// SettingGetInt 只在 settingCache 里查，key 缺失 / 值是空串 / 写成 "5.5" 都返回 err。
// 一旦命中，TaskStatsSave、TaskRelayLogSave、price_update、base_url_delay
// 全部不注册 —— 统计数据永不落库、价格永不更新、渠道延迟永不刷新。
// 而 relayLogFlushLoop 是独立协程仍在跑，日志看着还在落库，于是服务"看起来完全正常"，
// 只有启动时一行 Error。一个配错的值不该让整台机器半瘫。
//
// 🔴 用 AST 而非运行时调用 Init：Init 会启动后台协程并读设置缓存，
// 在单测二进制里不该被真跑（既有 init_wiring_test.go 已确立这条约定）。
func TestInitDoesNotReturnBeforeRegisteringAllTasks(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test file path")
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join(filepath.Dir(thisFile), "init.go"), nil, 0)
	if err != nil {
		t.Fatalf("parse init.go: %v", err)
	}

	var initFn, maintenanceFn *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			switch fn.Name.Name {
			case "Init":
				initFn = fn
			case "registerMaintenanceSweep":
				maintenanceFn = fn
			}
		}
	}
	if initFn == nil || initFn.Body == nil || maintenanceFn == nil || maintenanceFn.Body == nil {
		t.Fatal("Init or registerMaintenanceSweep not found in init.go")
	}
	maintenanceCalled := false
	for _, stmt := range initFn.Body.List {
		if expr, ok := stmt.(*ast.ExprStmt); ok {
			if call, ok := expr.X.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "registerMaintenanceSweep" {
					maintenanceCalled = true
				}
			}
		}
	}
	if !maintenanceCalled {
		t.Fatal("Init must register the maintenance sweep unconditionally")
	}

	// Init 的函数体里不允许出现裸 return：它是一段"逐项注册"的线性流程，
	// 任何提前退出都意味着后面的任务静默消失。
	var early []int
	ast.Inspect(initFn.Body, func(n ast.Node) bool {
		if ret, ok := n.(*ast.ReturnStmt); ok {
			early = append(early, fset.Position(ret.Pos()).Line)
		}
		return true
	})
	if len(early) > 0 {
		t.Errorf("Init() 第 %v 行存在提前 return：设置读失败会让后面的任务全部不注册，"+
			"服务看着正常但统计不落库、价格不更新、延迟不刷新", early)
	}

	// 反过来钉住：该注册的都必须出现在函数体里。
	registered := map[string]bool{}
	ast.Inspect(initFn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "Register" && len(call.Args) > 0 {
			// 第一个参数可能是常量(TaskStatsSave)，也可能是
			// string(model.SettingKeyXxx) —— 后者按设置键名注册（price_update）。
			switch a := call.Args[0].(type) {
			case *ast.Ident:
				registered[a.Name] = true
				if a.Name == "TaskRelayLogIncrementalReclaim" {
					assertIncrementalRegistration(t, call)
				}
			case *ast.CallExpr:
				ast.Inspect(a, func(n ast.Node) bool {
					if sel, ok := n.(*ast.SelectorExpr); ok {
						registered[sel.Sel.Name] = true
					}
					return true
				})
			}
		}
		return true
	})
	// Supplement the runtime callback test below: the reject store is private to relay,
	// so verify its real prune call is unconditional and immediately follows session pruning.
	isRelayCall := func(stmt ast.Stmt, name string) bool {
		expr, ok := stmt.(*ast.ExprStmt)
		if !ok {
			return false
		}
		call, ok := expr.X.(*ast.CallExpr)
		if !ok || len(call.Args) != 0 {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != name {
			return false
		}
		pkg, ok := sel.X.(*ast.Ident)
		return ok && pkg.Name == "relay"
	}
	prunePairs := 0
	for _, stmt := range maintenanceFn.Body.List {
		expr, ok := stmt.(*ast.ExprStmt)
		if !ok {
			continue
		}
		call, ok := expr.X.(*ast.CallExpr)
		if !ok || len(call.Args) != 4 {
			continue
		}
		fn, ok := call.Fun.(*ast.Ident)
		name, nameOK := call.Args[0].(*ast.Ident)
		if !ok || fn.Name != "Register" || !nameOK || name.Name != "TaskMaintenanceSweep" {
			continue
		}
		registered[name.Name] = true
		callback, ok := call.Args[3].(*ast.FuncLit)
		if !ok {
			t.Fatal("maintenance registration must contain its callback")
		}
		for i := 1; i < len(callback.Body.List); i++ {
			if isRelayCall(callback.Body.List[i-1], "PruneResponsesSessionsExpired") &&
				isRelayCall(callback.Body.List[i], "PruneResponsesEncryptedRejectsExpired") {
				prunePairs++
			}
		}
	}
	if prunePairs != 1 {
		t.Errorf("maintenance callback must prune encrypted rejects immediately after sessions; got %d pairs", prunePairs)
	}
	if registered["SettingKeySyncLLMInterval"] {
		t.Error("retired model discovery must not be scheduled")
	}
	for _, want := range []string{
		"TaskStatsSave", "TaskRelayLogSave",
		"SettingKeyModelInfoUpdateInterval", "TaskRelayLogIncrementalReclaim",
		"TaskBaseUrlDelay", "TaskMaintenanceSweep",
	} {
		if !registered[want] {
			t.Errorf("Init() 里没有注册 %s", want)
		}
	}
}

// Execute the production registration and callback, not Init (which starts workers).
// The AST assertion above pins the unconditional relay calls inside this same callback;
// relay's package-local tests separately observe actual reject-store deletion.
func TestMaintenanceSweepRegisteredCallbackRuns(t *testing.T) {
	setupScheduledAuditTestDB(t)
	tasksMu.Lock()
	saved := tasks
	tasks = make(map[string]*taskEntry)
	tasksMu.Unlock()
	t.Cleanup(func() {
		tasksMu.Lock()
		tasks = saved
		tasksMu.Unlock()
	})

	now := time.Now()
	sessions := []model.ResponseSession{
		{ResponseIDHash: "maintenance-expired", ExpiresAt: now.Add(-time.Hour)},
		{ResponseIDHash: "maintenance-live", ExpiresAt: now.Add(time.Hour)},
	}
	if err := db.GetDB().Create(&sessions).Error; err != nil {
		t.Fatalf("seed response sessions: %v", err)
	}
	audits := []model.RequestAuditRecord{
		{CreatedAt: now.AddDate(-2, 0, 0), SampleText: "expired sample"},
		{CreatedAt: now, SampleText: "live sample"},
	}
	if err := db.GetDB().Create(&audits).Error; err != nil {
		t.Fatalf("seed audit records: %v", err)
	}

	registerMaintenanceSweep()
	tasksMu.RLock()
	entry := tasks[TaskMaintenanceSweep]
	count := len(tasks)
	tasksMu.RUnlock()
	if count != 1 || entry == nil || entry.fn == nil {
		t.Fatal("maintenance sweep must register exactly one executable task")
	}
	if entry.interval != 5*time.Minute || entry.runOnStart {
		t.Fatalf("maintenance schedule = %v, runOnStart=%t", entry.interval, entry.runOnStart)
	}
	entry.fn()

	var keptSessions []model.ResponseSession
	if err := db.GetDB().Find(&keptSessions).Error; err != nil {
		t.Fatalf("read remaining sessions: %v", err)
	}
	if len(keptSessions) != 1 || keptSessions[0].ResponseIDHash != sessions[1].ResponseIDHash {
		t.Fatalf("maintenance did not prune only the expired session: %+v", keptSessions)
	}
	// This deletion is after the relay pruning calls: the callback ran through its tail.
	var keptAudits []model.RequestAuditRecord
	if err := db.GetDB().Find(&keptAudits).Error; err != nil {
		t.Fatalf("read remaining audits: %v", err)
	}
	if len(keptAudits) != 1 || keptAudits[0].ID != audits[1].ID || keptAudits[0].SampleText != "live sample" {
		t.Fatalf("maintenance did not prune only the expired audit: %+v", keptAudits)
	}
}

func assertIncrementalRegistration(t *testing.T, call *ast.CallExpr) {
	t.Helper()
	isDuration := func(e ast.Expr, amount, unit string) bool {
		mul, ok := e.(*ast.BinaryExpr)
		if !ok || mul.Op != token.MUL {
			return false
		}
		n, ok := mul.X.(*ast.BasicLit)
		sel, selected := mul.Y.(*ast.SelectorExpr)
		if !ok || !selected || n.Value != amount || sel.Sel.Name != unit {
			return false
		}
		pkg, ok := sel.X.(*ast.Ident)
		return ok && pkg.Name == "time"
	}
	if len(call.Args) != 4 || !isDuration(call.Args[1], "2", "Minute") {
		t.Fatal("incremental reclaim needs a two-minute interval")
	}
	start, ok := call.Args[2].(*ast.Ident)
	if !ok || start.Name != "false" {
		t.Fatal("incremental reclaim may not run at start")
	}
	bounded, invokesTick := false, false
	ast.Inspect(call.Args[3], func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		if pkg.Name == "context" && sel.Sel.Name == "WithTimeout" && len(c.Args) == 2 {
			bounded = isDuration(c.Args[1], "45", "Second")
		}
		if pkg.Name == "op" && sel.Sel.Name == "RelayLogReclaimIncrementalTick" && len(c.Args) == 1 {
			arg, ok := c.Args[0].(*ast.Ident)
			invokesTick = ok && arg.Name == "ctx"
		}
		return true
	})
	if !bounded || !invokesTick {
		t.Fatal("incremental reclaim must call the dedicated tick with a 45-second budget")
	}
}

func TestSweepBudgetIsFreshForEachStep(t *testing.T) {
	var first context.Context
	sweepStep("first", func(ctx context.Context) (int64, error) { first = ctx; return 0, nil })
	sweepStep("second", func(ctx context.Context) (int64, error) {
		deadline, ok := ctx.Deadline()
		if first.Err() != context.Canceled || ctx.Err() != nil || !ok || time.Until(deadline) <= 0 {
			t.Fatal("sweep reused an expired budget")
		}
		return 0, nil
	})
}

func TestSingleFlightTaskDropsOverlappingTick(t *testing.T) {
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	run := singleFlightTask(func() {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
	})
	go func() { defer close(done); run() }()
	<-entered
	skipped := make(chan struct{})
	go func() { defer close(skipped); run() }()
	select {
	case <-skipped:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("second tick blocked instead of dropping")
	}
	close(release)
	<-done
	run()
	if calls.Load() != 2 {
		t.Fatalf("got %d real runs, want 2", calls.Load())
	}
}
