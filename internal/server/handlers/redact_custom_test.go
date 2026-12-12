package handlers

// /api/v1/redact/test + admin custom rules: the sample endpoint must run with the
// SAME rules a real request installs, otherwise the page verifies a detector set
// no channel uses. Covers: stored manual word + regex rule applied under flags
// "M", the same text untouched when M is off, and a stored config the parser
// rejects answering 400 instead of pretending the sample passed.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

const redactCustomHandlerRules = `{"manual_words":["acme-internal-host"],` +
	`"regex_rules":[{"id":"acme-sku","name":"ACME SKU","pattern":"ACME-[0-9]{4,}","enabled":true}]}`

// redactCustomSampleText carries one manual-word hit and one regex-rule hit.
const redactCustomSampleText = "host acme-internal-host and sku ACME-77123 done"

func decodeRedactTestData(t *testing.T, rec *httptest.ResponseRecorder) redactTestResponse {
	t.Helper()
	envelope := decodeRedactAuditEnvelope(t, rec)
	if envelope.Code != http.StatusOK {
		t.Fatalf("envelope code %d, want 200: %s", envelope.Code, rec.Body.String())
	}
	var data redactTestResponse
	if err := json.Unmarshal(envelope.Data, &data); err != nil {
		t.Fatalf("decode data %q: %v", string(envelope.Data), err)
	}
	return data
}

func TestPostRedactTestAppliesCustomRules(t *testing.T) {
	_, admin, engine := setupRedactAuditHandlers(t)
	if err := op.SettingSetString(model.SettingKeyRedactCustomRules, redactCustomHandlerRules); err != nil {
		t.Fatalf("seed custom rules: %v", err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(model.SettingKeyRedactCustomRules, "") })

	body := []byte(`{"text":"` + redactCustomSampleText + `","flags":"M"}`)
	rec := doSettingAuthRequest(engine, http.MethodPost, "/api/v1/redact/test", jwtBearer(t, admin), body)
	data := decodeRedactTestData(t, rec)

	if data.Count < 2 {
		t.Fatalf("count = %d, want at least 2 (one manual word + one regex rule)", data.Count)
	}
	if strings.Contains(data.Redacted, "acme-internal-host") {
		t.Fatalf("manual word reached the redacted sample: %q", data.Redacted)
	}
	if strings.Contains(data.Redacted, "ACME-77123") {
		t.Fatalf("regex-rule match reached the redacted sample: %q", data.Redacted)
	}
	if strings.Count(data.Redacted, "{{Redact:") != 2 {
		t.Fatalf("expected exactly two placeholders, got %q", data.Redacted)
	}
	if data.Restored != redactCustomSampleText {
		t.Fatalf("restored = %q, want the original sample %q", data.Restored, redactCustomSampleText)
	}
}

func TestPostRedactTestIgnoresCustomRulesWithoutMFlag(t *testing.T) {
	_, admin, engine := setupRedactAuditHandlers(t)
	if err := op.SettingSetString(model.SettingKeyRedactCustomRules, redactCustomHandlerRules); err != nil {
		t.Fatalf("seed custom rules: %v", err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(model.SettingKeyRedactCustomRules, "") })

	// Flags "E" (email only): the stored manual word and regex rule must not apply.
	body := []byte(`{"text":"` + redactCustomSampleText + `","flags":"E"}`)
	rec := doSettingAuthRequest(engine, http.MethodPost, "/api/v1/redact/test", jwtBearer(t, admin), body)
	data := decodeRedactTestData(t, rec)

	if data.Count != 0 || data.Redacted != redactCustomSampleText {
		t.Fatalf("flags without M must leave the sample untouched, got count=%d redacted=%q", data.Count, data.Redacted)
	}
}

func TestPostRedactTestRejectsInvalidStoredCustomRules(t *testing.T) {
	_, admin, engine := setupRedactAuditHandlers(t)
	// A one-character manual word is rejected by model.ParseRedactCustomRules. It can
	// only be stored through the raw settings write (the admin save path validates),
	// which is exactly the "bad value already in the DB" case this endpoint must
	// report instead of silently scanning with no rules.
	if err := op.SettingSetString(model.SettingKeyRedactCustomRules, `{"manual_words":["x"]}`); err != nil {
		t.Fatalf("seed invalid custom rules: %v", err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(model.SettingKeyRedactCustomRules, "") })

	body := []byte(`{"text":"` + redactCustomSampleText + `","flags":"M"}`)
	rec := doSettingAuthRequest(engine, http.MethodPost, "/api/v1/redact/test", jwtBearer(t, admin), body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), string(model.SettingKeyRedactCustomRules)) {
		t.Fatalf("the rejection must name the setting, got %s", rec.Body.String())
	}
}

func TestPostRedactTestAcceptsNewMLetter(t *testing.T) {
	_, admin, engine := setupRedactAuditHandlers(t)
	// The flag alphabet check must accept the new M letter (and nothing else new).
	body := []byte(`{"text":"nothing sensitive here","flags":"HPSIBEGM"}`)
	rec := doSettingAuthRequest(engine, http.MethodPost, "/api/v1/redact/test", jwtBearer(t, admin), body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 for the full flag alphabet: %s", rec.Code, rec.Body.String())
	}
	bad := doSettingAuthRequest(engine, http.MethodPost, "/api/v1/redact/test", jwtBearer(t, admin),
		[]byte(`{"text":"nothing sensitive here","flags":"MZ"}`))
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400 for an unknown flag letter: %s", bad.Code, bad.Body.String())
	}
	if !strings.Contains(bad.Body.String(), "H P S I B E G M") {
		t.Fatalf("the flag rejection must list M, got %s", bad.Body.String())
	}
}
