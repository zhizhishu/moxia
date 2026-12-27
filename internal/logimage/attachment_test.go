package logimage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"sync"
	"testing"
	"time"
)

func attachmentImage(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	copy(b, "\x89PNG\r\n\x1a\n")
	return b
}

func waitAttachments(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := WaitAttachmentIdle(ctx); err != nil {
		t.Fatalf("wait attachments: %v", err)
	}
}

func TestAttachmentQueueBoundary65535_65536_65537(t *testing.T) {
	dir := useTempDir(t)
	waitAttachments(t)
	ResetAttachmentStatsForTest()

	imgA := attachmentImage(49151) // RawStd base64 = 65535
	imgB := attachmentImage(49152) // Std base64 = 65536
	encA := base64.RawStdEncoding.EncodeToString(imgA)
	encB := base64.StdEncoding.EncodeToString(imgB)
	if len(encA) != 65535 || len(encB) != 65536 {
		t.Fatalf("fixture lengths: %d %d", len(encA), len(encB))
	}
	if ok, reason := SubmitAttachment(encA, false, nil); !ok {
		t.Fatalf("65535 rejected: %s", reason)
	}
	if ok, reason := SubmitAttachment(encB, false, nil); !ok {
		t.Fatalf("65536 rejected: %s", reason)
	}
	tooBig := encB + "A"
	if len(tooBig) != 65537 {
		t.Fatalf("fixture tooBig length = %d", len(tooBig))
	}
	if ok, reason := SubmitAttachment(tooBig, false, nil); ok || reason != "too_large" {
		t.Fatalf("65537 must be omitted too_large, got ok=%v reason=%q", ok, reason)
	}
	waitAttachments(t)
	for _, img := range [][]byte{imgA, imgB} {
		h := hashOf(img)
		p := pathFor(dir, h, "png")
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, img) {
			t.Fatalf("boundary image not saved correctly: %v", err)
		}
	}
	st := AttachmentStatsSnapshot()
	if st.Admitted != 2 || st.Saved != 2 || st.DroppedTooBig != 1 || st.DroppedTotal != 1 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestAttachmentSourceBufferOverwriteSafeAfterReservation(t *testing.T) {
	dir := useTempDir(t)
	waitAttachments(t)
	ResetAttachmentStatsForTest()
	resume := PauseAttachmentWorkerForTest()
	defer resume()

	img := attachmentImage(2048)
	payload := []byte(base64.StdEncoding.EncodeToString(img))
	original := append([]byte(nil), payload...)
	if ok, reason := SubmitAttachmentBytes(payload, false, nil); !ok {
		t.Fatalf("submit failed: %s", reason)
	}
	// Mutate the caller's source buffer immediately after admission. The queue copied
	// only after reserving credit, so the saved image must still be the original.
	for i := range payload {
		payload[i] = 0x41
	}
	resume()
	waitAttachments(t)
	h := hashOf(img)
	got, err := os.ReadFile(pathFor(dir, h, "png"))
	if err != nil || !bytes.Equal(got, img) {
		t.Fatalf("source overwrite corrupted queued attachment: %v", err)
	}
	_ = original
	if AttachmentStatsSnapshot().Saved != 1 {
		t.Fatalf("stats = %+v", AttachmentStatsSnapshot())
	}
}

func TestAttachmentQueueFull128Then129DropsWithoutBlocking(t *testing.T) {
	useTempDir(t)
	waitAttachments(t)
	ResetAttachmentStatsForTest()
	resume := PauseAttachmentWorkerForTest()
	defer resume()

	for i := 0; i < AttachmentSlots; i++ {
		img := attachmentImage(300 + i)
		if ok, reason := SubmitAttachment(base64.StdEncoding.EncodeToString(img), false, nil); !ok {
			t.Fatalf("slot %d rejected: %s", i, reason)
		}
	}
	st := AttachmentStatsSnapshot()
	if st.ReservedSlots != AttachmentSlots || st.ReservedBytes > AttachmentTotalBytes {
		t.Fatalf("reservation not bounded: %+v", st)
	}
	start := time.Now()
	ok, reason := SubmitAttachment(base64.StdEncoding.EncodeToString(attachmentImage(512)), false, nil)
	elapsed := time.Since(start)
	if ok || reason != "queue_full" {
		t.Fatalf("129th accepted or wrong reason: ok=%v reason=%q", ok, reason)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("full queue blocked submission for %v", elapsed)
	}
	st = AttachmentStatsSnapshot()
	if st.DroppedFull != 1 || st.DroppedTotal != 1 {
		t.Fatalf("drop counters = %+v", st)
	}
	resume()
	waitAttachments(t)
	st = AttachmentStatsSnapshot()
	if st.Saved != AttachmentSlots || st.ReservedSlots != 0 || st.ReservedBytes != 0 {
		t.Fatalf("after drain stats = %+v", st)
	}
}

func TestAttachmentIdleCoversReservationBeforeEnqueue(t *testing.T) {
	waitAttachments(t)
	if !reserveAttachment(572) {
		t.Fatal("could not reserve an idle slot")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := WaitAttachmentIdle(ctx)
	st := AttachmentStatsSnapshot()
	releaseAttachment(572)
	if !errors.Is(err, context.Canceled) || st.ReservedSlots != 1 || st.ReservedBytes != 572 {
		t.Fatalf("idle during reservation: err=%v stats=%+v", err, st)
	}
	waitAttachments(t)
	if st := AttachmentStatsSnapshot(); st.ReservedSlots != 0 || st.ReservedBytes != 0 {
		t.Fatalf("idle before credits returned: %+v", st)
	}
}

func TestAttachmentShutdownBoundedAndConcurrent(t *testing.T) {
	useTempDir(t)
	waitAttachments(t)
	ResetAttachmentStatsForTest()
	resume := PauseAttachmentWorkerForTest()
	if ok, reason := SubmitAttachment(base64.StdEncoding.EncodeToString(attachmentImage(500)), false, nil); !ok {
		t.Fatalf("submit: %s", reason)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	err := ShutdownAttachments(ctx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("paused shutdown must respect deadline, got %v", err)
	}
	resume()
	waitAttachments(t)
	ReopenAttachmentWorkerForTest()
	t.Cleanup(ReopenAttachmentWorkerForTest)

	// Concurrent submits + bounded shutdown must not panic or deadlock.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 8; j++ {
				img := attachmentImage(256 + i)
				SubmitAttachment(base64.StdEncoding.EncodeToString(img), false, nil)
			}
		}(i)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	err = ShutdownAttachments(ctx2)
	cancel2()
	if err != nil {
		t.Fatalf("concurrent shutdown exceeded deadline: %v", err)
	}
	wg.Wait()
	ReopenAttachmentWorkerForTest()
}
