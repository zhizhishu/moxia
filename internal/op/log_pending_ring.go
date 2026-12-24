package op

import "github.com/zhizhishu/moxia/internal/model"

// One extra slot accommodates a push followed by trimming when persistence is
// switched off. Popped slots are cleared, so retained payloads have one owner.
type relayPendingSlot struct {
	row   model.RelayLog
	bytes int64
	seq   uint64
}

type relayPendingRing struct {
	slots []relayPendingSlot
	head  int
	n     int
	bytes int64
	seq   uint64
}

func (q *relayPendingRing) slot(i int) *relayPendingSlot {
	return &q.slots[(q.head+i)%len(q.slots)]
}

func (q *relayPendingRing) rows(yield func(int, model.RelayLog) bool) {
	for i := range q.n {
		if !yield(i, q.slot(i).row) {
			return
		}
	}
}

func (q *relayPendingRing) snapshot() []model.RelayLog {
	out := make([]model.RelayLog, 0, q.n)
	for _, row := range q.rows {
		out = append(out, row)
	}
	return out
}

func (q *relayPendingRing) pop() {
	s := q.slot(0)
	q.bytes -= s.bytes
	*s = relayPendingSlot{}
	q.head = (q.head + 1) % len(q.slots)
	q.n--
}

func (q *relayPendingRing) push(row model.RelayLog, bytes int64) {
	if q.slots == nil {
		q.slots = make([]relayPendingSlot, relayLogPendingMaxSize+1)
	}
	q.seq++
	*q.slot(q.n) = relayPendingSlot{row: row, bytes: bytes, seq: q.seq}
	q.bytes += bytes
	q.n++
}

func (q *relayPendingRing) admit(row model.RelayLog, bytes int64) (int, string) {
	if bytes > relayLogPendingByteBudget {
		return 1, relayLogDropReasonBytes
	}
	q.push(row, bytes)
	var dropped int
	var reason string
	for q.n > relayLogPendingMaxSize || q.bytes > relayLogPendingByteBudget {
		reason = relayLogDropReasonRows
		if q.bytes > relayLogPendingByteBudget {
			reason = relayLogDropReasonBytes
		}
		q.pop()
		dropped++
	}
	return dropped, reason
}

// Stable compaction is only for infrequent administrative clears, never for
// ordinary full-queue admission. Logical indices also work across a wrap.
func (q *relayPendingRing) retain(keep func(model.RelayLog) bool) {
	n := 0
	for i := range q.n {
		s := q.slot(i)
		if !keep(s.row) {
			q.bytes -= s.bytes
			continue
		}
		if n != i {
			*q.slot(n) = *s
		}
		n++
	}
	for i := n; i < q.n; i++ {
		*q.slot(i) = relayPendingSlot{}
	}
	q.n = n
}

func (q *relayPendingRing) removeAt(i int) {
	q.bytes -= q.slot(i).bytes
	for j := i + 1; j < q.n; j++ {
		*q.slot(j - 1) = *q.slot(j)
	}
	*q.slot(q.n - 1) = relayPendingSlot{}
	q.n--
}

// Flushes are serialized. A batch owns only the admitted FIFO prefix through
// its last generation, not every future entry with the same log ID.
func (q *relayPendingRing) batch() ([]model.RelayLog, uint64) {
	rows := make([]model.RelayLog, 0, q.n)
	var bytes int64
	var through uint64
	for i := range q.n {
		s := q.slot(i)
		if bytes+s.bytes > relayLogPendingByteBudget {
			break
		}
		bytes += s.bytes
		through = s.seq
		rows = append(rows, s.row)
	}
	return rows, through
}

func (q *relayPendingRing) finish(through uint64) {
	for q.n > 0 && q.slot(0).seq <= through {
		q.pop()
	}
}
