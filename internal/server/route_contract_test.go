package server

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/server/handlers"
	"github.com/zhizhishu/moxia/internal/server/router"
)

// Frozen independently: 43 files, 66 groups, 326 unique METHOD FullPath pairs.
// Never regenerate from the engine; MCP endpoints belong to Start, not this set.
const routeContractBaseline = `DELETE /api/v1/access-plan/billing-model-rule/delete/:id
DELETE /api/v1/access-plan/billing-profile/delete/:id
DELETE /api/v1/access-plan/delete/:id
DELETE /api/v1/access-plan/route-profile/delete/:id
DELETE /api/v1/access-plan/route-rule/delete/:id
DELETE /api/v1/access-plan/route-target/delete/:id
DELETE /api/v1/apikey/delete/:id
DELETE /api/v1/assistant/memories/:id
DELETE /api/v1/channel/delete/:id
DELETE /api/v1/fingerprint-profile/delete/:id
DELETE /api/v1/guestkey/delete/:id
DELETE /api/v1/log/clear
DELETE /api/v1/model-audit/creative/items/:id
DELETE /api/v1/model-audit/jobs/:id
DELETE /api/v1/redeem/delete/:id
DELETE /api/v1/request-audit/decision-cache
DELETE /api/v1/request-audit/policy-blocks/:id
DELETE /api/v1/user/delete/:id
DELETE /v1/images/batches/:id
DELETE /v1/images/batches/:id/outputs
GET /api/v1/access-plan/billing-profile/list
GET /api/v1/access-plan/list
GET /api/v1/access-plan/route-profile/list
GET /api/v1/apikey/list
GET /api/v1/apikey/login
GET /api/v1/apikey/models
GET /api/v1/apikey/stats
GET /api/v1/apikey/usage
GET /api/v1/assistant/memories
GET /api/v1/assistant/rules
GET /api/v1/assistant/targets
GET /api/v1/assistant/theme/:name
GET /api/v1/channel/attempts
GET /api/v1/channel/circuits/:id
GET /api/v1/channel/list
GET /api/v1/channel/probe-stats
GET /api/v1/channel/probes/:id
GET /api/v1/channel/rpm
GET /api/v1/fingerprint-profile/list
GET /api/v1/guestkey/access
GET /api/v1/guestkey/list
GET /api/v1/guestkey/models
GET /api/v1/guestkey/usage
GET /api/v1/intervention/:id
GET /api/v1/intervention/list
GET /api/v1/log/:id
GET /api/v1/log/count
GET /api/v1/log/diagnostics
GET /api/v1/log/export
GET /api/v1/log/health
GET /api/v1/log/image/:hash
GET /api/v1/log/list
GET /api/v1/log/model-facets
GET /api/v1/log/scoped-debug
GET /api/v1/log/state-snapshot
GET /api/v1/log/storage
GET /api/v1/log/stream
GET /api/v1/log/stream-state
GET /api/v1/log/stream-token
GET /api/v1/mcp/stats
GET /api/v1/media-task/list
GET /api/v1/migration/newapi/jobs
GET /api/v1/migration/newapi/jobs/:id
GET /api/v1/model-audit/budget
GET /api/v1/model-audit/channels/:id/latest
GET /api/v1/model-audit/creative/items/:id/png
GET /api/v1/model-audit/creative/rounds
GET /api/v1/model-audit/creative/rounds/:round
GET /api/v1/model-audit/drift-plan
GET /api/v1/model-audit/hlwy-baselines
GET /api/v1/model-audit/jobs
GET /api/v1/model-audit/jobs/:id
GET /api/v1/model-audit/log-anomalies
GET /api/v1/model-audit/plan
GET /api/v1/model-audit/scheduled
GET /api/v1/model/channel
GET /api/v1/model/last-update-time
GET /api/v1/model/list
GET /api/v1/model/price-sync/status
GET /api/v1/model/test-identity
GET /api/v1/prompt-rule/list
GET /api/v1/redact/events
GET /api/v1/redact/scope
GET /api/v1/redact/stats
GET /api/v1/redeem/list
GET /api/v1/redteam-lab/config
GET /api/v1/redteam-lab/runs
GET /api/v1/redteam-lab/v2/cases
GET /api/v1/redteam-lab/v2/cases/:caseID
GET /api/v1/redteam-lab/v2/cases/:caseID/revisions
GET /api/v1/redteam-lab/v2/runs
GET /api/v1/redteam-lab/v2/runs/:runID
GET /api/v1/request-audit/changes
GET /api/v1/request-audit/cost
GET /api/v1/request-audit/records
GET /api/v1/request-audit/reviews/:id
GET /api/v1/routing/snapshot
GET /api/v1/routing/stream
GET /api/v1/setting/database
GET /api/v1/setting/export
GET /api/v1/setting/list
GET /api/v1/setting/secret
GET /api/v1/stats/apikey
GET /api/v1/stats/breakdown
GET /api/v1/stats/cache-diagnostics
GET /api/v1/stats/daily
GET /api/v1/stats/hourly
GET /api/v1/stats/model-health
GET /api/v1/stats/model-rank
GET /api/v1/stats/today
GET /api/v1/stats/total
GET /api/v1/stats/usage-report
GET /api/v1/stats/usage-report.csv
GET /api/v1/stats/user-rank
GET /api/v1/stats/user-trend
GET /api/v1/update
GET /api/v1/update/build-info
GET /api/v1/update/future-latest
GET /api/v1/update/now-version
GET /api/v1/user-limits/:id
GET /api/v1/user-limits/current
GET /api/v1/user/access
GET /api/v1/user/access/config
GET /api/v1/user/access/detail
GET /api/v1/user/balance-log
GET /api/v1/user/check-in/status
GET /api/v1/user/list
GET /api/v1/user/pause/list
GET /api/v1/user/registration-options
GET /api/v1/user/status
GET /api/v1/user/telemetry
GET /api/v1/user/usage
GET /api/v1/video-task/list
GET /mj/task/:id/fetch
GET /mj/task/:id/image-seed
GET /v1/images/batches
GET /v1/images/batches/:id
GET /v1/images/batches/:id/download
GET /v1/images/batches/:id/items
GET /v1/images/batches/:id/items/:custom_id/content
GET /v1/images/batches/models
GET /v1/images/tasks/:task_id
GET /v1/models
GET /v1/models/:id
GET /v1/realtime
GET /v1/tasks
GET /v1/tasks/:key
GET /v1/video/generations/:task_id
GET /v1/videos/:id
GET /v1/videos/edits/:id
GET /v1/videos/edits/:id/content
GET /v1/videos/extensions/:id
GET /v1/videos/extensions/:id/content
GET /v1/videos/generations/:id
GET /v1/videos/generations/:id/content
GET /v1beta/models
GET /v1beta/models/*modelAction
POST /api/v1/access-plan/apikey/:id/bind
POST /api/v1/access-plan/billing-model-rule/create
POST /api/v1/access-plan/billing-model-rule/update
POST /api/v1/access-plan/billing-profile/create
POST /api/v1/access-plan/billing-profile/update
POST /api/v1/access-plan/billing-rule/update
POST /api/v1/access-plan/create
POST /api/v1/access-plan/member-channels/update
POST /api/v1/access-plan/prompt/update
POST /api/v1/access-plan/route-profile/create
POST /api/v1/access-plan/route-profile/update
POST /api/v1/access-plan/route-prompt/update
POST /api/v1/access-plan/route-rule/create
POST /api/v1/access-plan/route-rule/update
POST /api/v1/access-plan/route-target/create
POST /api/v1/access-plan/route-target/update
POST /api/v1/access-plan/update
POST /api/v1/apikey/batch
POST /api/v1/apikey/create
POST /api/v1/apikey/update
POST /api/v1/assistant/chat
POST /api/v1/assistant/context
POST /api/v1/assistant/mapping/apply
POST /api/v1/assistant/memories
POST /api/v1/assistant/rule/apply
POST /api/v1/assistant/theme
POST /api/v1/channel/create
POST /api/v1/channel/enable
POST /api/v1/channel/fetch-model
POST /api/v1/channel/import-csv
POST /api/v1/channel/probe
POST /api/v1/channel/reset-circuit
POST /api/v1/channel/test
POST /api/v1/channel/test-proxy
POST /api/v1/channel/update
POST /api/v1/fingerprint-profile/create
POST /api/v1/fingerprint-profile/update
POST /api/v1/guestkey/create
POST /api/v1/guestkey/revoke/:id
POST /api/v1/guestkey/update
POST /api/v1/intervention/:id/abort
POST /api/v1/intervention/:id/retry
POST /api/v1/log/cleanup
POST /api/v1/log/running/:id/abort
POST /api/v1/log/running/:id/rescue
POST /api/v1/log/scoped-debug/disable
POST /api/v1/log/scoped-debug/enable
POST /api/v1/migration/newapi/jobs
POST /api/v1/migration/newapi/jobs/:id/cancel
POST /api/v1/model-audit/creative/clear-unpinned
POST /api/v1/model-audit/creative/items/:id/cancel
POST /api/v1/model-audit/creative/items/:id/pin
POST /api/v1/model-audit/creative/items/:id/png
POST /api/v1/model-audit/creative/items/:id/retry
POST /api/v1/model-audit/creative/rounds
POST /api/v1/model-audit/creative/rounds/:round/cancel
POST /api/v1/model-audit/creative/rounds/:round/pause
POST /api/v1/model-audit/creative/rounds/:round/resume
POST /api/v1/model-audit/creative/rounds/:round/retry-failed
POST /api/v1/model-audit/drift-compare
POST /api/v1/model-audit/enqueue
POST /api/v1/model-audit/hlwy-baselines/from-result
POST /api/v1/model-audit/hlwy-baselines/import
POST /api/v1/model-audit/hlwy-compare
POST /api/v1/model-audit/hlwy-pause
POST /api/v1/model-audit/hlwy-resume
POST /api/v1/model-audit/jobs/:id/cancel
POST /api/v1/model-audit/jobs/clear-finished
POST /api/v1/model-audit/jobs/delete
POST /api/v1/model-audit/run
POST /api/v1/model/create
POST /api/v1/model/delete
POST /api/v1/model/price-sync/apply
POST /api/v1/model/price-sync/preview
POST /api/v1/model/restore-price
POST /api/v1/model/test
POST /api/v1/model/update
POST /api/v1/model/update-price
POST /api/v1/prompt-rule/create
POST /api/v1/prompt-rule/delete
POST /api/v1/prompt-rule/preview
POST /api/v1/prompt-rule/reorder
POST /api/v1/prompt-rule/toggle
POST /api/v1/prompt-rule/update
POST /api/v1/redact/events/clear
POST /api/v1/redact/retention
POST /api/v1/redact/scope
POST /api/v1/redact/test
POST /api/v1/redeem/generate
POST /api/v1/redeem/redeem
POST /api/v1/redeem/update
POST /api/v1/redteam-lab/policy-preview
POST /api/v1/redteam-lab/run
POST /api/v1/redteam-lab/v2/cases
POST /api/v1/redteam-lab/v2/cases/import
POST /api/v1/redteam-lab/v2/runs
POST /api/v1/redteam-lab/v2/runs/:runID/cancel
POST /api/v1/redteam-lab/v2/runs/:runID/reviews
POST /api/v1/request-audit/reviews
POST /api/v1/setting/database/compact
POST /api/v1/setting/import
POST /api/v1/setting/set
POST /api/v1/update
POST /api/v1/user/balance
POST /api/v1/user/batch
POST /api/v1/user/change-password
POST /api/v1/user/change-username
POST /api/v1/user/check-in
POST /api/v1/user/create
POST /api/v1/user/login
POST /api/v1/user/logout
POST /api/v1/user/pause
POST /api/v1/user/pause/resume
POST /api/v1/user/quota
POST /api/v1/user/register
POST /api/v1/user/reset-password
POST /api/v1/user/send-verification-code
POST /api/v1/user/update
POST /backend-api/codex/responses
POST /backend-api/codex/responses/compact
POST /chat/completions
POST /mj/insight-face/swap
POST /mj/submit/action
POST /mj/submit/blend
POST /mj/submit/change
POST /mj/submit/describe
POST /mj/submit/edits
POST /mj/submit/imagine
POST /mj/submit/modal
POST /mj/submit/shorten
POST /mj/submit/simple-change
POST /mj/submit/upload-discord-images
POST /mj/submit/video
POST /mj/task/list-by-condition
POST /responses
POST /responses/compact
POST /v1/audio/speech
POST /v1/audio/transcriptions
POST /v1/audio/translations
POST /v1/chat/completions
POST /v1/completions
POST /v1/decisions
POST /v1/edits
POST /v1/embeddings
POST /v1/images/batches
POST /v1/images/batches/:id/cancel
POST /v1/images/edits
POST /v1/images/edits/async
POST /v1/images/generations
POST /v1/images/generations/async
POST /v1/images/variations
POST /v1/messages
POST /v1/messages/count_tokens
POST /v1/moderations
POST /v1/rerank
POST /v1/responses
POST /v1/responses/compact
POST /v1/stt
POST /v1/systemone
POST /v1/tasks/:key
POST /v1/tts
POST /v1/video/generations
POST /v1/videos
POST /v1/videos/edits
POST /v1/videos/extensions
POST /v1/videos/generations
POST /v1beta/models/*modelAction
PUT /api/v1/redteam-lab/config
PUT /api/v1/user-limits/:id`

