package deploy

// releaseStarted reports that the deploy's release command was started, after which any
// failure is final: a retry could migrate with one image and start another (plan 0043,
// B). Track 43-B builds it.
func (rn *run) releaseStarted() bool { return false }
