package balancer

// ObservedFailureBeforeCommitLockHook is a test-only barrier fired immediately
// before RecordObservedFailureHealth enters the shared credential commit
// boundary. Nil in production.
var ObservedFailureBeforeCommitLockHook func()
