package update

import "time"

// Hurry shortens how long a server is tried out after an update. It is for
// tests only, which TestOnlyTestsReachInside checks.
func (m *Updates) Hurry() { m.TrialTimeout, m.trialSettle = 5*time.Second, 100*time.Millisecond }
