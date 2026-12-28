package requestaudit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Enumerate the completion orders at the injected caller boundary; the
// production goroutines are free to interleave their subsequent bookkeeping.
func TestModerationMultiStatePermutations(t *testing.T) {
	for n := 2; n <= 4; n++ {
		order := make([]int, n)
		for i := range order {
			order[i] = i
		}
		seen := 0
		var visit func(int)
		visit = func(i int) {
			if i == n {
				seen++
				for _, event := range []string{"pass", "observe", "stop", "outside", "error-then-hit", "missing"} {
					t.Run(fmt.Sprintf("%d/%v/%s", n, order, event), func(t *testing.T) {
						moderationStateRun(t, order, event)
					})
				}
				return
			}
			for j := i; j < n; j++ {
				order[i], order[j] = order[j], order[i]
				visit(i + 1)
				order[i], order[j] = order[j], order[i]
			}
		}
		visit(0)
		if seen != []int{2, 6, 24}[n-2] {
			t.Fatalf("%d batches exercised %d orders", n, seen)
		}
	}
}

func moderationStateRun(t *testing.T, order []int, event string) {
	t.Helper()
	n := len(order)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var starts, exits, canceled atomic.Int32
	type arrival struct {
		i   int
		ctx context.Context
	}
	arrived := make(chan arrival, n)
	gates, returned := make([]chan struct{}, n), make([]chan struct{}, n)
	input := ModerationInput{Text: "fixture text"}
	for i := range n {
		gates[i], returned[i] = make(chan struct{}), make(chan struct{})
		input.Images = append(input.Images, strconv.Itoa(i))
	}
	hit := order[0]
	if event == "error-then-hit" {
		hit = order[1]
	}
	texts := make([]string, n)
	parked, drain := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unpark := func() { once.Do(func() { close(drain) }) }
	defer unpark()
	cfg := multiImageConfig(map[string]float64{"violence": .8}).OpenAI
	if event == "observe" {
		cfg.Mode = ModeObserve
	}
	a := NewAuditor(nil, func(c context.Context, _ int, _ string, in ModerationInput) (*ModerationResult, bool, error) {
		if len(in.Images) != 1 {
			return nil, true, errors.New("invalid synthetic batch size")
		}
		i, err := strconv.Atoi(in.Images[0])
		if err != nil || i < 0 || i >= n {
			return nil, true, errors.New("invalid synthetic batch id")
		}
		starts.Add(1)
		defer func() { exits.Add(1); close(returned[i]) }()
		texts[i] = in.Text
		arrived <- arrival{i, c}
		select {
		case <-c.Done():
			canceled.Add(1)
			if event == "outside" && i == order[n-1] {
				close(parked)
				<-drain
			}
			return nil, true, c.Err()
		case <-gates[i]:
		}
		if event == "error-then-hit" && i == order[0] {
			return nil, true, errors.New("fixture independent failure")
		}
		score := float64(i+1) / 10
		high := (event == "stop" || event == "error-then-hit" || event == "observe") && i == hit
		if high {
			score = .95
		}
		scores := map[string]float64{"violence": score}
		if event == "missing" && i == order[0] {
			delete(scores, "violence")
		}
		return &ModerationResult{Categories: map[string]bool{"violence": high}, CategoryScores: scores, Flagged: high}, true, nil
	})
	type outcome struct {
		result *ModerationResult
		called bool
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		r, accounting, e := a.moderateInput(ctx, cfg, &input, false)
		done <- outcome{r, accounting.called(), e}
	}()
	guard := time.NewTimer(2 * time.Second)
	defer guard.Stop()
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-guard.C:
			t.Fatal("timed out awaiting fixture event", event, order)
		}
	}
	receive := func() arrival {
		t.Helper()
		select {
		case a := <-arrived:
			return a
		case <-guard.C:
			t.Fatal("no batch arrival")
		}
		return arrival{}
	}
	first := receive()
	switch event {
	case "outside":
		// No all-arrived barrier: external cancellation can win before other
		// batches have even entered the caller. One exit is explicitly held.
		cancel()
		wait(parked)
		select {
		case <-done:
			t.Fatal("returned before last canceled caller exited")
		default:
		}
		unpark()
	default:
		for _, i := range order {
			close(gates[i])
			wait(returned[i])
			if (event == "stop" || event == "error-then-hit") && i == hit {
				wait(first.ctx.Done())
				if errors.Is(context.Cause(first.ctx), context.Canceled) && n > 2 {
					t.Fatal("expected internal hit to win before external cancellation")
				}
				cancel()
				break
			}
		}
	}
	var out outcome
	select {
	case out = <-done:
	case <-guard.C:
		t.Fatal("moderation did not join every caller")
	}
	if !out.called || starts.Load() != int32(n) || exits.Load() != int32(n) {
		t.Fatalf("calls=%d exits=%d called=%t", starts.Load(), exits.Load(), out.called)
	}
	for i, text := range texts {
		if i == 0 && text != "fixture text" || i != 0 && text != "" {
			t.Fatal("text assigned to wrong batch", i)
		}
	}
	wantCanceled := map[string]int{"outside": n, "stop": n - 1, "error-then-hit": n - 2}[event]
	if got := int(canceled.Load()); got != wantCanceled {
		t.Fatalf("event=%s order=%v canceled callers=%d want=%d", event, order, got, wantCanceled)
	}
	if event == "outside" {
		if out.result != nil || out.err == nil || !strings.Contains(out.err.Error(), "context canceled") {
			t.Fatal("external cancel became a success", out)
		}
		return
	}
	if out.err != nil || out.result == nil {
		t.Fatal(out.err, out.result)
	}
	var uncovered []string
	wantMax := float64(n) / 10
	wantHit := false
	switch event {
	case "error-then-hit":
		reason := fmt.Sprintf("image %d not audited: fixture independent failure", order[0]+1)
		if order[0] == 0 {
			reason = "text and " + reason
		}
		uncovered = []string{reason}
		fallthrough
	case "observe", "stop":
		wantHit, wantMax = true, .95
	case "missing":
		uncovered = []string{fmt.Sprintf("image %d uncovered categories: violence", order[0]+1)}
		if order[0] == n-1 {
			wantMax = float64(n-1) / 10
		}
	}
	got := out.result
	if got.Flagged != wantHit || got.Categories["violence"] != wantHit || got.CategoryScores["violence"] != wantMax ||
		!slices.Equal(input.Uncovered, uncovered) {
		t.Fatalf("event=%s order=%v got=%+v uncovered=%v want hit=%t max=%v uncovered=%v",
			event, order, got, input.Uncovered, wantHit, wantMax, uncovered)
	}
}

func TestModerationBarrierState(t *testing.T) {
	for n := 2; n <= 4; n++ {
		b := newMultiImageBarrier(n)
		results := make(chan error, n)
		for range n {
			go func() { results <- b.wait(t.Context()) }()
		}
		for range n {
			if e := <-results; e != nil {
				t.Fatal(n, e)
			}
		}
		if b.arrived != n || b.failures != 0 {
			t.Fatal("broadcast did not release all", b.arrived, b.failures)
		}
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		b = newMultiImageBarrier(n)
		if e := b.wait(canceled); !errors.Is(e, context.Canceled) || b.failures != 0 {
			t.Fatal("external cancel", e)
		}
		b = newMultiImageBarrier(n)
		b.timeout = time.Millisecond
		if e := b.wait(t.Context()); e == nil || b.failures != 1 {
			t.Fatal("missing timeout sentinel", e)
		}
	}
}
