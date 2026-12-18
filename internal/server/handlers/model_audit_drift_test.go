package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify/drift"
	"github.com/zhizhishu/moxia/internal/op"
)

const driftAPI = "/api/v1/model-audit"

func driftTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET(driftAPI+"/drift-plan", getDriftPlan)
	r.POST(driftAPI+"/enqueue", enqueueModelAudit)
	r.POST(driftAPI+"/drift-compare", compareDriftResults)
	r.POST(driftAPI+"/run", runModelAudit)
	return r
}

func TestDriftRoutesRequireAdmin(t *testing.T) {
	ctx := setupSettingAuthTestDB(t)
	seedSettingAuthSiteSecrets(t, ctx)
	viewer, err := op.UserCreate(model.UserCreateRequest{
		Username: "drift-viewer", Password: "test-password", Role: model.UserRoleUser, Status: model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := newCreativePNGEngine(t) // real RegisterRoutes + RegisterAll
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/drift-plan"},
		{http.MethodPost, "/drift-compare"},
		{http.MethodPost, "/enqueue"},
	} {
		path := driftAPI + tc.path
		if rec := doSettingAuthRequest(r, tc.method, path, jwtBearer(t, viewer), []byte("{}")); rec.Code != http.StatusForbidden {
			t.Fatalf("%s as viewer: got %d, want 403", path, rec.Code)
		}
		rec := hlwyDo(r, tc.method, path, []byte("{}"))
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without auth: got %d", path, rec.Code)
		}
	}
}

const driftBodyTemplate = `{"kind":"drift_check","channel_id":%d,"models":["gpt-x"],"drift":{"repeats":2,"want_logprobs":false}}`

func TestDriftHTTPRejectsInvalidBodiesBeforeQueue(t *testing.T) {
	r := driftTestRouter() // no DB: all failures must be caught before persistence
	body := fmt.Sprintf(driftBodyTemplate, 1)
	oversized := body + strings.Repeat(" ", hlwyRequestBodyLimit-len(body)) + "{}"
	malformed := []string{
		oversized, body + "{}", "null", "[]", body[:len(body)-1],
		strings.Replace(body, `"channel_id":1`, `"channel_id":0`, 1),
		strings.Replace(body, `"kind":"drift_check"`, `"kind":"drift_check","kind":"audit"`, 1),
		strings.Replace(body, `"kind":"drift_check"`, `"kind":"audit"`, 1),
		strings.Replace(body, `"kind":"drift_check"`, `"Kind":"drift_check"`, 1),
		strings.Replace(body, `"kind":"drift_check",`, "", 1),
		strings.Replace(body, `"models":["gpt-x"]`, `"models":["gpt-x","gpt-y"]`, 1),
		strings.Replace(body, `"gpt-x"`, `"  "`, 1),
		strings.Replace(body, `"repeats":2`, `"repeats":1,"RePeAtS":2`, 1),
		strings.Replace(body, `"repeats":2`, `"repeats":3`, 1),
		strings.Replace(body, `"repeats":2`, `"repeats":"1"`, 1),
		strings.Replace(body, `"repeats":2,`, "", 1),
		strings.Replace(body, `"want_logprobs":false`, `"want_logprobs":null`, 1),
		strings.Replace(body, `,"want_logprobs":false`, "", 1),
		strings.Replace(body, `"drift":`, `"probes":[],"drift":`, 1),
		strings.Replace(body, `"drift":`, `"hlwy":null,"drift":`, 1),
		strings.Replace(body, `"repeats":2`, `"repeats":2,"samples":100`, 1),
		strings.Replace(body, `"repeats":2`, `"suite_id":"old-suite","repeats":2`, 1),
	}
	for i, raw := range malformed {
		rec := hlwyDo(r, http.MethodPost, driftAPI+"/enqueue", []byte(raw))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("bad enqueue #%d: got %d", i, rec.Code)
		}
	}
	for _, raw := range []string{
		`{"result_id":0,"baseline_result_id":2}`, `{"result_id":1}`, `{"baseline_result_id":2}`,
		`{"result_id":1.5,"baseline_result_id":2}`, `{"result_id":"2","baseline_result_id":1}`,
		`{"result_id":1,"baseline_result_id":2,"channel_id":2}`,
		`{"result_id":1,"result_id":3,"baseline_result_id":2}`,
		`{"result_id":1,"baseline_result_id":2}{}`,
	} {
		if rec := hlwyDo(r, http.MethodPost, driftAPI+"/drift-compare", []byte(raw)); rec.Code != http.StatusBadRequest {
			t.Errorf("bad compare %s: got %d", raw, rec.Code)
		}
	}
	if rec := hlwyDo(r, http.MethodPost, driftAPI+"/run", []byte(`{"kind":"drift_check","channel_id":1,"model":"gpt-x"}`)); rec.Code != http.StatusBadRequest {
		t.Errorf("synchronous drift: got %d", rec.Code)
	}
}