const routeContractFiles = `access_plan.go 1 26
admin_assistant.go 1 11
apikey.go 2 9
batch_image.go 1 10
channel.go 2 13
circuit_probe.go 1 3
count_tokens.go 1 1
fingerprint_profile.go 1 4
gemini.go 1 3
guest_key.go 1 8
images.go 1 6
intervention.go 1 4
log.go 3 17
log_image.go 1 1
mcp.go 1 1
media_task.go 1 1
midjourney.go 1 15
migration.go 1 4
model.go 2 15
model_audit.go 3 11
model_audit_creative.go 2 14
model_audit_hlwy.go 2 6
model_audit_records.go 2 4
prompt_rule.go 1 7
raw_protocol.go 3 14
realtime.go 1 1
redact.go 1 7
redeem.go 2 5
redteam_lab.go 1 5
redteam_lab_v2.go 1 10
relay.go 3 7
request_audit.go 1 7
request_control.go 2 5
routing_trace.go 2 2
setting.go 1 7
stats.go 3 11
tasks.go 1 5
update.go 1 5
usage_report.go 1 2
user.go 4 24
user_quota.go 2 3
video_task.go 1 1
videos.go 1 11`

func TestRouteContractRegisterAllOnTwoEngines(t *testing.T) {
	handlers.RegisterRoutes()
	handlers.RegisterRoutes() // The coordinator must not duplicate descriptions.
	if err := router.Validate(); err != nil {
		t.Fatal(err)
	}
	want := routeContractWant(t)
	var previous []string
	for i := 0; i < 2; i++ {
		engine := gin.New()
		if err := router.RegisterAll(engine); err != nil {
			t.Fatalf("engine %d: RegisterAll: %v", i+1, err)
		}
		var got []string
		for _, route := range engine.Routes() {
			got = append(got, route.Method+" "+route.Path)
		}
		sort.Strings(got)
		if len(got) == 0 {
			t.Fatalf("engine %d: empty route set", i+1)
		}
		routeContractEqual(t, "engine "+strconv.Itoa(i+1), got, want)
		if i > 0 {
			routeContractEqual(t, "second versus first engine", got, previous)
		}
		previous = got
	}
}

