package balancer

import (
	"crypto/sha256"
	"sync"
	"time"
)

type protectionCaller struct {
	key     int
	session [32]byte
}

type callerFailure struct {
	last, until time.Time
	failures    int
}

var callerGuard = struct {
	sync.Mutex
	channels map[int]map[protectionCaller]callerFailure
	lastGC   time.Time
}{channels: make(map[int]map[protectionCaller]callerFailure)}

func callerKey(apiKeyID int, session string) protectionCaller {
	return protectionCaller{apiKeyID, sha256.Sum256([]byte(session))}
}

// Count distinct callers, not retries or racing upstream keys.
func noteCallerFailure(channelID, apiKeyID int, session string, now time.Time) bool {
	callerGuard.Lock()
	defer callerGuard.Unlock()
	if now.Sub(callerGuard.lastGC) >= time.Minute {
		for id, callers := range callerGuard.channels {
			for k, c := range callers {
				if now.Sub(c.last) > time.Minute && now.After(c.until.Add(time.Minute)) {
					delete(callers, k)
				}
			}
			if len(callers) == 0 {
				delete(callerGuard.channels, id)
			}
		}
		callerGuard.lastGC = now
	}
	all := callerGuard.channels[channelID]
	if all == nil {
		all = make(map[protectionCaller]callerFailure)
		callerGuard.channels[channelID] = all
	}
	key := callerKey(apiKeyID, session)
	c := all[key]
	if now.Sub(c.last) > time.Minute && now.After(c.until.Add(time.Minute)) {
		c = callerFailure{}
	}
	c.last = now
	c.failures++
	if c.failures >= 3 {
		c.until = now.Add(30 * time.Second << min(c.failures-3, 2))
	}
	all[key] = c
	for other, previous := range all {
		if other != key && now.Sub(previous.last) <= time.Minute {
			return true
		}
	}
	return false
}

func CallerBackoff(channelID, apiKeyID int, session string) time.Duration {
	callerGuard.Lock()
	defer callerGuard.Unlock()
	return max(0, time.Until(callerGuard.channels[channelID][callerKey(apiKeyID, session)].until))
}

func clearCallers(channelID int) {
	callerGuard.Lock()
	delete(callerGuard.channels, channelID)
	callerGuard.Unlock()
}