func TestDriftHTTPRejectsInvalidQueries(t *testing.T) {
	r := driftTestRouter()
	for _, q := range []string{
		"", "model=m", "channel_id=0&model=m", "channel_id=1&model=",
		"channel_id=1&model=m&repeats=0", "channel_id=1&model=m&repeats=",
		"channel_id=1&model=m&repeats=1&repeats=2",
		"channel_id=1&model=m&want_logprobs=1", "channel_id=1&model=m&extra=1",
	} {
		rec := hlwyDo(r, http.MethodGet, driftAPI+"/drift-plan?"+q, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("bad plan %q: got %d", q, rec.Code)
		}
	}
}

func TestDriftHTTPPlanEnqueueContract(t *testing.T) {
	ctx, ch := hlwyHTTPEnv(t) // synthetic local DB, no upstream credentials
	r := driftTestRouter()
	q := fmt.Sprintf("%s/drift-plan?channel_id=%d&model=gpt-x", driftAPI, ch.ID)
	plan := hlwyDo(r, http.MethodGet, q, nil)
	if plan.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", plan.Code, plan.Body)
	}
	var preview struct {
		Data struct {
			Kind        string `json:"kind"`
			Enabled     *bool  `json:"enabled"`
			Suite       string `json:"suite_id"`
			Hash        string `json:"suite_sha256"`
			Questions   int    `json:"questions"`
			Repeats     int    `json:"repeats"`
			Planned     int    `json:"planned_calls"`
			Want        *bool  `json:"want_logprobs"`
			Supported   *bool  `json:"logprobs_protocol_supported"`
			Timeout     int    `json:"timeout_seconds"`
			BillingNote string `json:"billing_note"`
		} `json:"data"`
	}
	if err := json.Unmarshal(plan.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	p := preview.Data
	if p.Kind != model.AuditKindDrift || p.Enabled == nil || *p.Enabled || p.Questions != 12 || p.Planned != 12 ||
		p.Suite != drift.SuiteID || p.Hash != drift.SuiteSHA256() || p.Repeats != 1 || p.Want == nil || *p.Want ||
		p.Supported == nil || p.Timeout <= 0 || p.BillingNote == "" {
		t.Fatalf("unexpected default plan: %+v", p)
	}
	body := []byte(fmt.Sprintf(driftBodyTemplate, ch.ID))
	if rec := hlwyDo(r, http.MethodPost, driftAPI+"/enqueue", body); rec.Code == http.StatusOK {
		t.Fatal("disabled drift enqueued")
	}
	if jobs, err := op.ModelAuditJobList(ctx, 10); err != nil || len(jobs) != 0 {
		t.Fatalf("disabled enqueue or plan wrote jobs: %v %v", jobs, err)
	}
	if err := op.SettingSetString(model.SettingKeyModelAuditDriftEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	rec := hlwyDo(r, http.MethodPost, driftAPI+"/enqueue", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("enqueue: %d %s", rec.Code, rec.Body)
	}
	var queued struct {
		Data struct {
			JobID     int64   `json:"job_id"`
			ResultIDs []int64 `json:"result_ids"`
			Planned   int     `json:"planned_calls"`
			Kind      string  `json:"kind"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &queued); err != nil {
		t.Fatal(err)
	}
	d := queued.Data
	if d.JobID <= 0 || len(d.ResultIDs) != 1 || d.ResultIDs[0] <= 0 || d.Planned != 24 || d.Kind != model.AuditKindDrift {
		t.Fatalf("unexpected enqueue receipt: %+v", d)
	}
	job, rows, err := op.ModelAuditJobDetail(ctx, d.JobID)
	if err != nil || job.Kind != model.AuditKindDrift || len(rows) != 1 || rows[0].ID != d.ResultIDs[0] {
		t.Fatalf("receipt differs from persisted result: %v %v", rows, err)
	}
}

func TestDriftHTTPCompareStoredRunsWithGateOff(t *testing.T) {
	ctx, ch := hlwyHTTPEnv(t)
	r := driftTestRouter()
	// Construct two completed reports without starting a worker. A historical
	// comparison must still work after the administrator has disabled new runs.
	seed := func(name string, passed bool) (int64, int64, string) {
		t.Helper()
		now := time.Now().UTC()
		job := model.ModelAuditJob{
			Kind: model.AuditKindDrift, Status: model.AuditJobDone, ChannelID: ch.ID, ChannelName: ch.Name,
			Total: 1, Finished: 1, Trigger: "manual", CreatedAt: now,
		}
		if err := db.GetDB().WithContext(ctx).Create(&job).Error; err != nil {
			t.Fatal(err)
		}
		var items []drift.ItemRecord
		for _, q := range drift.Suite() {
			items = append(items, drift.ItemRecord{QuestionID: q.ID, Category: q.Category, Repeat: 1, Passed: passed})
		}
		payload, err := json.Marshal(model.DriftRunReport{
			Schema: model.DriftReportSchema, SuiteID: drift.SuiteID, SuiteSHA256: drift.SuiteSHA256(),
			Repeats: 1, RequestedModel: name, UpstreamModel: name, ChannelID: ch.ID, ChannelName: ch.Name,
			Execution: "complete", PlannedCalls: 12, StartedCalls: 12, Summary: drift.SummarizeRun(items, false),
			Items: items, Disclaimer: model.DriftDisclaimer, CreatedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		row := model.ModelAuditResult{
			JobID: job.ID, ChannelID: ch.ID, ChannelName: ch.Name, Status: model.AuditResultDone,
			Model: name, UpstreamModel: name, Report: string(payload),
		}
		if err := db.GetDB().WithContext(ctx).Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		return job.ID, row.ID, row.Report
	}
	_, baseline, _ := seed("before", true)
	job, candidate, original := seed("after", false)
	rec := hlwyDoJSON(t, r, http.MethodPost, driftAPI+"/drift-compare", map[string]int64{
		"result_id": candidate, "baseline_result_id": baseline,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("compare: %d %s", rec.Code, rec.Body)
	}
	var answer struct {
		Data struct {
			CandidateID      int64               `json:"candidate_result_id"`
			BaselineID       int64               `json:"baseline_result_id"`
			CandidateModel   string              `json:"candidate_model"`
			BaselineModel    string              `json:"baseline_model"`
			CandidateChannel string              `json:"candidate_channel"`
			BaselineChannel  string              `json:"baseline_channel"`
			Comparison       drift.CompareReport `json:"comparison"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	d := answer.Data
	if d.CandidateID != candidate || d.BaselineID != baseline || d.CandidateModel != "after" || d.BaselineModel != "before" ||
		d.CandidateChannel != ch.Name || d.BaselineChannel != ch.Name || !d.Comparison.Compatible ||
		d.Comparison.PairedCount != 12 || d.Comparison.Regressed != 12 {
		t.Fatalf("wrong direction or shape: %+v", d)
	}
	// The job detail endpoint must not reinterpret this JSON as a probe report.
	r.GET(driftAPI+"/jobs/:id", getModelAuditJob)
	detail := hlwyDo(r, http.MethodGet, fmt.Sprintf("%s/jobs/%d", driftAPI, job), nil)
	var body struct {
		Data struct {
			Results []model.ModelAuditResult `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(detail.Body.Bytes(), &body); err != nil || detail.Code != http.StatusOK ||
		len(body.Data.Results) != 1 || body.Data.Results[0].Report != original {
		t.Fatalf("drift detail altered report: %v, code=%d", err, detail.Code)
	}
	if jobs, err := op.ModelAuditJobList(ctx, 10); err != nil || len(jobs) != 2 {
		t.Fatalf("read-only compare created jobs: %v %v", jobs, err)
	}
}