func routeContractWant(t *testing.T) []string {
	t.Helper()
	want := strings.Split(routeContractBaseline, "\n")
	if len(want) != 326 || !sort.StringsAreSorted(want) {
		t.Fatal("frozen baseline must have 326 sorted entries")
	}
	for i := 1; i < len(want); i++ {
		if want[i] == want[i-1] {
			t.Fatalf("duplicate frozen route %q", want[i])
		}
	}
	return want
}

func routeContractEqual(t *testing.T, label string, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s contract differs\ngot (%d):\n%s\nwant (%d):\n%s", label, len(got), strings.Join(got, "\n"), len(want), strings.Join(want, "\n"))
	}
}

type routeContractEntry struct {
	key         string
	middlewares []string
	handlers    []string
}

func TestRouteContractAllRegistrationSourcesAndAuthAttachment(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("handlers", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("handler source discovery: files=%d err=%v", len(files), err)
	}
	var manifest, keys, helpers []string
	groups := 0
	for _, filename := range files {
		if strings.HasSuffix(filename, "_test.go") || filepath.Base(filename) == "routes.go" {
			continue
		}
		fset, file := routeContractParse(t, filename)
		consumed := make(map[*ast.CallExpr]bool)
		var entries []routeContractEntry
		fileGroups := 0
		parts := strings.Split(strings.TrimSuffix(filepath.Base(filename), ".go"), "_")
		for i, part := range parts {
			parts[i] = strings.ToUpper(part[:1]) + part[1:]
		}
		helper := "register" + strings.Join(parts, "") + "Routes"
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Name.Name == "init" {
				t.Fatalf("%s: production init is forbidden", filename)
			}
			if !ok || fn.Name.Name != helper || fn.Body == nil {
				continue
			}
			if fn.Recv != nil || fn.Type.Params.NumFields() != 0 || fn.Type.Results.NumFields() != 0 {
				t.Fatalf("%s: registration helper must be func %s()", filename, helper)
			}
			for _, stmt := range fn.Body.List {
				hasRegistration := false
				ast.Inspect(stmt, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok && routeContractRegistrationCall(call) {
						hasRegistration = true
					}
					return true
				})
				if !hasRegistration {
					continue
				}
				expr, ok := stmt.(*ast.ExprStmt)
				if !ok {
					t.Fatalf("%s: unsupported registration statement %T", fset.Position(stmt.Pos()), stmt)
				}
				entries = append(entries, routeContractGroup(t, expr.X, consumed)...)
				fileGroups++
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if ok {
				if id, ok := call.Fun.(*ast.Ident); ok && (id.Name == "RegisterRoutes" || strings.HasPrefix(id.Name, "register") && strings.HasSuffix(id.Name, "Routes")) {
					t.Fatalf("%s: helpers may only be called by the coordinator", fset.Position(call.Pos()))
				}
			}
			if ok && routeContractRegistrationCall(call) && !consumed[call] {
				t.Fatalf("%s: unconsumed/unsupported registration", fset.Position(call.Pos()))
			}
			return true
		})
		if fileGroups == 0 {
			continue
		}
		routeContractImport(t, file, "router", "github.com/zhizhishu/moxia/internal/server/router")
		routeContractImport(t, file, "middleware", "github.com/zhizhishu/moxia/internal/server/middleware")
		routeContractImport(t, file, "http", "net/http")
		helpers = append(helpers, helper+"()")
		manifest = append(manifest, filepath.Base(filename)+" "+strconv.Itoa(fileGroups)+" "+strconv.Itoa(len(entries)))
		groups += fileGroups
		for _, entry := range entries {
			keys = append(keys, entry.key)
			routeContractAuth(t, entry)
		}
	}
	sort.Strings(manifest)
	sort.Strings(keys)
	routeContractEqual(t, "registration file coverage", manifest, strings.Split(routeContractFiles, "\n"))
	if groups != 66 {
		t.Errorf("registration groups=%d, want 66", groups)
	}
	routeContractEqual(t, "all registration declarations", keys, routeContractWant(t))
	_, coordinator := routeContractParse(t, filepath.Join("handlers", "routes.go"))
	routeContractImport(t, coordinator, "sync", "sync")
	register := routeContractFunction(t, coordinator, "RegisterRoutes")
	routeContractStatements(t, register.Body.List, "registerRoutesOnce.Do(func() {\n"+strings.Join(helpers, "\n")+"\n})", false)
	if len(coordinator.Imports) != 1 || len(coordinator.Decls) != 3 || routeContractText(t, coordinator.Decls[1]) != "var registerRoutesOnce sync.Once" || coordinator.Decls[2] != register {
		t.Fatal("coordinator must contain only sync import, one sync.Once, and RegisterRoutes")
	}
	_, routerFile := routeContractParse(t, filepath.Join("router", "router.go"))
	registerAll := routeContractFunction(t, routerFile, "RegisterAll")
	routeContractStatements(t, registerAll.Body.List, `if err := Validate(); err != nil {
 return err
 }
 engine.Use(middleware.RawHeaderNames())
 for _, router := range registeredRouters {
 group := engine.Group(router.Path, router.Middlewares...)
 for _, route := range router.Routes {
  handlers := make([]gin.HandlerFunc, 0, len(route.Middlewares)+len(route.Handlers))
  handlers = append(handlers, route.Middlewares...)
  handlers = append(handlers, route.Handlers...)
  registerRoute(group, route.Method, route.Path, handlers)
 }
 }
 return nil`, false)
	registerRoute := routeContractFunction(t, routerFile, "registerRoute")
	routeContractContainsStatements(t, registerRoute.Body.List, `group.Handle(method, path, handlers...)`)
	validate := routeContractFunction(t, routerFile, "Validate")
	routeContractStatements(t, validate.Body.List, `for _, router := range registeredRouters {
 if router == nil {
  return fmt.Errorf("route group must not be nil")
 }
 for _, route := range router.Routes {
  if err := route.Validate(); err != nil {
   return fmt.Errorf("invalid route in group %s: %w", router.Path, err)
  }
 }
 }
 return nil`, false)
	for _, spec := range []struct{ filename, name, guard string }{
		{"log.go", "streamLog", `token := c.Query("token")
 tokenScope, ok := op.RelayLogStreamTokenConsume(token, op.RelayLogStreamTokenMaxAge)
 if token == "" || !ok {
  resp.Error(c, http.StatusUnauthorized, "invalid stream token")
  return
 }`},
		{"log_stream.go", "LogStreamSSE", `token := c.Query("token")
 tokenScope, ok := op.RelayLogStreamTokenConsume(token, op.RelayLogStreamTokenMaxAge)
 if token == "" || !ok {
  c.JSON(http.StatusUnauthorized, gin.H{"code": http.StatusUnauthorized, "message": "invalid stream token"})
  return
 }`},
	} {
		_, file := routeContractParse(t, filepath.Join("handlers", spec.filename))
		fn := routeContractFunction(t, file, spec.name)
		routeContractStatements(t, fn.Body.List, spec.guard, true)
	}
}

