package policyscope

import "slices"

// Small lists stay contiguous. Compare this cutover with the paired size sweep
// before tuning it; the optimal size depends on hit position and key type.
const scopeIndexThreshold = 16

type scopeSet[T comparable] struct {
	list  []T
	index map[T]struct{}
}

func (s *scopeSet[T]) contains(value T) bool {
	if s.index != nil {
		_, ok := s.index[value]
		return ok
	}
	return slices.Contains(s.list, value)
}

// freeze detaches every retained item from the caller's mutable slices.
func (s *scopeSet[T]) freeze(valid func(T) bool) {
	src := s.list
	s.list = nil
	if len(src) >= scopeIndexThreshold {
		s.index = make(map[T]struct{}, len(src))
		for _, v := range src {
			if valid(v) {
				s.index[v] = struct{}{}
			}
		}
		return
	}
	if len(src) > 0 {
		s.list = make([]T, 0, len(src))
		for _, v := range src {
			if valid(v) {
				s.list = append(s.list, v)
			}
		}
	}
}

type scopeTargets struct {
	plans, channels scopeSet[int]
	pairs           scopeSet[PlanChannelTarget]
}

func (t *scopeTargets) freeze() {
	positive := func(id int) bool { return id > 0 }
	t.plans.freeze(positive)
	t.channels.freeze(positive)
	t.pairs.freeze(func(p PlanChannelTarget) bool { return p.PlanID > 0 && p.ChannelID > 0 })
}

// CompiledScope is an immutable runtime view. Its zero value matches nothing.
type CompiledScope struct {
	mode             string
	include, exclude scopeTargets
}

func scopeView(s Scope) CompiledScope {
	return CompiledScope{
		mode: s.EffectiveMode(),
		include: scopeTargets{
			plans: scopeSet[int]{list: s.PlanIDs}, channels: scopeSet[int]{list: s.ChannelIDs},
			pairs: scopeSet[PlanChannelTarget]{list: s.PlanChannels},
		},
		exclude: scopeTargets{
			plans: scopeSet[int]{list: s.ExcludePlanIDs}, channels: scopeSet[int]{list: s.ExcludeChannelIDs},
			pairs: scopeSet[PlanChannelTarget]{list: s.ExcludePlanChannels},
		},
	}
}

// Compile snapshots scope membership once, independently of subsequent input mutations.
func (s Scope) Compile() CompiledScope {
	v := scopeView(s)
	if v.mode == ScopeOff {
		return CompiledScope{}
	}
	if v.mode == ScopeChannels {
		v.include.freeze()
	} else {
		v.include = scopeTargets{}
	}
	v.exclude.freeze()
	return v
}

// Allows is the shared decision order for ordinary scans and compiled lookups.
func (s *CompiledScope) Allows(planID, channelID int) bool {
	if s.mode == ScopeOff || s.mode == "" {
		return false
	}
	pair := PlanChannelTarget{PlanID: planID, ChannelID: channelID}
	if (planID > 0 && s.exclude.plans.contains(planID)) ||
		(channelID > 0 && s.exclude.channels.contains(channelID)) ||
		(planID > 0 && channelID > 0 && s.exclude.pairs.contains(pair)) {
		return false
	}
	if s.mode == ScopeGlobal {
		return true
	}
	return (channelID > 0 && s.include.channels.contains(channelID)) ||
		(planID > 0 && s.include.plans.contains(planID)) ||
		(planID > 0 && channelID > 0 && s.include.pairs.contains(pair))
}
