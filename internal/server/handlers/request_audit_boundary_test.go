package handlers

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func auditBoundaryRead(t *testing.T, f dashFixture, token, path string, status int) []byte {
	t.Helper()
	r := dashGet(f, token, path)
	if r.Code != status {
		t.Fatalf("GET %s: got %d, want %d", path, r.Code, status)
	}
	return r.Body.Bytes()
}

func auditBoundaryData[T any](t *testing.T, b []byte) T {
	t.Helper()
	var env dashEnvelope[T]
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	return env.Data
}

func auditBoundaryAbsent(t *testing.T, b []byte, marks ...string) {
	t.Helper()
	for _, m := range marks {
		if strings.Contains(string(b), m) {
			t.Errorf("unexpected synthetic marker %q", m)
		}
	}
}

// This is a read-boundary fixture, not a test of the writer, a debit or a live relay.
func TestAuditAndLogReadBoundary(t *testing.T) {
	f := setupDashFixture(t)
	stamp := f.at(-2, 12*time.Hour) // the existing fixture has no logs on this date
	admin, err := op.UserDefaultAdmin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !admin.IsAdmin() || admin.ID == f.alice.ID || admin.ID == f.bob.ID {
		t.Fatal("fixture identities are not distinct")
	}
	const (
		public       = "fixture-public-rose"
		actual       = "fixture-private-slate"
		billing      = "fixture-private-ochre"
		declared     = "fixture-private-umber"
		reviewModel  = "fixture-review-violet"
		reviewSample = "fixture-sample-orchid"
		reviewIn     = "fixture-review-input-iris"
		reviewOut    = "fixture-review-output-lilac"
		reviewReason = "fixture-reason-thistle"
		userIn       = "fixture-origin-input-coral"
		userOut      = "fixture-origin-output-teal"
		foreign      = "fixture-foreign-olive"
		userCost     = 0.375
		platformCost = 7.8125
	)
	rows := []model.RelayLog{
		{ID: 2804001, Time: stamp, UserID: f.alice.ID, APIKeyID: f.keyA1.ID,
			RequestModelName: public, ActualModelName: actual, BillingModel: billing,
			UpstreamResponseModel: declared, RequestContent: userIn, ResponseContent: userOut,
			ChannelId: f.chanA.ID, Cost: userCost, InputTokens: 4, OutputTokens: 2},
		{ID: 2804002, Time: stamp, UserID: admin.ID,
			RequestModelName: reviewModel, ActualModelName: reviewModel, BillingModel: reviewModel,
			RequestContent: reviewIn, ResponseContent: reviewOut, ChannelId: f.chanA.ID,
			Cost: platformCost, InputTokens: 6, OutputTokens: 3},
		{ID: 2804003, Time: stamp, UserID: f.bob.ID, APIKeyID: f.keyB.ID,
			RequestModelName: foreign, ActualModelName: foreign, Cost: 2.5},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	audit := model.RequestAuditRecord{CreatedAt: time.Unix(stamp, 0).UTC(), UserID: f.alice.ID,
		APIKeyID: f.keyA1.ID, RelayLogID: rows[0].ID, ChannelID: f.chanA.ID,
		Method: "decisions", Called: true, Verdict: "block", AuditModel: reviewModel,
		SampleText: reviewSample, Reason: reviewReason, CostState: "platform", Cost: platformCost}
	if err := db.GetDB().Create(&audit).Error; err != nil {
		t.Fatal(err)
	}
	hidden := []string{actual, billing, declared, reviewModel, reviewSample, reviewIn, reviewOut,
		reviewReason, userIn, userOut, foreign, "7.8125", `"audit_model"`, `"sample_text"`, `"decisions_cost"`}
	detail := func(id int64) string { return fmt.Sprintf("/api/v1/log/%d", id) }
	auditPath := fmt.Sprintf("/api/v1/request-audit/records?relay_log_id=%d&api_key_id=%d", rows[0].ID, f.keyA1.ID)
	costPath := "/api/v1/request-audit/cost?days=7"
	t.Run("guard_and_admin_counterexample", func(t *testing.T) {
		for _, path := range []string{"/api/v1/request-audit/records", auditPath, costPath} {
			auditBoundaryAbsent(t, auditBoundaryRead(t, f, "", path, http.StatusUnauthorized), hidden...)
			auditBoundaryAbsent(t, auditBoundaryRead(t, f, f.userJWT, path, http.StatusForbidden), hidden...)
		}
		result := auditBoundaryData[requestAuditRecordListResponse](t, auditBoundaryRead(t, f, f.adminJWT, auditPath, 200))
		if result.Total != 1 || len(result.Items) != 1 {
			t.Fatal("admin did not receive exactly the linked audit record")
		}
		item := result.Items[0]
		if item.ID != audit.ID || item.RelayLogID != rows[0].ID || item.AuditModel != reviewModel ||
			item.SampleText != reviewSample || item.Reason != reviewReason || item.CostState != "platform" || item.Cost != platformCost {
			t.Fatal("admin audit detail changed")
		}
		cost := auditBoundaryData[struct{ Cards map[string]float64 }](t, auditBoundaryRead(t, f, f.adminJWT, costPath, 200))
		if cost.Cards["decisions_cost"] != platformCost || cost.Cards["cost"] != platformCost {
			t.Fatal("admin platform amount missing or counted twice")
		}
	})
	t.Run("ordinary_and_admin_log_views", func(t *testing.T) {
		scope := fmt.Sprintf("start_time=%d&end_time=%d", stamp, stamp)
		// A query parameter cannot promote the caller or select a foreign owner.
		widen := fmt.Sprintf("%s&user_id=%d&user_projection=false", scope, admin.ID)
		for _, base := range []string{"/api/v1/log/list?", "/api/v1/log/model-facets?", "/api/v1/log/export?format=ndjson&include_content=1&"} {
			b := auditBoundaryRead(t, f, f.userJWT, base+widen, 200)
			auditBoundaryAbsent(t, b, hidden...)
			if !strings.Contains(string(b), public) {
				t.Fatal("ordinary own model missing from " + base)
			}
		}
		adminList := auditBoundaryData[[]model.RelayLog](t, auditBoundaryRead(t, f, f.adminJWT, "/api/v1/log/list?"+scope, 200))
		found := map[int64]string{}
		for _, row := range adminList {
			found[row.ID] = row.ActualModelName
		}
		if len(adminList) != len(rows) || found[rows[0].ID] != actual || found[rows[1].ID] != reviewModel || found[rows[2].ID] != foreign {
			t.Fatal("admin normal log list is missing an interaction or its actual model")
		}
		count := func(token, query string) int64 {
			return auditBoundaryData[model.RelayLogSeverityCounts](t, auditBoundaryRead(t, f, token, "/api/v1/log/count?"+query, 200)).Total
		}
		if count(f.userJWT, widen) != 1 || count(f.userJWT, widen+"&model="+reviewModel) != 0 ||
			count(f.userJWT, widen+"&model="+actual) != 0 || count(f.adminJWT, scope+"&model="+reviewModel) != 1 {
			t.Fatal("count/filter did not preserve role scope")
		}
		body := auditBoundaryRead(t, f, f.userJWT, detail(rows[0].ID), 200)
		auditBoundaryAbsent(t, body, hidden...)
		own := auditBoundaryData[model.RelayLogUserSummary](t, body)
		if own.ID != rows[0].ID || own.Cost != userCost || own.RequestModelName != public ||
			own.ActualModelName != public || own.BillingModel != public {
			t.Fatal("own public alias, identity or business charge changed")
		}
		for _, id := range []int64{rows[1].ID, rows[2].ID} {
			auditBoundaryAbsent(t, auditBoundaryRead(t, f, f.userJWT, detail(id), http.StatusNotFound), hidden...)
		}
		for _, expected := range rows[:2] {
			got := auditBoundaryData[model.RelayLog](t, auditBoundaryRead(t, f, f.adminJWT, detail(expected.ID), 200))
			if got.ID != expected.ID || got.ActualModelName != expected.ActualModelName || got.Cost != expected.Cost ||
				got.RequestContent != expected.RequestContent || got.ResponseContent != expected.ResponseContent {
				t.Fatal("admin lost the non-credential interaction or amount")
			}
		}
	})
	t.Run("ordinary_business_total_not_platform_total", func(t *testing.T) {
		q := "?range=custom&start=" + f.day(-2) + "&end=" + f.day(-2) + "&group=model"
		path := "/api/v1/stats/usage-report"
		body := auditBoundaryRead(t, f, f.userJWT, path+q, 200)
		auditBoundaryAbsent(t, body, hidden...)
		result := auditBoundaryData[model.UsageReport](t, body)
		if result.Summary.TotalCost != userCost || len(result.Rows) != 1 || result.Rows[0].ID != public {
			t.Fatal("report omitted business spending or included a platform/foreign charge")
		}
		raw := auditBoundaryRead(t, f, f.userJWT, path+".csv"+q, 200)
		auditBoundaryAbsent(t, raw, hidden...)
		records, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(raw), "\uFEFF"))).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		groups := 0
		for _, r := range records {
			if len(r) != 13 {
				t.Fatal("invalid usage CSV shape")
			}
			if r[0] == "group" {
				groups++
				v, err := strconv.ParseFloat(r[11], 64)
				if err != nil || r[1] != public || v != userCost {
					t.Fatal("wrong CSV identity or amount")
				}
			}
		}
		if groups != 1 {
			t.Fatal("missing or duplicated CSV business row")
		}
	})
}