func routeContractRegistrationCall(call *ast.CallExpr) bool {
	var name string
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		name = fn.Sel.Name
	case *ast.Ident:
		name = fn.Name
	}
	switch name {
	case "NewGroupRouter", "NewRoute", "AddRoute":
		return true
	}
	return false
}

func routeContractChain(t *testing.T, expr ast.Expr, root string) []*ast.CallExpr {
	t.Helper()
	call, ok := expr.(*ast.CallExpr)
	if !ok || call.Ellipsis.IsValid() {
		t.Fatalf("unsupported %s chain expression %T", root, expr)
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		t.Fatalf("unsupported %s callee %T", root, call.Fun)
	}
	if id, ok := sel.X.(*ast.Ident); ok && id.Name == "router" && sel.Sel.Name == root {
		return []*ast.CallExpr{call}
	}
	return append(routeContractChain(t, sel.X, root), call)
}

func routeContractGroup(t *testing.T, expr ast.Expr, consumed map[*ast.CallExpr]bool) []routeContractEntry {
	t.Helper()
	chain := routeContractChain(t, expr, "NewGroupRouter")
	root := chain[0]
	if len(root.Args) != 1 {
		t.Fatal("NewGroupRouter must have one literal prefix")
	}
	consumed[root] = true
	prefix := routeContractString(t, root.Args[0])
	var middlewares []string
	var entries []routeContractEntry
	for _, call := range chain[1:] {
		switch call.Fun.(*ast.SelectorExpr).Sel.Name {
		case "Use":
			middlewares = append(middlewares, routeContractMiddleware(t, call)...)
		case "AddRoute":
			if len(call.Args) != 1 {
				t.Fatal("AddRoute must contain one direct route chain")
			}
			consumed[call] = true
			entries = append(entries, routeContractRoute(t, prefix, call.Args[0], consumed))
		default:
			t.Fatalf("unsupported group-chain method %s", routeContractText(t, call.Fun))
		}
	}
	if len(entries) == 0 {
		t.Fatal("empty registration group")
	}
	for i := range entries {
		entries[i].middlewares = append(append([]string(nil), middlewares...), entries[i].middlewares...)
	}
	return entries
}

