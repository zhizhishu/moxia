package balancer

import "github.com/zhizhishu/moxia/internal/model"

// CandidatesSnapshot returns a shallow copy of the iterator's ordered candidate
// list. The relay reads it for routing traces without ever mutating the live
// selection order (element values are copied, so the iterator stays untouched).
func (it *Iterator) CandidatesSnapshot() []model.GroupItem {
	if it == nil {
		return nil
	}
	out := make([]model.GroupItem, len(it.candidates))
	copy(out, it.candidates)
	return out
}

// Mode reports the group routing mode the iterator was built for.
func (it *Iterator) Mode() model.GroupMode {
	if it == nil {
		return 0
	}
	return it.mode
}

// StickyIndex reports the ordered position of the sticky candidate, or -1 when
// no sticky candidate exists. It is a read-only observation of the selection
// order; it never moves the iterator index.
func (it *Iterator) StickyIndex() int {
	if it == nil {
		return -1
	}
	return it.stickyIdx
}