// On 1440de02 the non-denial fallback is expected to fail this contract.
// The fixture is deliberately eligible for stats; no provider or service is called.
func TestUsageNeverPublishesAnUnattributedModel(t *testing.T) {
	f := setupDashFixture(t)
	const rawModel = "fixture-missing-alias-actual"
	const rateModel = "fixture-missing-alias-billing"
	const fee = 0.3125
	row := model.RelayLog{ID: 2804011, Time: f.at(-2, 12*time.Hour), UserID: f.alice.ID,
		APIKeyID: f.keyA1.ID, ChannelId: f.chanA.ID, RequestModelName: "",
		ActualModelName: rawModel, BillingModel: rateModel, Cost: fee, InputTokens: 5}
	billingOnly := row
	billingOnly.ID++
	billingOnly.ActualModelName = ""
	fixtures := []model.RelayLog{row, billingOnly}
	if err := db.GetDB().Create(&fixtures).Error; err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/stats/usage-report"
	query := "?range=custom&start=" + f.day(-2) + "&end=" + f.day(-2)
	for _, group := range []string{"user", "model"} {
		t.Run(group, func(t *testing.T) {
			q := query + "&group=" + group
			body := auditBoundaryRead(t, f, f.userJWT, base+q, 200)
			auditBoundaryAbsent(t, body, rawModel, rateModel)
			report := auditBoundaryData[model.UsageReport](t, body)
			if len(report.Rows) == 0 || report.Summary.TotalCost != 2*fee || report.Summary.RequestSuccess != 2 {
				t.Fatal("redaction must not erase the business row or its fee")
			}
			auditBoundaryAbsent(t, auditBoundaryRead(t, f, f.userJWT, base+".csv"+q, 200), rawModel, rateModel)
			for _, tag := range []string{rawModel, rateModel} {
				r := auditBoundaryData[model.UsageReport](t, auditBoundaryRead(t, f, f.userJWT, base+q+"&model="+tag, 200))
				if len(r.Rows) != 0 || r.Summary.TotalCost != 0 {
					t.Error("private label matches the ordinary filter")
				}
			}
		})
	}
	adminRow := auditBoundaryData[model.RelayLog](t, auditBoundaryRead(t, f, f.adminJWT, fmt.Sprintf("/api/v1/log/%d", row.ID), 200))
	if adminRow.ActualModelName != rawModel || adminRow.BillingModel != rateModel || adminRow.Cost != fee {
		t.Fatal("admin detail lost authoritative labels or business amount")
	}
}