func routeContractRoute(t *testing.T, prefix string, expr ast.Expr, consumed map[*ast.CallExpr]bool) routeContractEntry {
	t.Helper()
	chain := routeContractChain(t, expr, "NewRoute")
	root := chain[0]
	if len(root.Args) != 2 {
		t.Fatal("NewRoute must have literal path and http.Method constant")
	}
	consumed[root] = true
	suffix := routeContractString(t, root.Args[0])
	methods := map[string]string{
		"http.MethodGet": http.MethodGet, "http.MethodPost": http.MethodPost,
		"http.MethodPut": http.MethodPut, "http.MethodDelete": http.MethodDelete,
		"http.MethodHead": http.MethodHead, "http.MethodOptions": http.MethodOptions,
		"http.MethodPatch": http.MethodPatch,
	}
	method, ok := methods[routeContractText(t, root.Args[1])]
	if !ok {
		t.Fatal("unsupported route method; only the exact seven-method set is modeled")
	}
	if (prefix != "" && !strings.HasPrefix(prefix, "/")) || (suffix != "" && !strings.HasPrefix(suffix, "/")) || strings.HasSuffix(suffix, "/") {
		t.Fatal("unsupported path form; explicitly model its Gin full-path semantics")
	}
	entry := routeContractEntry{key: method + " " + path.Join("/", prefix, suffix)}
	for _, call := range chain[1:] {
		switch call.Fun.(*ast.SelectorExpr).Sel.Name {
		case "Use":
			entry.middlewares = append(entry.middlewares, routeContractMiddleware(t, call)...)
		case "Handle":
			if len(call.Args) == 0 {
				t.Fatal("empty route Handle")
			}
			for _, arg := range call.Args {
				entry.handlers = append(entry.handlers, routeContractText(t, arg))
			}
		default:
			t.Fatalf("unsupported route-chain method %s", routeContractText(t, call.Fun))
		}
	}
	if len(entry.handlers) == 0 {
		t.Fatalf("%s has no handler", entry.key)
	}
	return entry
}

