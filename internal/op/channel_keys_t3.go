package op

import "sync"

// channelKeyFlushMu serializes every ChannelKeySaveDB run (periodic task and
// graceful-shutdown SaveCache) so an older absolute snapshot can never be
// written after a newer flush has already persisted and cleared the dirty
// marker.
var channelKeyFlushMu sync.Mutex

// Test-only hooks; nil in production.
var channelKeyFlushBeforeLockHook func()
var channelKeyFlushSnapshotReadHook func(id int)
var channelKeyFlushBeforeSnapshotLockHook func()
var channelKeyRefreshBeforePublishHook func()

func callChannelKeyFlushBeforeLockHook() {
	if channelKeyFlushBeforeLockHook != nil {
		channelKeyFlushBeforeLockHook()
	}
}

func callChannelKeyFlushSnapshotReadHook(id int) {
	if channelKeyFlushSnapshotReadHook != nil {
		channelKeyFlushSnapshotReadHook(id)
	}
}

func callChannelKeyFlushBeforeSnapshotLockHook() {
	if channelKeyFlushBeforeSnapshotLockHook != nil {
		channelKeyFlushBeforeSnapshotLockHook()
	}
}

func callChannelKeyRefreshBeforePublishHook() {
	if channelKeyRefreshBeforePublishHook != nil {
		channelKeyRefreshBeforePublishHook()
	}
}

// SetChannelKeyRefreshBeforePublishHookForTest installs a test-only hook that
// fires after a channel refresh has committed its SELECT and taken the
// publication lock, immediately before publishing the new snapshot.
func SetChannelKeyRefreshBeforePublishHookForTest(hook func()) func() {
	previous := channelKeyRefreshBeforePublishHook
	channelKeyRefreshBeforePublishHook = hook
	return func() { channelKeyRefreshBeforePublishHook = previous }
}
