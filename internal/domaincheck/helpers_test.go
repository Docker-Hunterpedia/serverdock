package domaincheck

import "runtime"

func runtimeGoroutines() int { return runtime.NumGoroutine() }