func routeContractMiddleware(t *testing.T, use *ast.CallExpr) []string {
	t.Helper()
	if len(use.Args) == 0 {
		t.Fatal("empty middleware Use")
	}
	var names []string
	for _, arg := range use.Args {
		name := routeContractText(t, arg)
		switch name {
		case "middleware.Auth()", "middleware.APIKeyAuth()", "middleware.AdminOnly()", "middleware.RequireJSON()":
			names = append(names, name)
		default:
			t.Fatalf("unsupported middleware %s", name)
		}
	}
	return names
}

func routeContractAuth(t *testing.T, entry routeContractEntry) {
	t.Helper()
	public := map[string]string{
		"GET /api/v1/user/registration-options":    "registrationOptions",
		"POST /api/v1/user/login":                  "login",
		"POST /api/v1/user/logout":                 "logout",
		"POST /api/v1/user/register":               "register",
		"POST /api/v1/user/send-verification-code": "sendVerificationCode",
	}
	adminRoutes := map[string]string{
		"DELETE /api/v1/log/clear":     "clearLog",
		"GET /api/v1/log/storage":      "getLogStorage",
		"GET /api/v1/routing/snapshot": "getRoutingSnapshot",
	}
	if handler, ok := adminRoutes[entry.key]; ok {
		if !reflect.DeepEqual(entry.middlewares, []string{"middleware.Auth()", "middleware.AdminOnly()"}) {
			t.Errorf("%s middlewares=%v, want Auth then AdminOnly", entry.key, entry.middlewares)
		}
		if !reflect.DeepEqual(entry.handlers, []string{handler}) {
			t.Errorf("admin route %s changed handler: %v", entry.key, entry.handlers)
		}
	}
	streams := map[string]string{
		"GET /api/v1/log/stream":       "streamLog",
		"GET /api/v1/log/stream-state": "LogStreamSSE",
		"GET /api/v1/routing/stream":   "streamRoutingSSE",
	}
	var got []string
	for _, name := range entry.middlewares {
		if name == "middleware.Auth()" || name == "middleware.APIKeyAuth()" {
			got = append(got, name)
		}
	}
	_, fullPath, ok := strings.Cut(entry.key, " ")
	if !ok {
		t.Fatalf("invalid method/path pair %q", entry.key)
	}
	var want []string
	if handler, ok := public[entry.key]; ok {
		if !reflect.DeepEqual(entry.handlers, []string{handler}) {
			t.Errorf("public exception %s changed handler: %v", entry.key, entry.handlers)
		}
	} else if handler, ok := streams[entry.key]; ok {
		if !reflect.DeepEqual(entry.handlers, []string{handler}) {
			t.Errorf("stream exception %s changed handler: %v", entry.key, entry.handlers)
		}
	} else if strings.HasPrefix(fullPath, "/api/v1/") && entry.key != "GET /api/v1/apikey/login" && entry.key != "GET /api/v1/apikey/stats" {
		want = []string{"middleware.Auth()"}
	} else {
		want = []string{"middleware.APIKeyAuth()"}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s attached auth=%v, want %v", entry.key, got, want)
	}
	for i, name := range entry.middlewares {
		if name == "middleware.AdminOnly()" {
			if i == 0 || entry.middlewares[0] != "middleware.Auth()" {
				t.Errorf("%s AdminOnly does not follow Auth", entry.key)
			}
		}
	}
}

