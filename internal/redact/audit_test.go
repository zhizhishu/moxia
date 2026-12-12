package redact

import (
	"strings"
	"testing"
)

func TestAuditBusinessAssignments(t *testing.T) {
	e := newTestEngine(t)
	for name, value := range map[string]string{
		"MAILGUN_WEBHOOK_SIGNING_KEY": strings.Repeat("ab12", 8) + "-cd34cd34-ef56ef56",
		"MATTERMOST_ACCESS_TOKEN":     strings.Repeat("demo3", 5) + "a",
	} {
		t.Run(name, func(t *testing.T) {
			s, err := e.NewSession("GH", "", false)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			input := name + "=" + value
			out, err := s.RedactText(input)
			if err != nil || !strings.HasPrefix(out, name+"={{Redact:") || !strings.HasSuffix(out, "}}") {
				t.Errorf("G/H: assignment value not covered exactly: %v", err)
			}
			if keep, err := s.RedactText("title=" + value); err != nil || keep != "title="+value {
				t.Errorf("unrelated field changed: %v", err)
			}
		})
	}
}

func TestAuditOverlapAndSource(t *testing.T) {
	s, err := newTestEngine(t).NewSession("ME", "", false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ApplyCustomRules([]string{"note a@", "blue", "gold"}, []CustomRegexRule{{ID: "label", Pattern: "example[.]test"}}); err != nil {
		t.Fatal(err)
	}
	plain := "note a@example.test"
	token, err := s.RedactText(plain)
	if err != nil || token != extractToken(t, []byte(token)) {
		t.Fatalf("intersection did not cover the union: %v", err)
	}
	body, err := s.RedactJSONText(`{"x":"b@example.test"}`)
	if err != nil || body != `{"x":"`+extractToken(t, []byte(body))+`"}` {
		t.Fatalf("containment shrank the union: %v", err)
	}
	adjacent, err := s.RedactText("bluegold" + token)
	if err != nil || strings.Count(adjacent, "{{Redact:") != 3 || !strings.HasSuffix(adjacent, token) {
		t.Fatalf("adjacent spans or existing placeholder changed: %v", err)
	}
	pairs, err := s.AuditPairs(4)
	if err != nil || len(pairs) != 4 || pairs[0].Detector != "M" || pairs[1].Detector != "M" {
		t.Fatalf("manual/custom source lost: %v", err)
	}
	if got, err := s.RestoreText(adjacent); err != nil || got != "bluegold"+plain {
		t.Fatalf("union round trip: %v", err)
	}
}

func TestAuditReplyBoundaries(t *testing.T) {
	s, err := newTestEngine(t).NewSession("M", "", false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const word = `blue"ink`
	if err := s.ApplyCustomRules([]string{word, "gold"}, nil); err != nil {
		t.Fatal(err)
	}
	token, err := s.RedactText(word)
	if err != nil {
		t.Fatal(err)
	}
	gold, err := s.RedactText("gold")
	if err != nil {
		t.Fatal(err)
	}
	for _, frame := range []string{
		`{"content":[{"type":"thinking","thinking":"#","signature":"#"},{"type":"redacted_thinking","data":"#"}]}`,
		`{"output":[{"type":"reasoning","encrypted_content":"#","summary":[{"text":"#"}]}]}`,
		`{"choices":[{"message":{"reasoning_content":"#","signature":"#"}}]}`,
		`{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"#"}}`,
		`{"type":"content_block_delta","delta":{"type":"signature_delta","signature":"#"}}`,
		`{"type":"response.output_item.done","item":{"type":"reasoning","encrypted_content":"#"}}`,
	} {
		frame = strings.ReplaceAll(frame, "#", token)
		if out, err := s.RestoreJSONBody([]byte(frame)); err != nil || string(out) != frame {
			t.Fatalf("sealed JSON changed: %v", err)
		}
		r, err := s.NewSseRestorer()
		if err != nil {
			t.Fatal(err)
		}
		prefix := "data: "
		if strings.Contains(frame, "content_block_delta") {
			prefix = "event: content_block_delta\ndata:"
		}
		if got := drainAll(t, r, []string{prefix + frame}); got != prefix+frame+"\n\n" || s.RestoredCount() != 0 {
			t.Fatal("sealed event changed or counted")
		}
	}
	body := `{"choices":[{"message":{"reasoning_content":"#"}}],"content":[{"type":"tool_use","input":{"signature":"#"}}]}`
	out, err := s.RestoreJSONBody([]byte(strings.ReplaceAll(body, "#", token)))
	if err != nil || string(out) != strings.ReplaceAll(body, "#", `blue\"ink`) || s.RestoredCount() != 1 {
		t.Fatalf("escaped restore must count once: %v", err)
	}
	r, err := s.NewSseRestorer()
	if err != nil {
		t.Fatal(err)
	}
	event := func(text string) string { return `data: {"choices":[{"delta":{"content":"` + text + `"}}]}` }
	if out, err := r.Ingest(event(gold + gold[:21])); err != nil || out != "" || s.RestoredCount() != 1 {
		t.Fatalf("held replacement counted before delivery: %v", err)
	}
	unknown := "{{Redact:" + strings.Repeat("0", 64) + "}}"
	if got := drainAll(t, r, []string{event(gold[21:] + unknown)}); !strings.Contains(got, "goldgold"+unknown) || s.RestoredCount() != 2 {
		t.Fatal("split token did not count once")
	}
}