func TestRouteContractMCPStartAndBearerWiring(t *testing.T) {
	_, file := routeContractParse(t, "server.go")
	routeContractImport(t, file, "gin", "github.com/gin-gonic/gin")
	routeContractImport(t, file, "router", "github.com/zhizhishu/moxia/internal/server/router")
	routeContractImport(t, file, "mcpserver", "github.com/zhizhishu/moxia/internal/mcpserver")
	routeContractImport(t, file, "handlers", "github.com/zhizhishu/moxia/internal/server/handlers")
	start := routeContractFunction(t, file, "Start")
	routeContractContainsStatements(t, start.Body.List, `r := gin.New()`)
	routeContractContainsStatements(t, start.Body.List, `handlers.RegisterRoutes()
 if err := router.RegisterAll(r); err != nil {
  return fmt.Errorf("register routes: %w", err)
 }
 mcpHandler := gin.WrapH(mcpserver.NewHandler(r))
 r.Any("/mcp", mcpHandler)
 r.Any("/mcp/", mcpHandler)
 r.Any("/mcp/sse", mcpHandler)
 r.Any("/mcp/sse/", mcpHandler)`)
	_, mcpFile := routeContractParse(t, filepath.Join("..", "mcpserver", "server.go"))
	routeContractImport(t, mcpFile, "auth", "github.com/modelcontextprotocol/go-sdk/auth")
	routeContractImport(t, mcpFile, "middleware", "github.com/zhizhishu/moxia/internal/server/middleware")
	routeContractImport(t, mcpFile, "model", "github.com/zhizhishu/moxia/internal/model")
	newHandler := routeContractFunction(t, mcpFile, "NewHandler")
	routeContractContainsStatements(t, newHandler.Body.List, `verified := auth.RequireBearerToken(func(ctx context.Context, token string, r *http.Request) (*auth.TokenInfo, error) {
 key, owner, err := middleware.ValidateAPIKey(ctx, token)
 if err != nil {
 return nil, auth.ErrInvalidToken
 }
 return &auth.TokenInfo{UserID: strconv.Itoa(key.ID), Extra: map[string]any{
 "request": r,
 "owner":   logOwner{key.ID, key.Name, owner.ID, owner.Username},
 }}, nil
 }, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})(transport)
 return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
 path := strings.TrimSuffix(r.URL.Path, "/")
 if path != "/mcp" && path != "/mcp/sse" {
 http.NotFound(w, r)
 return
 }
 if !enabled(model.SettingKeyMCPEnabled) {
 w.Header().Set("Content-Type", "application/json; charset=utf-8")
 w.WriteHeader(http.StatusServiceUnavailable)
 _, _ = w.Write([]byte("{\"error\":{\"code\":\"mcp_disabled\",\"message\":\"MCP endpoint is disabled\"}}"))
 return
 }
 fields := strings.Fields(r.Header.Get("Authorization"))
 if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") || r.URL.Query().Has("key") || r.URL.Query().Has("api_key") || r.URL.Query().Has("access_token") {
 http.Error(w, "Authorization: Bearer API key required", http.StatusUnauthorized)
 return
 }
 forward := r.Clone(r.Context())
 forward.URL.Path, forward.URL.RawPath = path, ""
 forward.Header.Set("Authorization", "Bearer "+fields[1])
 verified.ServeHTTP(w, forward)
 })`)
}

func routeContractParse(t *testing.T, filename string) (*token.FileSet, *ast.File) {
	t.Helper()
	data, err := os.ReadFile(filename)
	if err != nil {
		t.Fatalf("read %s: %v", filename, err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, data, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", filename, err)
	}
	return fset, file
}

func routeContractFunction(t *testing.T, file *ast.File, name string) *ast.FuncDecl {
	t.Helper()
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == name && fn.Body != nil {
			return fn
		}
	}
	t.Fatalf("missing function %s", name)
	return nil
}

func routeContractImport(t *testing.T, file *ast.File, name, want string) {
	t.Helper()
	for _, spec := range file.Imports {
		value, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		local := path.Base(value)
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if local == name && value == want {
			return
		}
	}
	t.Fatalf("missing import binding %s = %q", name, want)
}

func routeContractString(t *testing.T, expr ast.Expr) string {
	t.Helper()
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		t.Fatalf("expected string literal, got %T", expr)
	}
	value, err := strconv.Unquote(lit.Value)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func routeContractText(t *testing.T, node ast.Node) string {
	t.Helper()
	var out bytes.Buffer
	if err := printer.Fprint(&out, token.NewFileSet(), node); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func routeContractExpectedStatements(t *testing.T, source string) []ast.Stmt {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "contract-snippet.go", "package server\nfunc contractSnippet() {\n"+source+"\n}", 0)
	if err != nil {
		t.Fatalf("invalid contract snippet: %v", err)
	}
	return routeContractFunction(t, file, "contractSnippet").Body.List
}

func routeContractStatements(t *testing.T, got []ast.Stmt, source string, prefix bool) {
	t.Helper()
	want := routeContractExpectedStatements(t, source)
	if len(got) < len(want) || (!prefix && len(got) != len(want)) {
		t.Fatalf("statement count=%d, expected %d (prefix=%v)", len(got), len(want), prefix)
	}
	for i := range want {
		if actual, expected := routeContractText(t, got[i]), routeContractText(t, want[i]); actual != expected {
			t.Errorf("statement %d differs\ngot: %s\nwant: %s", i, actual, expected)
		}
	}
}

func routeContractContainsStatements(t *testing.T, got []ast.Stmt, source string) {
	t.Helper()
	want := routeContractExpectedStatements(t, source)
	matches := 0
	for i := 0; i+len(want) <= len(got); i++ {
		equal := true
		for j := range want {
			if routeContractText(t, got[i+j]) != routeContractText(t, want[j]) {
				equal = false
				break
			}
		}
		if equal {
			matches++
		}
	}
	if matches != 1 {
		t.Errorf("expected exactly one direct statement sequence, found %d:\n%s", matches, source)
	}
}
